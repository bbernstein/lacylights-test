package crud

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bbernstein/lacylights-test/pkg/graphql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This file holds the contract for Project.lookBoards. Reading a project's
// lookBoards field must list exactly that project's own look boards, with
// their buttons, in the same order as the top-level lookBoards(projectId:)
// query. A project with no look boards must return an empty list ([]), not
// null, and must never show boards from another project.
//
// It is a regression guard for go#98 (Project.lookBoards always came back
// empty), which was fixed in go#128.

// lbButton is a look board button as the tests read it.
type lbButton struct {
	ID string `json:"id"`
}

// lbBoard is a look board as the tests read it.
type lbBoard struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Buttons []lbButton `json:"buttons"`
}

// lbCreateProject creates a project and registers its deletion as cleanup
// right away, so the project is removed even if the test fails later.
func lbCreateProject(t *testing.T, ctx context.Context, client *graphql.Client, name string) string {
	t.Helper()
	var resp struct {
		CreateProject struct {
			ID string `json:"id"`
		} `json:"createProject"`
	}
	err := client.Mutate(ctx, `
		mutation CreateProject($input: CreateProjectInput!) {
			createProject(input: $input) { id }
		}
	`, map[string]interface{}{
		"input": map[string]interface{}{"name": name},
	}, &resp)
	require.NoError(t, err)
	require.NotEmpty(t, resp.CreateProject.ID)
	id := resp.CreateProject.ID
	t.Cleanup(func() { lbDeleteProject(t, client, id) })
	return id
}

// lbDeleteProject removes a test project for good, with its own timeout, so
// cleanup still runs when the test's context has already expired.
// deleteProject only soft-deletes (it sets deleted_at and keeps the looks,
// boards and buttons), so the project is then permanently deleted, which
// removes those rows too. A failed delete is logged, not failed: cleanup
// problems must not fail the contract, but they should be visible.
func lbDeleteProject(t *testing.T, client *graphql.Client, projectID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	vars := map[string]interface{}{"id": projectID}
	if err := client.Mutate(ctx, `
		mutation DeleteProject($id: ID!) { deleteProject(id: $id) }
	`, vars, nil); err != nil {
		t.Logf("cleanup: deleteProject(%s) failed: %v", projectID, err)
		return
	}
	if err := client.Mutate(ctx, `
		mutation PermanentlyDeleteProject($id: ID!) { permanentlyDeleteProject(id: $id) }
	`, vars, nil); err != nil {
		t.Logf("cleanup: permanentlyDeleteProject(%s) failed: %v", projectID, err)
	}
}

// lbCreateBoard creates a look board in the project and returns its ID.
func lbCreateBoard(t *testing.T, ctx context.Context, client *graphql.Client, projectID, name string) string {
	t.Helper()
	var resp struct {
		CreateLookBoard struct {
			ID string `json:"id"`
		} `json:"createLookBoard"`
	}
	err := client.Mutate(ctx, `
		mutation CreateLookBoard($input: CreateLookBoardInput!) {
			createLookBoard(input: $input) { id }
		}
	`, map[string]interface{}{
		"input": map[string]interface{}{"projectId": projectID, "name": name},
	}, &resp)
	require.NoError(t, err)
	require.NotEmpty(t, resp.CreateLookBoard.ID)
	return resp.CreateLookBoard.ID
}

// lbAddButton adds a button for the look to the board and returns the
// button's ID.
func lbAddButton(t *testing.T, ctx context.Context, client *graphql.Client, boardID, lookID string) string {
	t.Helper()
	var resp struct {
		AddLookToBoard struct {
			ID string `json:"id"`
		} `json:"addLookToBoard"`
	}
	err := client.Mutate(ctx, `
		mutation AddLookToBoard($input: CreateLookBoardButtonInput!) {
			addLookToBoard(input: $input) { id }
		}
	`, map[string]interface{}{
		"input": map[string]interface{}{
			"lookBoardId": boardID,
			"lookId":      lookID,
			"layoutX":     0,
			"layoutY":     0,
		},
	}, &resp)
	require.NoError(t, err)
	require.NotEmpty(t, resp.AddLookToBoard.ID)
	return resp.AddLookToBoard.ID
}

// lbProjectBoards reads project(id) { lookBoards } and returns the list
// exactly as decoded: a JSON null stays a nil slice.
func lbProjectBoards(t *testing.T, ctx context.Context, client *graphql.Client, projectID string) []lbBoard {
	t.Helper()
	var resp struct {
		Project *struct {
			ID         string    `json:"id"`
			LookBoards []lbBoard `json:"lookBoards"`
		} `json:"project"`
	}
	err := client.Query(ctx, `
		query ProjectLookBoards($id: ID!) {
			project(id: $id) { id lookBoards { id name buttons { id } } }
		}
	`, map[string]interface{}{"id": projectID}, &resp)
	require.NoError(t, err)
	require.NotNil(t, resp.Project, "project %s should exist", projectID)
	return resp.Project.LookBoards
}

// lbTopLevelBoards reads the top-level lookBoards(projectId) query.
func lbTopLevelBoards(t *testing.T, ctx context.Context, client *graphql.Client, projectID string) []lbBoard {
	t.Helper()
	var resp struct {
		LookBoards []lbBoard `json:"lookBoards"`
	}
	err := client.Query(ctx, `
		query LookBoards($projectId: ID!) {
			lookBoards(projectId: $projectId) { id name buttons { id } }
		}
	`, map[string]interface{}{"projectId": projectID}, &resp)
	require.NoError(t, err)
	return resp.LookBoards
}

