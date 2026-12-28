package executor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const jobYAML = "model: fast\nreview:\n  concurrency: 4\ngitlab:\n  - base_url: https://gl.example.com\n    token: ${GITLAB_TOKEN}\n"

// review is the review: section of a job's CODEREVIEW_CONFIG_YAML.
func review(t *testing.T, env map[string]string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(env["CODEREVIEW_CONFIG_YAML"]), &doc); err != nil {
		t.Fatal(err)
	}
	r, _ := doc["review"].(map[string]any)
	return r
}

// CLI 0.9.0 and later take the approval rule and the command footer from
// the config; the flags they removed must not be passed (issue #170).
func TestPolicyInConfig(t *testing.T) {
	for _, v := range []string{"0.9.0", "v0.10.2", "", "latest", "0.0.0-dev"} {
		task := Task{Kind: "review", URL: "u", Post: true, Commands: true, CLIVersion: v,
			Approval: &Approval{Block: "", MinScore: 0, Withdraw: false}, ConfigYAML: []byte(jobYAML)}
		args, err := Args(task)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(args, " ")
		if !strings.Contains(got, "--approve") || strings.Contains(got, "--approve-") || strings.Contains(got, "--commands") {
			t.Errorf("%q: args = %s", v, got)
		}
		env, err := Env(task)
		if err != nil {
			t.Fatal(err)
		}
		r := review(t, env)
		a, _ := r["approve"].(map[string]any)
		// Every field is explicit, so the CLI's defaults (major, withdraw)
		// never decide.
		if a["enabled"] != true || a["block"] != "none" || a["min_score"] != 0 || a["withdraw"] != false {
			t.Errorf("%q: review.approve = %v", v, a)
		}
		if r["commands"] != true || r["concurrency"] != 4 {
			t.Errorf("%q: review = %v", v, r)
		}
		if !strings.Contains(env["CODEREVIEW_CONFIG_YAML"], "${GITLAB_TOKEN}") || !strings.Contains(env["CODEREVIEW_CONFIG_YAML"], "model: fast") {
			t.Errorf("%q: the rest of the config must stay: %s", v, env["CODEREVIEW_CONFIG_YAML"])
		}
	}
}

// Older CLIs get the flags, and no config keys they don't know.
func TestPolicyAsFlags(t *testing.T) {
	task := Task{Kind: "review", URL: "u", Post: true, Commands: true, CLIVersion: "0.8.0",
		Approval: &Approval{Block: "minor", MinScore: 70, Withdraw: true}, ConfigYAML: []byte(jobYAML)}
	args, _ := Args(task)
	if got := strings.Join(args, " "); !strings.Contains(got, "--commands") || !strings.Contains(got, "--approve --approve-block minor --approve-min-score 70 --approve-withdraw=true") {
		t.Errorf("args = %s", got)
	}
	env, _ := Env(task)
	if env["CODEREVIEW_CONFIG_YAML"] != jobYAML {
		t.Errorf("config must be unchanged for an older CLI:\n%s", env["CODEREVIEW_CONFIG_YAML"])
	}
}

// Only reviews with an approval rule or the footer change the config.
func TestPolicyLeavesOtherTasks(t *testing.T) {
	for _, task := range []Task{
		{Kind: "review", URL: "u", CLIVersion: "0.9.0", ConfigYAML: []byte(jobYAML)},
		{Kind: "validate", Commands: true, Approval: &Approval{}, CLIVersion: "0.9.0", ConfigYAML: []byte(jobYAML)},
		{Kind: "diagram", URL: "u", Commands: true, CLIVersion: "0.9.0", ConfigYAML: []byte(jobYAML)},
	} {
		env, err := Env(task)
		if err != nil || env["CODEREVIEW_CONFIG_YAML"] != jobYAML {
			t.Errorf("%s: config changed: %v\n%s", task.Kind, err, env["CODEREVIEW_CONFIG_YAML"])
		}
	}
}

