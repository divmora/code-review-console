// Package executor runs the codereview CLI for one job: as a local
// process, a Docker container or a Kubernetes Job. Every executor uses the
// same contract: arguments and environment in, JSON on stdout, logs on
// stderr, exit code 0 on success.
package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/divmora/code-review-console/internal/config"
)

// Task is one CLI invocation.
type Task struct {
	ID   string // unique, used for container/Job names
	Kind string // "review", "diagram", "labels", "ask", "learn" or "validate"
	URL  string // pull/merge request web URL (an issue's for "labels" with Post)

	Full     bool // review every file, ignore previous reviews
	Auto     bool // apply auto_review rules (push-triggered)
	Post     bool // publish to the PR
	Commands bool // advertise @bot commands in the summary
	// ScoreLabels and CommitStatus pass --score-labels / --commit-status.
	ScoreLabels  bool
	CommitStatus bool
	// Approval passes --approve and its rule (nil: no approval).
	Approval *Approval
	Question string

	// Overrides are admin settings, passed as CODEREVIEW_OVERRIDES.
	Overrides any
	// ConfigYAML is the engine config. It references secrets as ${VAR};
	// it must not contain secret values.
	ConfigYAML []byte
	// Env holds secrets and settings for the job (tokens, provider keys).
	Env map[string]string
	// Checkout, for a review, is where to fetch the PR head from before
	// the CLI runs (cross-file context). Nil: no checkout.
	Checkout *Checkout
	// CLIVersion is the code-review-bot release that runs the task. The
	// executor sets it (the image tag, or the local binary's version); it
	// decides how the approval rule and the command footer are passed.
	// Empty or not a release (latest, a digest, a dev build): current.
	CLIVersion string
}

// Result is what a run produced.
type Result struct {
	Skipped    bool
	SkipReason string
	// Raw is the CLI's JSON output for reviews.
	Raw       json.RawMessage
	Posted    int
	Rejected  int
	Files     int
	TokensIn  int
	TokensOut int
	Model     string
	Partial   bool // some batches failed
	TooLarge  bool // over max_files, nothing reviewed (before code-review-bot 0.26.0)
	// ChangedFiles and CoveredFiles say how much of the pull request has been
	// reviewed so far, when files over max_files were left for the next review
	// (code-review-bot 0.26.0; else both 0).
	ChangedFiles, CoveredFiles int
	// FilesIncomplete says why the code host's list of changed files was cut
	// short: some files weren't reviewed, and the CLI doesn't approve
	// (code-review-bot 0.27.2; "" when every file is known).
	FilesIncomplete string
	Answer          string // for ask
	// Scores are the review's scores (nil when the CLI gave none).
	Scores *Scores
	// Approval is what the CLI did with the bot's approval (approved,
	// already_approved, withdrawn, not_approved, unchanged, failed; empty
	// without --approve), and ApprovalReason why.
	Approval       string
	ApprovalReason string
	// Stale says a newer commit (CurrentHead) was pushed while the review
	// ran (code-review-bot 0.13.0+): the CLI then posted nothing, or, when
	// the push landed after its comments went out, left the approval alone
	// (Approval "stale").
	Stale       bool
	CurrentHead string
	// Ended is "merged" or "closed" when the merge request was merged or
	// closed while the review ran (code-review-bot issue #84: JSON
	// merged_during_review / closed_during_review); the CLI then reports
	// Approval "not_needed".
	Ended string
	// Diagram: the review drew (or kept) a flow diagram; DiagramTokens is
	// what drawing it cost (in and out); DiagramNote why none was drawn.
	Diagram       bool
	DiagramTokens int
	DiagramNote   string
	// Labels are the project labels the review picked (issue #162; nil
	// when labels are off), LabelsMode suggest or apply, LabelsApplied
	// and LabelsRemoved what apply mode changed on the PR, LabelsTokens
	// what picking them cost (in and out).
	Labels        []string
	LabelsMode    string
	LabelsApplied []string
	LabelsRemoved []string
	LabelsTokens  int
	// LabelsCovered (kind "labels") says the issue already had a label in
	// every scope, so the model wasn't asked; Warnings what went wrong
	// without failing the run, such as labels the host refused to set.
	LabelsCovered bool
	Warnings      []string
	// Unreadable is set when the CLI succeeded but its result couldn't be
	// read in full (see parseMerged); the counts are a best effort.
	Unreadable string
	// Logs is the tail of stderr.
	Logs string
}

