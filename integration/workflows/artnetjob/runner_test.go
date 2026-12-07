package artnetjob

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGoRunner stands in for go when the script runs the Art-Net packages. It records its
// arguments in $FAKE_GO_ARGS and its environment in $FAKE_GO_ENV, prints $FAKE_GO_OUTPUT and exits
// with $FAKE_GO_EXIT.
const fakeGoRunner = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_GO_ARGS"
env > "$FAKE_GO_ENV"
printf '%b\n' "$FAKE_GO_OUTPUT"
exit "$FAKE_GO_EXIT"
`

const (
	systemInfoOK = `{"data":{"systemInfo":{"artnetEnabled":true,"artnetBroadcastAddress":"127.0.0.1"}}}`
	goOutputPass = `--- PASS: TestA (0.01s)\nok  pkg 0.1s`
)

// runnerCase is one run of scripts/run-artnet-contracts.sh.
type runnerCase struct {
	name        string
	body        string // systemInfo response body
	status      int    // HTTP status for body (0 means 200)
	unreachable bool   // point the script at a closed server
	goOutput    string // fake go's output (printf %b)
	goExit      int
	pkgs        []string
	extraEnv    []string

	wantExit    int
	wantOut     []string // substrings the script's output must contain
	wantGo      bool     // whether the fake go must have been started
	wantGoEnv   []string // lines go's environment must contain
	wantNoGoEnv []string // variable names go's environment must not contain
}

var artnetPkgArgs = []string{"./contracts/dmx/...", "./contracts/fade/...", "./contracts/effects/..."}

// TestRunArtnetContracts runs scripts/run-artnet-contracts.sh against a fake GraphQL server and a
// fake go, and checks its preflight, skip, no-pass and exit-status rules.
func TestRunArtnetContracts(t *testing.T) {
	requireTools(t, "bash", "curl", "jq")

	script := filepath.Join(repoRoot(t), "scripts", "run-artnet-contracts.sh")

	cases := []runnerCase{
		{
			name: "ok", body: systemInfoOK, goOutput: goOutputPass, pkgs: artnetPkgArgs,
			wantExit: 0, wantOut: []string{"artnet preflight: OK"}, wantGo: true,
			wantGoEnv: []string{"ARTNET_BROADCAST=127.0.0.1", "ARTNET_LISTEN_PORT=6454"},
		},
		{
			name: "art-net off", pkgs: artnetPkgArgs, goOutput: goOutputPass,
			body:     `{"data":{"systemInfo":{"artnetEnabled":false,"artnetBroadcastAddress":"127.0.0.1"}}}`,
			wantExit: 2, wantOut: []string{"artnet preflight: FAILED", "artnetEnabled=false"},
		},
		{
			name: "wrong broadcast", pkgs: artnetPkgArgs, goOutput: goOutputPass,
			body:     `{"data":{"systemInfo":{"artnetEnabled":true,"artnetBroadcastAddress":"255.255.255.255"}}}`,
			wantExit: 2, wantOut: []string{"artnet preflight: FAILED", "255.255.255.255"},
		},
		{
			name: "graphql error", pkgs: artnetPkgArgs, goOutput: goOutputPass,
			body:     `{"errors":[{"message":"boom"}]}`,
			wantExit: 2, wantOut: []string{"artnet preflight: FAILED"},
		},
		{
			name: "not json", pkgs: artnetPkgArgs, goOutput: goOutputPass,
			body: `<html>oops</html>`, status: http.StatusInternalServerError,
			wantExit: 2, wantOut: []string{"artnet preflight: FAILED"},
		},
		{
			name: "unreachable", pkgs: artnetPkgArgs, goOutput: goOutputPass, unreachable: true,
			wantExit: 2, wantOut: []string{"artnet preflight: cannot reach"},
		},
		{
			name: "skip", body: systemInfoOK, pkgs: artnetPkgArgs,
			goOutput: `--- PASS: TestA (0.01s)\n--- SKIP: TestB (0.00s)`,
			wantExit: 1, wantOut: []string{"1 test(s) skipped", "TestB"}, wantGo: true,
		},
		{
			name: "subtest skip", body: systemInfoOK, pkgs: artnetPkgArgs,
			goOutput: `--- PASS: TestA (0.01s)\n    --- SKIP: TestA/sub (0.00s)`,
			wantExit: 1, wantOut: []string{"skipped", "TestA/sub"}, wantGo: true,
		},
		{
			name: "go fails", body: systemInfoOK, pkgs: artnetPkgArgs,
			goOutput: `--- PASS: TestA (0.01s)\n--- FAIL: TestB (0.01s)`, goExit: 1,
			wantExit: 1, wantGo: true,
		},
		{
			name: "no tests passed", body: systemInfoOK, pkgs: artnetPkgArgs,
			goOutput: `?   pkg [no test files]`,
			wantExit: 1, wantOut: []string{"no tests passed"}, wantGo: true,
		},
		{
			name: "clears skip vars", body: systemInfoOK, goOutput: goOutputPass, pkgs: artnetPkgArgs,
			extraEnv: []string{"SKIP_FADE_TESTS=1", "SKIP_DMX_TESTS=1", "SKIP_EFFECT_TESTS=1"},
			wantExit: 0, wantGo: true,
			wantNoGoEnv: []string{"SKIP_FADE_TESTS", "SKIP_DMX_TESTS", "SKIP_EFFECT_TESTS"},
		},
		{
			name: "no package args", body: systemInfoOK, goOutput: goOutputPass,
			wantExit: 2, wantOut: []string{"usage:"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runRunnerCase(t, script, tc)
		})
	}
}

// runRunnerCase runs one case and checks its results.
func runRunnerCase(t *testing.T, script string, tc runnerCase) {
	var url string
	if tc.unreachable {
		srv := httptest.NewServer(http.NotFoundHandler())
		url = srv.URL + "/graphql"
		srv.Close()
	} else {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "POST only", http.StatusMethodNotAllowed)
				return
			}
			status := tc.status
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, tc.body)
		}))
		t.Cleanup(srv.Close)
		url = srv.URL + "/graphql"
	}

	dir := t.TempDir()
	goPath := filepath.Join(dir, "fakego")
	if err := os.WriteFile(goPath, []byte(fakeGoRunner), 0o755); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(dir, "go-args")
	envFile := filepath.Join(dir, "go-env")
	logFile := filepath.Join(dir, "log")

	cmd := exec.Command("bash", append([]string{script}, tc.pkgs...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"),
		"GO=" + goPath,
		"GRAPHQL_ENDPOINT=" + url,
		"ARTNET_LISTEN_PORT=6454",
		"ARTNET_TEST_LOG=" + logFile,
		"FAKE_GO_ARGS=" + argsFile,
		"FAKE_GO_ENV=" + envFile,
		"FAKE_GO_OUTPUT=" + tc.goOutput,
		fmt.Sprintf("FAKE_GO_EXIT=%d", tc.goExit),
	}, tc.extraEnv...)
	outBytes, err := cmd.CombinedOutput()
	out := string(outBytes)

	exit := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("running the script: %v\n%s", err, out)
		}
		exit = exitErr.ExitCode()
	}
	if exit != tc.wantExit {
		t.Errorf("exit code = %d, want %d\n%s", exit, tc.wantExit, out)
	}
	for _, want := range tc.wantOut {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	argsBytes, argsErr := os.ReadFile(argsFile)
	goRan := argsErr == nil
	if goRan != tc.wantGo {
		t.Fatalf("go started = %v, want %v\nscript output:\n%s", goRan, tc.wantGo, out)
	}
	if !goRan {
		return
	}

	args := strings.TrimSpace(string(argsBytes))
	wantArgs := "test -v -count=1 -p 1 -timeout 20m " + strings.Join(tc.pkgs, " ")
	if args != wantArgs {
		t.Errorf("go args = %q, want %q", args, wantArgs)
	}

	envBytes, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("reading go's environment: %v", err)
	}
	envLines := strings.Split(string(envBytes), "\n")
	hasLine := func(line string) bool {
		for _, l := range envLines {
			if l == line {
				return true
			}
		}
		return false
	}
	for _, want := range append([]string{"GRAPHQL_ENDPOINT=" + url}, tc.wantGoEnv...) {
		if !hasLine(want) {
			t.Errorf("go's environment lacks %s", want)
		}
	}
	for _, name := range tc.wantNoGoEnv {
		for _, l := range envLines {
			if strings.HasPrefix(l, name+"=") {
				t.Errorf("go's environment still has %s", l)
			}
		}
	}

	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("reading the test log: %v", err)
	}
	firstLine, _, _ := strings.Cut(tc.goOutput, `\n`)
	if !strings.Contains(string(logBytes), firstLine) {
		t.Errorf("the test log lacks go's output %q:\n%s", firstLine, logBytes)
	}
}