// lbIDs returns the board IDs in order. It never returns nil, so equality
// checks do not depend on nil versus empty.
func lbIDs(boards []lbBoard) []string {
	ids := []string{}
	for _, b := range boards {
		ids = append(ids, b.ID)
	}
	return ids
}

// lbButtonIDs returns the button IDs in order. It never returns nil.
func lbButtonIDs(buttons []lbButton) []string {
	ids := []string{}
	for _, b := range buttons {
		ids = append(ids, b.ID)
	}
	return ids
}

// TestProjectLookBoards checks that Project.lookBoards lists a project's own
// look boards with their buttons, in the same order as Query.lookBoards, and
// returns [] for a project without boards.
func TestProjectLookBoards(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client := graphql.NewClient("")
	suffix := time.Now().UnixNano()

	projectA := lbCreateProject(t, ctx, client, fmt.Sprintf("LookBoards Contract A %d", suffix))
	projectB := lbCreateProject(t, ctx, client, fmt.Sprintf("LookBoards Contract B %d", suffix))
	lookID := createTestLook(t, client, ctx, projectA, fmt.Sprintf("LookBoards Contract Look %d", suffix))
	require.NotEmpty(t, lookID)

	nameWithButton := fmt.Sprintf("LookBoards Contract Board 1 %d", suffix)
	nameEmpty := fmt.Sprintf("LookBoards Contract Board 2 %d", suffix)
	boardWithButton := lbCreateBoard(t, ctx, client, projectA, nameWithButton)
	boardEmpty := lbCreateBoard(t, ctx, client, projectA, nameEmpty)
	buttonID := lbAddButton(t, ctx, client, boardWithButton, lookID)
	boardsOfA := []string{boardWithButton, boardEmpty}

	t.Run("ProjectFieldMatchesTopLevelQuery", func(t *testing.T) {
		got := lbProjectBoards(t, ctx, client, projectA)
		want := lbTopLevelBoards(t, ctx, client, projectA)
		require.Len(t, got, 2, "project A should list both of its look boards")
		// require: the byID lookups below are meaningless if the IDs are wrong.
		require.ElementsMatch(t, boardsOfA, lbIDs(got))
		assert.Equal(t, lbIDs(want), lbIDs(got), "Project.lookBoards must use the same order as Query.lookBoards")
		byID := map[string]lbBoard{}
		for _, b := range got {
			byID[b.ID] = b
		}
		assert.Equal(t, nameWithButton, byID[boardWithButton].Name)
		assert.Equal(t, nameEmpty, byID[boardEmpty].Name)
		assert.Equal(t, []string{buttonID}, lbButtonIDs(byID[boardWithButton].Buttons), "the board's button should be listed under the project")
		require.NotNil(t, byID[boardEmpty].Buttons, "buttons must be [] not null")
		assert.Empty(t, byID[boardEmpty].Buttons)
	})

	t.Run("EmptyProjectReturnsEmptyList", func(t *testing.T) {
		got := lbProjectBoards(t, ctx, client, projectB)
		require.NotNil(t, got, "a project with no boards must return [] not null")
		assert.Empty(t, got, "project B has no look boards")
		for _, id := range lbIDs(got) {
			assert.NotContains(t, boardsOfA, id, "a board from project A appeared under project B")
		}
	})

	t.Run("ProjectsListAgrees", func(t *testing.T) {
		var resp struct {
			Projects []struct {
				ID         string    `json:"id"`
				LookBoards []lbBoard `json:"lookBoards"`
			} `json:"projects"`
		}
		err := client.Query(ctx, `
			query ProjectsLookBoards {
				projects { id lookBoards { id } }
			}
		`, nil, &resp)
		require.NoError(t, err)

		// Find A and B by ID; other projects may exist on a reused database.
		var boardsA, boardsB []lbBoard
		foundA, foundB := false, false
		for _, p := range resp.Projects {
			switch p.ID {
			case projectA:
				boardsA, foundA = p.LookBoards, true
			case projectB:
				boardsB, foundB = p.LookBoards, true
			}
		}
		require.True(t, foundA, "project A should be in the projects list")
		require.True(t, foundB, "project B should be in the projects list")

		// Check A against the boards this test created, not only against
		// Query.lookBoards: both queries read the same repository method,
		// so a bug there would make them agree on an empty list.
		assert.ElementsMatch(t, boardsOfA, lbIDs(boardsA), "projects{lookBoards} for A should list both of its look boards")
		assert.Equal(t, lbIDs(lbTopLevelBoards(t, ctx, client, projectA)), lbIDs(boardsA), "projects{lookBoards} for A must match Query.lookBoards")
		require.NotNil(t, boardsB, "projects{lookBoards} for B must be [] not null")
		assert.Empty(t, boardsB)
	})

	// Error case: an ID that matches no project returns project: null with
	// no GraphQL error, so lookBoards is never read and nothing leaks.
	t.Run("UnknownProjectIsNull", func(t *testing.T) {
		var resp struct {
			Project *struct {
				ID         string    `json:"id"`
				LookBoards []lbBoard `json:"lookBoards"`
			} `json:"project"`
		}
		err := client.Query(ctx, `
			query ProjectLookBoards($id: ID!) {
				project(id: $id) { id lookBoards { id } }
			}
		`, map[string]interface{}{"id": fmt.Sprintf("lookboards-contract-missing-%d", suffix)}, &resp)
		require.NoError(t, err)
		assert.Nil(t, resp.Project, "an unknown project ID should return null")
	})
}