func TestImageVersion(t *testing.T) {
	for in, want := range map[string]string{
		"ghcr.io/divmora/code-review-bot:0.9.0":             "0.9.0",
		"ghcr.io/divmora/code-review-bot:0.8.0@sha256:abcd": "0.8.0",
		"ghcr.io/divmora/code-review-bot@sha256:abcd":       "",
		"ghcr.io/divmora/code-review-bot":                   "",
		"registry.local:5000/divmora/code-review-bot":       "",
		"registry.local:5000/divmora/code-review-bot:0.7.0": "0.7.0",
		"ghcr.io/divmora/code-review-bot:latest":            "latest",
	} {
		if got := ImageVersion(in); got != want {
			t.Errorf("ImageVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// The local executor asks its binary for the release: an old binary gets
// the flags.
func TestLocalVersionPicksFlags(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	bin := fakeCLI(t, `[ "$1" = version ] && { echo 0.8.0; exit 0; }
echo "$@" > `+argsFile+`
echo '{"posted":0}'`)
	l := &Local{Binary: bin}
	if _, err := l.Run(context.Background(), Task{Kind: "review", URL: "u", Post: true, Approval: &Approval{Block: "major"}}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(argsFile)
	if !strings.Contains(string(b), "--approve-block major") || l.Version(context.Background()) != "0.8.0" {
		t.Errorf("args = %s, version %q", b, l.Version(context.Background()))
	}
}

// A binary that hangs on "version" must not hold up cancellation.
func TestLocalVersionProbeCancels(t *testing.T) {
	bin := fakeCLI(t, `sleep 30`)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _ = (&Local{Binary: bin}).Run(ctx, Task{Kind: "review", URL: "u", Approval: &Approval{}})
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("cancel took %s", d)
	}
}

// 0.10.0 and later also get the security score check; 0.9.x would
// reject the key in config validate, so it is left out there.
func TestPolicySecurityScore(t *testing.T) {
	for v, want := range map[string]bool{"0.9.0": false, "0.9.3": false, "0.10.0": true, "v0.11.1": true, "": true, "latest": true} {
		task := Task{Kind: "review", URL: "u", Post: true, CLIVersion: v,
			Approval: &Approval{Block: "major", MinSecurityScore: 60}, ConfigYAML: []byte(jobYAML)}
		env, err := Env(task)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Contains(env["CODEREVIEW_CONFIG_YAML"], "min_security_score: 60")
		if got != want {
			t.Errorf("%q: min_security_score written = %v, want %v:\n%s", v, got, want, env["CODEREVIEW_CONFIG_YAML"])
		}
	}
	// 0 (off) is written too, so the CLI's default of 50 never decides.
	env, _ := Env(Task{Kind: "review", URL: "u", CLIVersion: "0.10.0", Approval: &Approval{}, ConfigYAML: []byte(jobYAML)})
	if !strings.Contains(env["CODEREVIEW_CONFIG_YAML"], "min_security_score: 0") {
		t.Errorf("an explicit 0 must be written:\n%s", env["CODEREVIEW_CONFIG_YAML"])
	}
}

// 0.27.0 and later are told whether unused deleted files count as checked;
// older releases don't know the key.
func TestPolicyUnusedDeletions(t *testing.T) {
	for v, want := range map[string]bool{"0.10.0": false, "0.26.1": false, "0.27.0": true, "0.27.1": true, "": true} {
		for _, on := range []bool{true, false} {
			env, err := Env(Task{Kind: "review", URL: "u", CLIVersion: v, Approval: &Approval{UnusedDeletions: on}, ConfigYAML: []byte(jobYAML)})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(env["CODEREVIEW_CONFIG_YAML"], "unused_deletions: "+strconv.FormatBool(on)); got != want {
				t.Errorf("%q: unused_deletions %v written = %v, want %v", v, on, got, want)
			}
		}
	}
}
