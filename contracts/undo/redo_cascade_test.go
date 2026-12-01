package undo

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bbernstein/lacylights-test/pkg/graphql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file pin lacylights-go PR #124 (fixes go#119) at the API
// boundary for two paths: the undo of a fixture create must delete the
// fixture's instance channels, and the redo of a cue-list delete must delete
// the list's cues. Either way a later redo or undo can then re-insert the
// child rows under their original IDs.
//
// Each test is one undo/redo scenario. Its subtests are steps of that scenario
// and run in order on purpose: each step starts from the history position the
// previous step left, so a failed step stops the steps that depend on it.

// rcDeleteProject deletes a test project with its own timeout, so cleanup
// still runs when the test's context has already expired.
func rcDeleteProject(client *graphql.Client, projectID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	deleteTestProject(client, ctx, projectID)
}

// rcUndo runs undo for the project and returns success and the server message.
func rcUndo(t *testing.T, client *graphql.Client, ctx context.Context, projectID string) (bool, string) {
	t.Helper()
	var resp struct {
		Undo struct {
			Success bool    `json:"success"`
			Message *string `json:"message"`
		} `json:"undo"`
	}

	err := client.Mutate(ctx, `
		mutation Undo($projectId: ID!) {
			undo(projectId: $projectId) { success message restoredEntityId }
		}
	`, map[string]interface{}{"projectId": projectID}, &resp)

	require.NoError(t, err)
	msg := ""
	if resp.Undo.Message != nil {
		msg = *resp.Undo.Message
	}
	return resp.Undo.Success, msg
}

// rcRedo runs redo for the project and returns success and the server message.
func rcRedo(t *testing.T, client *graphql.Client, ctx context.Context, projectID string) (bool, string) {
	t.Helper()
	var resp struct {
		Redo struct {
			Success bool    `json:"success"`
			Message *string `json:"message"`
		} `json:"redo"`
	}

	err := client.Mutate(ctx, `
		mutation Redo($projectId: ID!) {
			redo(projectId: $projectId) { success message restoredEntityId }
		}
	`, map[string]interface{}{"projectId": projectID}, &resp)

	require.NoError(t, err)
	msg := ""
	if resp.Redo.Message != nil {
		msg = *resp.Redo.Message
	}
	return resp.Redo.Success, msg
}

// rcFixtureChannelIDs returns the instance channel IDs of a fixture instance.
func rcFixtureChannelIDs(t *testing.T, client *graphql.Client, ctx context.Context, fixtureID string) []string {
	t.Helper()
	var resp struct {
		FixtureInstance *struct {
			ID       string `json:"id"`
			Channels []struct {
				ID string `json:"id"`
			} `json:"channels"`
		} `json:"fixtureInstance"`
	}

	err := client.Query(ctx, `
		query GetFixtureChannels($id: ID!) {
			fixtureInstance(id: $id) { id channels { id } }
		}
	`, map[string]interface{}{"id": fixtureID}, &resp)

	require.NoError(t, err)
	require.NotNil(t, resp.FixtureInstance, "fixture %s should exist", fixtureID)

	ids := make([]string, 0, len(resp.FixtureInstance.Channels))
	for _, ch := range resp.FixtureInstance.Channels {
		ids = append(ids, ch.ID)
	}
	return ids
}

// rcCueListCueIDs returns the IDs of the cues in a cue list.
func rcCueListCueIDs(t *testing.T, client *graphql.Client, ctx context.Context, cueListID string) []string {
	t.Helper()
	var resp struct {
		CueList *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Cues []struct {
				ID string `json:"id"`
			} `json:"cues"`
		} `json:"cueList"`
	}

	err := client.Query(ctx, `
		query GetCueListCues($id: ID!) {
			cueList(id: $id) { id name cues { id } }
		}
	`, map[string]interface{}{"id": cueListID}, &resp)

	require.NoError(t, err)
	require.NotNil(t, resp.CueList, "cue list %s should exist", cueListID)

	ids := make([]string, 0, len(resp.CueList.Cues))
	for _, c := range resp.CueList.Cues {
		ids = append(ids, c.ID)
	}
	return ids
}

// rcCueExists reports whether cue(id) returns a cue. cue(id) returns null for
// a missing cue, so any request error fails the test instead of counting as
// "does not exist". cue(id) looks the cue up directly, without its cue list,
// so it also finds an orphan cue.
func rcCueExists(t *testing.T, client *graphql.Client, ctx context.Context, cueID string) bool {
	t.Helper()
	var resp struct {
		Cue *struct {
			ID string `json:"id"`
		} `json:"cue"`
	}

	err := client.Query(ctx, `
		query GetCue($id: ID!) {
			cue(id: $id) { id }
		}
	`, map[string]interface{}{"id": cueID}, &resp)

	require.NoError(t, err)
	return resp.Cue != nil
}

