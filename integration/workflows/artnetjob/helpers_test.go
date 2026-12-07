package artnetjob

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// contractPrefix starts the import path of every contract test package.
const contractPrefix = "github.com/bbernstein/lacylights-test/contracts/"

// repoRoot returns the absolute path of the repository root (three levels above this package).
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatalf("finding the repository root: %v", err)
	}
	return root
}

// requireTools skips the test when a tool is missing locally, and fails it in CI (CI is set), where
// every tool must be present so a test can never pass by skipping.
func requireTools(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatalf("%s is required: %v", tool, err)
			}
			t.Skipf("%s is required (install it to run these tests): %v", tool, err)
		}
	}
}

// makeEnv returns this process's environment without MAKEFLAGS, MFLAGS and MAKELEVEL. These tests
// run inside `make test-ci` / `make test-workflows`, so without this a child make would act as a
// sub-make and could print "Entering directory" lines or jobserver warnings into the output the
// tests parse.
func makeEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "MAKEFLAGS", "MFLAGS", "MAKELEVEL":
			continue
		}
		env = append(env, kv)
	}
	return env
}

// contractPaths returns the whitespace-separated tokens of out that are contract package import
// paths, in order, so stray output lines never become fake packages.
func contractPaths(out string) []string {
	var paths []string
	for _, tok := range strings.Fields(out) {
		if strings.HasPrefix(tok, contractPrefix) {
			paths = append(paths, tok)
		}
	}
	return paths
}
