package artnetjob

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// wantArtnetPkgs is the exact set of contract packages that need Art-Net (ARTNET_CONTRACT_PKGS).
var wantArtnetPkgs = []string{
	contractPrefix + "dmx",
	contractPrefix + "effects",
	contractPrefix + "fade",
}

// run runs a command in the repository root with makeEnv() plus extra, and returns its combined
// output. It fails the test if the command fails.
func run(t *testing.T, extra []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = repoRoot(t)
	cmd.Env = append(makeEnv(), extra...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s failed: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

// setOf returns the distinct values of list, sorted.
func setOf(list []string) []string {
	s := slices.Clone(list)
	slices.Sort(s)
	return slices.Compact(s)
}

// minus returns the values of a that are not in b.
func minus(a, b []string) []string {
	var out []string
	for _, v := range a {
		if !slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}

// duplicates returns the values that appear more than once in list.
func duplicates(list []string) []string {
	seen := map[string]int{}
	var dups []string
	for _, v := range list {
		seen[v]++
		if seen[v] == 2 {
			dups = append(dups, v)
		}
	}
	return dups
}

// TestContractPackageSplit checks the Makefile's C15 split: the Art-Net set is exactly dmx, fade and
// effects; test-ci's set is every other contract package; and test-ci really runs that set.
func TestContractPackageSplit(t *testing.T) {
	requireTools(t, "make", "go")

	artnet := contractPaths(run(t, nil, "make", "-s", "list-artnet-contracts"))
	ci := contractPaths(run(t, nil, "make", "-s", "list-ci-contracts"))
	// Dry run: prints the recipe, runs nothing and contacts no server.
	dryRun := run(t, nil, "make", "-s", "-n", "test-ci", "GO_SERVER_URL=http://127.0.0.1:1/graphql")
	all := contractPaths(run(t, nil, "go", "list", "./contracts/..."))

	if len(all) == 0 {
		t.Fatal("go list ./contracts/... found no contract packages")
	}

	if missing, extra := minus(wantArtnetPkgs, artnet), minus(artnet, wantArtnetPkgs); len(missing) > 0 || len(extra) > 0 {
		t.Errorf("list-artnet-contracts must be exactly dmx, fade, effects: missing %v, extra %v", missing, extra)
	}
	if dups := duplicates(artnet); len(dups) > 0 {
		t.Errorf("list-artnet-contracts lists packages more than once: %v", dups)
	}

	var overlap []string
	for _, p := range ci {
		if slices.Contains(artnet, p) {
			overlap = append(overlap, p)
		}
	}
	if len(overlap) > 0 {
		t.Errorf("packages in both the CI set and the Art-Net set: %v", setOf(overlap))
	}

	union := setOf(append(slices.Clone(ci), artnet...))
	if missing, extra := minus(all, union), minus(union, all); len(missing) > 0 || len(extra) > 0 {
		t.Errorf("CI set + Art-Net set must equal go list ./contracts/...: missing %v, extra %v", missing, extra)
	}

	if !slices.Contains(ci, contractPrefix+"api") {
		t.Errorf("list-ci-contracts is missing %s; got %v", contractPrefix+"api", ci)
	}
	if dups := duplicates(ci); len(dups) > 0 {
		t.Errorf("list-ci-contracts lists packages more than once: %v", dups)
	}

	// test-ci must run exactly what list-ci-contracts prints, each package once.
	ran := contractPaths(dryRun)
	if missing, extra := minus(ci, ran), minus(ran, ci); len(missing) > 0 || len(extra) > 0 {
		t.Errorf("make -n test-ci runs a different package list than list-ci-contracts: missing %v, extra %v\n%s",
			missing, extra, dryRun)
	}
	if dups := duplicates(ran); len(dups) > 0 {
		t.Errorf("make -n test-ci names packages more than once: %v\n%s", dups, dryRun)
	}
	if !strings.Contains(dryRun, "SKIP_FADE_TESTS=1") {
		t.Errorf("make -n test-ci no longer sets SKIP_FADE_TESTS=1:\n%s", dryRun)
	}
}

// fakeGo records each call's arguments (one line per call) in $FAKE_GO_ARGS. `go list` prints
// nothing and fails, as if go list had broken; `go test` succeeds without running anything.
const fakeGo = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_GO_ARGS"
case "$1" in
  list) exit 1 ;;
  *) exit 0 ;;
esac
`

// TestCIContractListEmptyGuard checks that test-ci fails with a clear message, instead of passing with
// nothing run, when go list finds no contract packages, and that it still runs the workflow tests.
func TestCIContractListEmptyGuard(t *testing.T) {
	requireTools(t, "make", "bash")

	dir := t.TempDir()
	goPath := filepath.Join(dir, "go")
	if err := os.WriteFile(goPath, []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(dir, "args")

	cmd := exec.Command("make", "-s", "test-ci", "GO="+goPath, "GO_SERVER_URL=http://127.0.0.1:1/graphql")
	cmd.Dir = repoRoot(t)
	cmd.Env = append(makeEnv(), "FAKE_GO_ARGS="+argsFile)
	outBytes, err := cmd.CombinedOutput()
	out := string(outBytes)

	if err == nil {
		t.Errorf("make test-ci succeeded although go list found no contract packages:\n%s", out)
	}
	if !strings.Contains(out, "test-ci: no contract packages found") {
		t.Errorf("make test-ci output lacks the empty-list message:\n%s", out)
	}

	recorded, readErr := os.ReadFile(argsFile)
	if readErr != nil {
		t.Fatalf("the fake go was never called: %v\n%s", readErr, out)
	}
	calls := strings.Split(strings.TrimSpace(string(recorded)), "\n")

	ranWorkflows := false
	for _, call := range calls {
		args := strings.Fields(call)
		if len(args) == 0 || args[0] != "test" {
			continue
		}
		if slices.Contains(args, "./integration/workflows/...") {
			ranWorkflows = true
		}
		for _, a := range args {
			if strings.HasPrefix(a, "./contracts/") || strings.HasPrefix(a, contractPrefix) {
				t.Errorf("go test was called with contract package %s although the list was empty: go %s", a, call)
			}
		}
	}
	if !ranWorkflows {
		t.Errorf("the workflow tests (./integration/workflows/...) did not run; go calls:\n%s", recorded)
	}
}