// Scores rate a review's change from 1 to 100 (the CLI's "scores").
type Scores struct {
	Quality         int `json:"quality"`
	Security        int `json:"security"`
	Maintainability int `json:"maintainability"`
}

// Approval is the bot's approval rule (see settings.Stored.Approve).
type Approval struct {
	// Block is the lowest severity that blocks approval, or "none".
	Block    string
	MinScore int
	// MinSecurityScore also needs the security score at least this high
	// (0: off). Only code-review-bot 0.10.0 and later take it.
	MinSecurityScore int
	Withdraw         bool
	// UnusedDeletions counts a deleted file no model reads as checked when
	// nothing left in the repository names it. Only code-review-bot 0.27.0
	// and later take it.
	UnusedDeletions bool
}

// policyInConfig reports whether the CLI takes the approval rule and the
// command footer from its config (0.9.0 and later) rather than as flags.
func policyInConfig(t Task) bool {
	ok, _ := config.CLIAtLeast(t.CLIVersion, config.ConfigPolicyCLIVersion)
	return ok
}

// needsVersion reports whether the CLI release changes how t is passed:
// only a review with an approval rule or the command footer.
func needsVersion(t Task) bool {
	return t.Kind == "review" && (t.Approval != nil || t.Commands)
}

// ImageVersion is the tag of an image reference ("0.9.0" for
// "ghcr.io/divmora/code-review-bot:0.9.0@sha256:..."), or "" without one.
func ImageVersion(image string) string {
	ref, _, _ := strings.Cut(image, "@")
	i := strings.LastIndex(ref, ":")
	if i < 0 || strings.Contains(ref[i:], "/") {
		return ""
	}
	return ref[i+1:]
}

