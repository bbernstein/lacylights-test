package artnetjob

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The step names of the artnet-contracts job that these tests look up.
const (
	artnetJobName       = "artnet-contracts"
	guardStepName       = "Install Art-Net loopback guard"
	startStepName       = "Start lacylights-go server (Art-Net on, loopback only)"
	testStepName        = "Run Art-Net contract tests"
	stopStepName        = "Stop lacylights-go server"
	guardCheckStepName  = "Check Art-Net loopback guard"
	uploadStepName      = "Upload Art-Net logs"
	guardCheckIf        = "always() && steps.guard.outcome != 'skipped'"
	guardInstallCmdIPv4 = "sudo iptables -I OUTPUT 1 -p udp --dport 6454 ! -d 127.0.0.0/8 -m comment --comment lacylights-artnet-guard -j DROP"
	guardInstallCmdIPv6 = "sudo ip6tables -I OUTPUT 1 -p udp --dport 6454 ! -d ::1/128 -m comment --comment lacylights-artnet-guard -j DROP"
)

// workflowStep is the part of a GitHub Actions step these tests read. continue-on-error may be a
// bool or an expression, so it is kept as a raw node: any value at all counts as set.
type workflowStep struct {
	Name             string            `yaml:"name"`
	ID               string            `yaml:"id"`
	If               string            `yaml:"if"`
	Uses             string            `yaml:"uses"`
	Run              string            `yaml:"run"`
	With             map[string]string `yaml:"with"`
	Env              map[string]string `yaml:"env"`
	WorkingDirectory string            `yaml:"working-directory"`
	ContinueOnError  yaml.Node         `yaml:"continue-on-error"`
}

// workflowJob is the part of a job these tests read.
type workflowJob struct {
	ContinueOnError yaml.Node      `yaml:"continue-on-error"`
	Steps           []workflowStep `yaml:"steps"`
}

type workflowFile struct {
	Jobs map[string]workflowJob `yaml:"jobs"`
}