// TestUndoRedo_FixtureCreateRedoRestoresChannels creates a fixture and runs
// undo -> redo twice. Each redo must succeed and restore the original
// instance channel IDs. Before go#124, undo of a create left the channel rows
// behind and redo failed with "UNIQUE constraint failed: instance_channels.id".
func TestUndoRedo_FixtureCreateRedoRestoresChannels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	client := graphql.NewClient("")

	projectID := createTestProject(t, client, ctx, "Redo Cascade Fixture Test")
	defer rcDeleteProject(client, projectID)

	fixtureID := createTestFixture(t, client, ctx, projectID, "Cascade Fixture", 1)

	orig := rcFixtureChannelIDs(t, client, ctx, fixtureID)
	require.NotEmpty(t, orig)

	for cycle := 1; cycle <= 2; cycle++ {
		ok := t.Run(fmt.Sprintf("Cycle%d", cycle), func(t *testing.T) {
			success, msg := rcUndo(t, client, ctx, projectID)
			require.True(t, success, "undo of create should succeed (cycle %d): %s", cycle, msg)

			success, msg = rcRedo(t, client, ctx, projectID)
			require.True(t, success, "redo of create should succeed (cycle %d): %s", cycle, msg)

			assert.ElementsMatch(t, orig, rcFixtureChannelIDs(t, client, ctx, fixtureID),
				"channel IDs restored after redo (cycle %d)", cycle)
		})
		if !ok {
			// After a failed cycle the history pointer is not where the next
			// cycle expects it, so its undo would act on the wrong operation.
			break
		}
	}
}

// TestUndoRedo_CueListDeleteUndoRedoUndo deletes a cue list with two cues and
// runs undo -> redo -> undo. Every step must succeed, the cues must be gone
// after the redo, and the original cue IDs must come back after each undo.
// Before go#124, the redo's CueListRepository.Delete left the cues behind and
// the second undo failed with "UNIQUE constraint failed: cues.id".
func TestUndoRedo_CueListDeleteUndoRedoUndo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	client := graphql.NewClient("")

	projectID := createTestProject(t, client, ctx, "Redo Cascade CueList Test")
	defer rcDeleteProject(client, projectID)

	// Create a look for the cues
	var lookResp struct {
		CreateLook struct {
			ID string `json:"id"`
		} `json:"createLook"`
	}
	err := client.Mutate(ctx, `
		mutation CreateLook($input: CreateLookInput!) {
			createLook(input: $input) { id }
		}
	`, map[string]interface{}{
		"input": map[string]interface{}{
			"projectId":     projectID,
			"name":          "Cascade Look",
			"fixtureValues": []map[string]interface{}{},
		},
	}, &lookResp)
	require.NoError(t, err)
	lookID := lookResp.CreateLook.ID

	// Create the cue list
	var listResp struct {
		CreateCueList struct {
			ID string `json:"id"`
		} `json:"createCueList"`
	}
	err = client.Mutate(ctx, `
		mutation CreateCueList($input: CreateCueListInput!) {
			createCueList(input: $input) { id }
		}
	`, map[string]interface{}{
		"input": map[string]interface{}{
			"projectId": projectID,
			"name":      "Cascade Cue List",
		},
	}, &listResp)
	require.NoError(t, err)
	cueListID := listResp.CreateCueList.ID

	// Create two cues
	cueIDs := make([]string, 0, 2)
	for _, num := range []float64{1, 2} {
		var cueResp struct {
			CreateCue struct {
				ID string `json:"id"`
			} `json:"createCue"`
		}
		err = client.Mutate(ctx, `
			mutation CreateCue($input: CreateCueInput!) {
				createCue(input: $input) { id }
			}
		`, map[string]interface{}{
			"input": map[string]interface{}{
				"cueListId":   cueListID,
				"name":        fmt.Sprintf("Cascade Cue %g", num),
				"cueNumber":   num,
				"lookId":      lookID,
				"fadeInTime":  1.0,
				"fadeOutTime": 1.0,
			},
		}, &cueResp)
		require.NoError(t, err)
		cueIDs = append(cueIDs, cueResp.CreateCue.ID)
	}

	// Delete the cue list
	var deleteResp struct {
		DeleteCueList bool `json:"deleteCueList"`
	}
	err = client.Mutate(ctx, `
		mutation DeleteCueList($id: ID!) {
			deleteCueList(id: $id)
		}
	`, map[string]interface{}{"id": cueListID}, &deleteResp)
	require.NoError(t, err)
	require.True(t, deleteResp.DeleteCueList, "deleteCueList should return true")

	if !t.Run("UndoDeleteRestoresCues", func(t *testing.T) {
		success, msg := rcUndo(t, client, ctx, projectID)
		require.True(t, success, "undo of cue list delete should succeed: %s", msg)
		assert.ElementsMatch(t, cueIDs, rcCueListCueIDs(t, client, ctx, cueListID),
			"cue IDs restored after undo")
	}) {
		t.FailNow()
	}

	if !t.Run("RedoDeleteRemovesCueList", func(t *testing.T) {
		success, msg := rcRedo(t, client, ctx, projectID)
		require.True(t, success, "redo of cue list delete should succeed: %s", msg)

		var resp struct {
			CueList *struct {
				ID string `json:"id"`
			} `json:"cueList"`
		}
		err := client.Query(ctx, `
			query GetCueList($id: ID!) {
				cueList(id: $id) { id }
			}
		`, map[string]interface{}{"id": cueListID}, &resp)

		// cueList(id) returns null for a missing cue list, not an error.
		require.NoError(t, err)
		assert.Nil(t, resp.CueList, "cue list should be nil after redo")
	}) {
		t.FailNow()
	}

	// Not gated: SecondUndoRestoresCues runs even if this fails.
	t.Run("RedoDeleteRemovesCues", func(t *testing.T) {
		for _, id := range cueIDs {
			assert.False(t, rcCueExists(t, client, ctx, id), "cue %s should be gone after redo of cue list delete", id)
		}
	})

	t.Run("SecondUndoRestoresCues", func(t *testing.T) {
		success, msg := rcUndo(t, client, ctx, projectID)
		require.True(t, success, "second undo should succeed: %s", msg)
		assert.ElementsMatch(t, cueIDs, rcCueListCueIDs(t, client, ctx, cueListID),
			"cue IDs restored after second undo")
	})
}