func firstNonEmpty(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// Executor runs tasks.
type Executor interface {
	Name() string
	Run(ctx context.Context, t Task) (*Result, error)
}

// Args builds the CLI arguments for a task. Secrets never appear here.
func Args(t Task) ([]string, error) {
	switch t.Kind {
	case "review":
		args := []string{"review", t.URL, "--format", "json"}
		if t.Post {
			args = append(args, "--post")
		}
		if t.Full {
			args = append(args, "--full")
		}
		if t.Auto {
			args = append(args, "--auto")
		}
		inConfig := policyInConfig(t)
		if t.Commands && !inConfig {
			args = append(args, "--commands")
		}
		if t.ScoreLabels {
			args = append(args, "--score-labels")
		}
		if t.CommitStatus {
			args = append(args, "--commit-status")
		}
		if a := t.Approval; a != nil {
			args = append(args, "--approve")
			// 0.9.0 and later read the rule from review.approve (see Env).
			if !inConfig {
				args = append(args, "--approve-block", firstNonEmpty(a.Block, "none"), "--approve-min-score", strconv.Itoa(a.MinScore))
				// Always explicit: the CLI's default changed to on in 0.6, so
				// "leave it" must say =false (older CLIs accept that too).
				args = append(args, "--approve-withdraw="+strconv.FormatBool(a.Withdraw))
			}
		}
		return args, nil
	case "diagram":
		// "@bot diagram": draw the flow for the current head from the last
		// review, and replace the diagram in the summary (CLI 0.7.0+).
		args := []string{"review", t.URL, "--diagram-only", "--format", "json"}
		if t.Post {
			args = append(args, "--post")
		}
		return args, nil
	case "labels":
		// Picks labels for an issue (CLI 0.15.0+), or without Post for a
		// pull request (0.16.0+).
		args := []string{"labels", t.URL, "--format", "json"}
		if t.Post {
			args = append(args, "--post")
		}
		return args, nil
	case "validate":
		// Checks the job config and overrides with the binary that runs reviews.
		return []string{"config", "validate", "--format", "json"}, nil
	case "learn":
		// Reads CODEREVIEW_LEARN_INPUT; prints whether it holds a learning.
		return []string{"learn"}, nil
	case "ask":
		if strings.TrimSpace(t.Question) == "" {
			return nil, errors.New("ask: empty question")
		}
		args := []string{"ask", t.URL, t.Question}
		if t.Post {
			args = append(args, "--post")
		}
		return args, nil
	}
	return nil, fmt.Errorf("unknown task kind %q", t.Kind)
}

// Env builds the job environment: config, overrides and secrets.
func Env(t Task) (map[string]string, error) {
	env := map[string]string{}
	for k, v := range t.Env {
		env[k] = v
	}
	cfg, err := reviewPolicy(t)
	if err != nil {
		return nil, err
	}
	if len(cfg) > 0 {
		env["CODEREVIEW_CONFIG_YAML"] = string(cfg)
	}
	if t.Overrides != nil {
		b, err := json.Marshal(t.Overrides)
		if err != nil {
			return nil, err
		}
		if string(b) != "null" && string(b) != "{}" {
			env["CODEREVIEW_OVERRIDES"] = string(b)
		}
	}
	return env, nil
}

// ParseOutput turns CLI stdout into a Result.
func ParseOutput(kind string, stdout []byte) (*Result, error) {
	res := &Result{}
	switch kind {
	case "ask":
		res.Answer = strings.TrimSpace(string(stdout))
		return res, nil
	case "labels":
		return parseIssueLabels(stdout)
	case "validate", "learn":
		out := bytes.TrimSpace(stdout)
		if !json.Valid(out) {
			return nil, errors.New("codereview config validate produced no JSON (is the CLI older than config validate?)")
		}
		res.Raw = json.RawMessage(out)
		return res, nil
	}
	out := bytes.TrimSpace(stdout)
	if len(out) == 0 {
		return nil, errors.New("codereview produced no output")
	}
	var v struct {
		// "skipped" is true when the whole PR was skipped
		// ({"skipped": true, "skip_reason": ...}); in a review result it is
		// the list of skipped files. Accept both.
		Skipped    json.RawMessage `json:"skipped"`
		SkipReason string          `json:"skip_reason"`
		Posted     int             `json:"posted"`
		Rejected   int             `json:"rejected"`
		Reviewed   []any           `json:"reviewed"`
		Model      string          `json:"model"`
		Errors     []any           `json:"errors"`
		TooLarge   bool            `json:"too_large"`
		Coverage   struct {
			Files     int `json:"files"`
			Reviewed  int `json:"reviewed"`
			OverLimit int `json:"over_limit"`
		} `json:"coverage"`
		FilesIncomplete string  `json:"files_incomplete"`
		Scores          *Scores `json:"scores"`
		Approval        string  `json:"approval"`
		ApprovalR       string  `json:"approval_reason"`
		Stale           bool    `json:"stale"`
		CurHead         string  `json:"current_head_sha"`
		MergedDR        bool    `json:"merged_during_review"`
		ClosedDR        bool    `json:"closed_during_review"`
		Usage           struct {
			InputTokens  int `json:"InputTokens"`
			OutputTokens int `json:"OutputTokens"`
		} `json:"usage"`
		Diagram      json.RawMessage `json:"diagram"`
		DiagramNote  string          `json:"diagram_note"`
		DiagramUsage struct {
			InputTokens  int `json:"InputTokens"`
			OutputTokens int `json:"OutputTokens"`
		} `json:"diagram_usage"`
		Labels *struct {
			Mode      string `json:"mode"`
			Suggested []struct {
				Name string `json:"name"`
			} `json:"suggested"`
			Applied []string `json:"applied"`
			Removed []string `json:"removed"`
		} `json:"labels"`
		LabelsUsage struct {
			InputTokens  int `json:"InputTokens"`
			OutputTokens int `json:"OutputTokens"`
		} `json:"labels_usage"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("parse codereview output: %w", err)
	}
	res.Skipped, res.SkipReason = string(bytes.TrimSpace(v.Skipped)) == "true", v.SkipReason
	if !res.Skipped {
		res.Raw = json.RawMessage(out)
	}
	res.Posted, res.Rejected, res.Files, res.Model = v.Posted, v.Rejected, len(v.Reviewed), v.Model
	res.TokensIn, res.TokensOut = v.Usage.InputTokens, v.Usage.OutputTokens
	res.Partial, res.TooLarge = len(v.Errors) > 0, v.TooLarge
	res.FilesIncomplete = v.FilesIncomplete
	if v.Coverage.OverLimit > 0 {
		res.ChangedFiles, res.CoveredFiles = v.Coverage.Files, v.Coverage.Reviewed
	}
	res.Approval, res.ApprovalReason = v.Approval, v.ApprovalR
	res.Stale, res.CurrentHead = v.Stale, v.CurHead
	switch {
	case v.MergedDR:
		res.Ended = "merged"
	case v.ClosedDR:
		res.Ended = "closed"
	}
	d := bytes.TrimSpace(v.Diagram)
	res.Diagram = len(d) > 0 && string(d) != "null"
	res.DiagramTokens, res.DiagramNote = v.DiagramUsage.InputTokens+v.DiagramUsage.OutputTokens, v.DiagramNote
	if l := v.Labels; l != nil {
		res.LabelsMode, res.LabelsApplied, res.LabelsRemoved = l.Mode, l.Applied, l.Removed
		res.Labels = []string{}
		for _, p := range l.Suggested {
			if p.Name != "" {
				res.Labels = append(res.Labels, p.Name)
			}
		}
	}
	res.LabelsTokens = v.LabelsUsage.InputTokens + v.LabelsUsage.OutputTokens
	if sc := v.Scores; !res.Skipped && sc != nil && in1to100(sc.Quality) && in1to100(sc.Security) && in1to100(sc.Maintainability) {
		res.Scores = sc
	}
	return res, nil
}

// parseIssueLabels reads the output of "codereview labels". Unlike a
// review's, its "posted" is a boolean.
func parseIssueLabels(stdout []byte) (*Result, error) {
	out := bytes.TrimSpace(stdout)
	if len(out) == 0 {
		return nil, errors.New("codereview produced no output")
	}
	var v struct {
		Skipped    bool   `json:"skipped"`
		SkipReason string `json:"skip_reason"`
		Covered    bool   `json:"covered"`
		Model      string `json:"model"`
		Labels     *struct {
			Mode      string `json:"mode"`
			Suggested []struct {
				Name string `json:"name"`
			} `json:"suggested"`
			Applied []string `json:"applied"`
			Removed []string `json:"removed"`
		} `json:"labels"`
		Usage struct {
			InputTokens  int `json:"InputTokens"`
			OutputTokens int `json:"OutputTokens"`
		} `json:"usage"`
		Errors []string `json:"errors"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("parse codereview output: %w", err)
	}
	res := &Result{Raw: json.RawMessage(out), Skipped: v.Skipped, SkipReason: v.SkipReason, LabelsCovered: v.Covered, Model: v.Model,
		TokensIn: v.Usage.InputTokens, TokensOut: v.Usage.OutputTokens, Warnings: v.Errors}
	res.LabelsTokens = res.TokensIn + res.TokensOut
	if l := v.Labels; l != nil {
		res.LabelsMode, res.LabelsApplied, res.LabelsRemoved, res.Labels = l.Mode, l.Applied, l.Removed, []string{}
		for _, p := range l.Suggested {
			if p.Name != "" {
				res.Labels = append(res.Labels, p.Name)
			}
		}
	}
	return res, nil
}

func in1to100(v int) bool { return v >= 1 && v <= 100 }

// tailBuffer keeps the last n bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	n   int
	buf []byte
}