// loadTestWorkflow decodes .github/workflows/test.yml.
func loadTestWorkflow(t *testing.T) workflowFile {
	t.Helper()
	path := filepath.Join(repoRoot(t), ".github", "workflows", "test.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var wf workflowFile
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	return wf
}

// requireJob returns the named job, failing the test when it is missing.
func requireJob(t *testing.T, wf workflowFile, name string) workflowJob {
	t.Helper()
	job, ok := wf.Jobs[name]
	if !ok {
		t.Fatalf("job %q not found in test.yml", name)
	}
	return job
}

// stepIndex returns the index of the step with the given name, failing the test when it is missing.
func stepIndex(t *testing.T, job workflowJob, name string) int {
	t.Helper()
	for i, s := range job.Steps {
		if s.Name == name {
			return i
		}
	}
	t.Fatalf("step %q not found", name)
	return -1
}

func TestArtnetJobOrderAndEnv(t *testing.T) {
	wf := loadTestWorkflow(t)
	job := requireJob(t, wf, artnetJobName)

	guardIdx := -1
	for i, s := range job.Steps {
		if s.ID == "guard" {
			guardIdx = i
		}
	}
	if guardIdx < 0 {
		t.Fatal("no step has id: guard")
	}
	if got := job.Steps[guardIdx].Name; got != guardStepName {
		t.Errorf("step with id guard is named %q, want %q", got, guardStepName)
	}
	startIdx := stepIndex(t, job, startStepName)
	testIdx := stepIndex(t, job, testStepName)
	stopIdx := stepIndex(t, job, stopStepName)
	checkIdx := stepIndex(t, job, guardCheckStepName)
	uploadIdx := stepIndex(t, job, uploadStepName)

	order := []struct {
		name string
		idx  int
	}{
		{"guard", guardIdx}, {"server start", startIdx}, {"tests", testIdx}, {"server stop", stopIdx}, {"guard check", checkIdx},
	}
	for i := 1; i < len(order); i++ {
		if order[i-1].idx >= order[i].idx {
			t.Errorf("step %q (index %d) must come before step %q (index %d)",
				order[i-1].name, order[i-1].idx, order[i].name, order[i].idx)
		}
	}

	guard := job.Steps[guardIdx]
	for _, cmd := range []string{guardInstallCmdIPv4, guardInstallCmdIPv6} {
		if !strings.Contains(guard.Run, cmd) {
			t.Errorf("guard step run is missing %q", cmd)
		}
	}

	start := job.Steps[startIdx]
	wantEnv := map[string]string{
		"PORT":               "4001",
		"AUTH_ENABLED":       "false",
		"ARTNET_ENABLED":     "true",
		"ARTNET_BROADCAST":   "127.0.0.1",
		"ARTNET_PORT":        "6454",
		"DATABASE_URL":       "file:./artnet.db",
		"OFL_IMPORT_ENABLED": "false",
	}
	if len(start.Env) != len(wantEnv) {
		t.Errorf("server start env has %d keys %v, want exactly %v", len(start.Env), start.Env, wantEnv)
	}
	for k, v := range wantEnv {
		if got, ok := start.Env[k]; !ok || got != v {
			t.Errorf("server start env %s = %q (set: %v), want %q", k, got, ok, v)
		}
	}
	if !strings.Contains(start.Run, "rm -f artnet.db") {
		t.Error("server start run must remove artnet.db so the server starts from a fresh database")
	}

	if got := strings.TrimSpace(job.Steps[testIdx].Run); got != "make test-artnet" {
		t.Errorf("test step run = %q, want %q", got, "make test-artnet")
	}

	for _, idx := range []int{stopIdx, uploadIdx} {
		if !strings.Contains(job.Steps[idx].If, "always()") {
			t.Errorf("step %q if = %q, want it to contain always()", job.Steps[idx].Name, job.Steps[idx].If)
		}
	}

	// With no if:, a step runs only when every earlier step succeeded, so the server never starts
	// (and the tests never run) when the guard step failed.
	for _, idx := range []int{startIdx, testIdx} {
		if job.Steps[idx].If != "" {
			t.Errorf("step %q must have no if:, got %q", job.Steps[idx].Name, job.Steps[idx].If)
		}
	}

	// continue-on-error would turn a red job green.
	if isSet(job.ContinueOnError) {
		t.Errorf("job %s must not set continue-on-error", artnetJobName)
	}
	for _, idx := range []int{guardIdx, startIdx, testIdx, checkIdx} {
		if isSet(job.Steps[idx].ContinueOnError) {
			t.Errorf("step %q must not set continue-on-error", job.Steps[idx].Name)
		}
	}

	check := job.Steps[checkIdx]
	if strings.Contains(check.Run, "${{") {
		t.Error("guard check run must contain no ${{ }} expressions, so the test runs exactly the shell CI runs")
	}
	if check.If != guardCheckIf {
		t.Errorf("guard check if = %q, want %q", check.If, guardCheckIf)
	}

	path := job.Steps[uploadIdx].With["path"]
	for _, f := range []string{"artnet-server.log", "artnet-contracts.log"} {
		if !strings.Contains(path, f) {
			t.Errorf("upload step with.path = %q, want it to name %s", path, f)
		}
	}
}

func TestRequiredJobsUnchanged(t *testing.T) {
	wf := loadTestWorkflow(t)
	for _, name := range []string{"test", "lint", "e2e"} {
		requireJob(t, wf, name)
	}

	test := wf.Jobs["test"]
	start := test.Steps[stepIndex(t, test, "Start lacylights-go server")]
	if got := start.Env["ARTNET_ENABLED"]; got != "false" {
		t.Errorf("test job server ARTNET_ENABLED = %q, want %q", got, "false")
	}
	if got := strings.TrimSpace(test.Steps[stepIndex(t, test, "Run CI tests")].Run); got != "make test-ci" {
		t.Errorf("test job Run CI tests run = %q, want %q", got, "make test-ci")
	}

	protection := filepath.Join(repoRoot(t), "scripts", "enable-branch-protection.sh")
	data, err := os.ReadFile(protection)
	if err != nil {
		t.Fatalf("reading %s: %v", protection, err)
	}
	if strings.Contains(string(data), artnetJobName) {
		t.Errorf("%s must not list %s: the job is not a required check", protection, artnetJobName)
	}
}

// Fake iptables -L OUTPUT -v -n -x listings.
const (
	iptHeader = "Chain OUTPUT (policy ACCEPT 0 packets, 0 bytes)\n" +
		"    pkts      bytes target     prot opt in     out     source               destination\n"
	iptV4Rule = "       %s        0 DROP       17   --  *      *       0.0.0.0/0           !127.0.0.0/8          udp dpt:6454 /* lacylights-artnet-guard */\n"
	iptV6Rule = "       %s        0 DROP       17   --  *      *       ::/0                !::1                  udp dpt:6454 /* lacylights-artnet-guard */\n"
	// An untagged DROP rule for the same port: not ours, so it must not count as the guard.
	iptV4Untagged = "       0        0 DROP       17   --  *      *       0.0.0.0/0           !127.0.0.0/8          udp dpt:6454\n"
)

func v4Rule(count string) string { return strings.Replace(iptV4Rule, "%s", count, 1) }
func v6Rule(count string) string { return strings.Replace(iptV6Rule, "%s", count, 1) }

func TestGuardCheckStep(t *testing.T) {
	requireTools(t, "bash")
	wf := loadTestWorkflow(t)
	job := requireJob(t, wf, artnetJobName)
	script := job.Steps[stepIndex(t, job, guardCheckStepName)].Run
	if strings.TrimSpace(script) == "" {
		t.Fatal("guard check step has an empty run")
	}

	cases := []struct {
		name     string
		v4, v6   string
		wantOK   bool
		wantOuts []string
	}{
		{
			name:   "both zero",
			v4:     iptHeader + v4Rule("0"),
			v6:     iptHeader + v6Rule("0"),
			wantOK: true,
			wantOuts: []string{
				"iptables Art-Net guard: 0 packets dropped",
				"ip6tables Art-Net guard: 0 packets dropped",
			},
		},
		{
			name:     "v4 dropped 3",
			v4:       iptHeader + v4Rule("3"),
			v6:       iptHeader + v6Rule("0"),
			wantOuts: []string{"::error::iptables Art-Net guard dropped 3 packet(s)"},
		},
		{
			name:     "v6 rule missing",
			v4:       iptHeader + v4Rule("0"),
			v6:       iptHeader,
			wantOuts: []string{"::error::ip6tables Art-Net guard rule is missing"},
		},
		{
			name:     "v4 untagged rule is missing",
			v4:       iptHeader + iptV4Untagged,
			v6:       iptHeader + v6Rule("0"),
			wantOuts: []string{"::error::iptables Art-Net guard rule is missing"},
		},
		{
			name:     "v4 two tagged lines are summed",
			v4:       iptHeader + v4Rule("0") + v4Rule("2"),
			v6:       iptHeader + v6Rule("0"),
			wantOuts: []string{"::error::iptables Art-Net guard dropped 2 packet(s)"},
		},
		{
			name: "both fail, both reported",
			v4:   iptHeader + v4Rule("3"),
			v6:   iptHeader,
			wantOuts: []string{
				"::error::iptables Art-Net guard dropped 3 packet(s)",
				"::error::ip6tables Art-Net guard rule is missing",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGuardCheck(t, script, tc.v4, tc.v6)
			if tc.wantOK && err != nil {
				t.Errorf("guard check failed, want success: %v\n%s", err, out)
			}
			if !tc.wantOK && err == nil {
				t.Errorf("guard check succeeded, want failure\n%s", out)
			}
			for _, want := range tc.wantOuts {
				if !strings.Contains(out, want) {
					t.Errorf("output is missing %q\n%s", want, out)
				}
			}
		})
	}
}

// runGuardCheck runs the guard-check shell the way Actions runs a step with no shell: key
// (bash -e <file>), with fake sudo, iptables and ip6tables first on PATH.
func runGuardCheck(t *testing.T, script, v4, v6 string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakes := map[string]string{
		"sudo":      "#!/usr/bin/env bash\nexec \"$@\"\n",
		"iptables":  "#!/usr/bin/env bash\ncat \"$FAKE_IPT4\"\n",
		"ip6tables": "#!/usr/bin/env bash\ncat \"$FAKE_IPT6\"\n",
	}
	for name, body := range fakes {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{"ipt4.txt": v4, "ipt6.txt": v6, "step.sh": script}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command("bash", "-e", filepath.Join(dir, "step.sh"))
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + dir,
		"FAKE_IPT4=" + filepath.Join(dir, "ipt4.txt"),
		"FAKE_IPT6=" + filepath.Join(dir, "ipt6.txt"),
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// isSet reports whether a YAML key was present (its node has a kind).
func isSet(n yaml.Node) bool { return n.Kind != 0 }