func newTail(n int) *tailBuffer { return &tailBuffer{n: n} }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.n {
		t.buf = t.buf[len(t.buf)-t.n:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// lastErrorLine extracts the CLI's "error: ..." line from stderr.
func lastErrorLine(logs string) string {
	lines := strings.Split(strings.TrimSpace(logs), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "error: ") {
			return strings.TrimPrefix(lines[i], "error: ")
		}
	}
	if len(lines) > 0 && lines[len(lines)-1] != "" {
		return lines[len(lines)-1]
	}
	return ""
}

// RunError is a failed CLI run.
type RunError struct {
	ExitCode int
	Message  string
	Logs     string
}

func (e *RunError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("codereview exited with code %d", e.ExitCode)
}

// LostResultError is a job whose CLI exited 0 but whose result could not be
// read: its pod's log is out of reach. The review may well be posted, so the
// caller looks at the pull request before calling it a failure (issue #261).
type LostResultError struct{ Err error }

func (e *LostResultError) Error() string {
	return "the job succeeded, but its result could not be read: " + e.Err.Error()
}
func (e *LostResultError) Unwrap() error { return e.Err }

// passthrough are environment variables forwarded from the console's own
// environment to every job when set: provider keys and cloud credentials.
var passthrough = []string{
	"OPENAI_API_KEY", "OPENAI_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL",
	"GEMINI_API_KEY", "GOOGLE_API_KEY", "AZURE_OPENAI_API_KEY", "AZURE_OPENAI_BASE_URL",
	"OPENROUTER_API_KEY", "GROQ_API_KEY", "DEEPSEEK_API_KEY", "MISTRAL_API_KEY", "XAI_API_KEY", "TOGETHER_API_KEY",
	"LITELLM_API_KEY", "LITELLM_BASE_URL", "OLLAMA_BASE_URL", "OPENAI_COMPATIBLE_API_KEY", "OPENAI_COMPATIBLE_BASE_URL",
	"AWS_REGION", "AWS_DEFAULT_REGION", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
	"AWS_PROFILE", "AWS_ROLE_ARN", "AWS_WEB_IDENTITY_TOKEN_FILE",
	"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "SSL_CERT_FILE",
}

// PassthroughNames returns the default names plus extra.
func PassthroughNames(extra ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range append(append([]string{}, passthrough...), extra...) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// reviewPolicy is the job config, with the approval rule and the command
// footer added under review: for a review run by CLI 0.9.0 or later, which
// takes them from the config instead of flags. Every field of the rule is
// written, so the CLI's own defaults never decide.
func reviewPolicy(t Task) ([]byte, error) {
	if t.Kind != "review" || (t.Approval == nil && !t.Commands) || !policyInConfig(t) {
		return t.ConfigYAML, nil
	}
	doc := map[string]any{}
	if err := yaml.Unmarshal(t.ConfigYAML, &doc); err != nil {
		return nil, fmt.Errorf("job config: %w", err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	review, _ := doc["review"].(map[string]any)
	if review == nil {
		review = map[string]any{}
	}
	if a := t.Approval; a != nil {
		approve := map[string]any{
			"enabled":   true,
			"block":     firstNonEmpty(a.Block, "none"),
			"min_score": a.MinScore,
			"withdraw":  a.Withdraw,
		}
		// 0.10.0 added the security score check (default 50); older
		// releases ignore it in reviews but reject it in config validate.
		if ok, _ := config.CLIAtLeast(t.CLIVersion, config.SecurityScoreCLIVersion); ok {
			approve["min_security_score"] = a.MinSecurityScore
		}
		if ok, _ := config.CLIAtLeast(t.CLIVersion, config.DeletionsCLIVersion); ok {
			approve["unused_deletions"] = a.UnusedDeletions
		}
		review["approve"] = approve
	}
	if t.Commands {
		review["commands"] = true
	}
	doc["review"] = review
	return yaml.Marshal(doc)
}
