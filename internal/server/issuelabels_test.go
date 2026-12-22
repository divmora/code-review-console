package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license/licensetest"
	"github.com/divmora/code-review-console/internal/executor"
	"github.com/divmora/code-review-console/internal/settings"
	"github.com/divmora/code-review-console/internal/store"
	"github.com/divmora/code-review-console/internal/store/storetest"
	"github.com/divmora/code-review-console/internal/tuning"
)

// issueEnv is a server with a GitLab and a GitHub host whose repositories
// are labelled with defaults, and the comments posted to the hosts.
type issueEnv struct {
	s  *Server
	fx *fakeExec
	st *storetest.Memory
	gl string // the GitLab host
	n  int

	mu    sync.Mutex
	posts []string // "path body"
}

func newIssueEnv(t *testing.T, defaults config.Overrides, res *executor.Result) *issueEnv {
	t.Helper()
	e := &issueEnv{fx: &fakeExec{res: res}, st: storetest.New()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			e.mu.Lock()
			e.posts = append(e.posts, r.URL.EscapedPath()+" "+string(b))
			e.mu.Unlock()
			_, _ = io.WriteString(w, `{"id":1}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, _ := config.Load("")
	cfg.GitLab = []config.GitLab{{BaseURL: srv.URL, Token: "t", WebhookSecret: "gls"}}
	cfg.GitHub = config.GitHub{APIURL: srv.URL, Token: "t", WebhookSecret: "ghs"}
	cfg.BotName = "codereview"
	cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
	cfg.Model = "m"
	if err := e.st.PutSetting(context.Background(), tuning.Key, tuning.Settings{BotName: "codereview", Debounce: "0s"}, "test"); err != nil {
		t.Fatal(err)
	}
	set := settings.New(cfg, e.st)
	set.Lic = licensetest.Full(t)
	if _, err := set.Put(context.Background(), settings.Stored{ReviewDefaults: defaults}, "test"); err != nil {
		t.Fatal(err)
	}
	s, err := newHooked(t, cfg, e.fx, quiet, Deps{Store: e.st, Settings: set, License: set.Lic})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.queue.Shutdown(context.Background()); s.Close() })
	s.cmdGate.lookup = func(author string) (string, bool) { return "role", author != "guest" }
	e.s, e.gl = s, s.hosts.Enabled("gitlab")[0].Host
	return e
}

// send delivers a webhook; every body is made unique (replays are dropped).
func (e *issueEnv) send(t *testing.T, platform, event string, payload map[string]any) string {
	t.Helper()
	e.n++
	payload["nonce"] = e.n
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest("POST", hookPath(platform, 1), bytes.NewReader(body))
	if platform == "github" {
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", sign("ghs", body))
	} else {
		req.Header.Set("X-Gitlab-Event", event)
		req.Header.Set("X-Gitlab-Token", "gls")
	}
	w := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(w, req)
	return fmt.Sprint(w.Code, " ", w.Body.String())
}

func (e *issueEnv) gitlabIssue(t *testing.T, action string, iid int, labels ...string) string {
	ls := []map[string]string{}
	for _, l := range labels {
		ls = append(ls, map[string]string{"title": l})
	}
	return e.send(t, "gitlab", "Issue Hook", map[string]any{"object_kind": "issue", "project": map[string]any{"path_with_namespace": "g/app"},
		"object_attributes": map[string]any{"iid": iid, "action": action}, "labels": ls})
}

func (e *issueEnv) gitlabNote(t *testing.T, iid int, user, note string) string {
	return e.send(t, "gitlab", "Note Hook", map[string]any{"object_kind": "note", "project": map[string]any{"path_with_namespace": "g/app"},
		"user": map[string]any{"username": user}, "issue": map[string]any{"iid": iid},
		"object_attributes": map[string]any{"id": 9, "note": note, "noteable_type": "Issue"}})
}

func (e *issueEnv) tasks() []executor.Task {
	e.fx.mu.Lock()
	defer e.fx.mu.Unlock()
	return append([]executor.Task{}, e.fx.tasks...)
}

func (e *issueEnv) posted() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.posts, "\n")
}

func (e *issueEnv) recent() []Record { return e.s.queue.Snapshot().Recent }

func want(t *testing.T, what, got string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(got, p) {
			t.Errorf("%s: got %s, want %q", what, got, p)
		}
	}
}

func labelling(mode string, allow ...string) config.Overrides {
	on := true
	return config.Overrides{LabelIssues: &on, Labels: &config.Labels{Mode: mode, Allow: allow}}
}

func TestIssueLabelsFromWebhook(t *testing.T) {
	e := newIssueEnv(t, labelling("apply", "type::*", "area::*"), &executor.Result{Model: "fake:model", Labels: []string{"type::bug", "area::ui"},
		LabelsApplied: []string{"type::bug"}, LabelsTokens: 420, TokensIn: 400, TokensOut: 20, Raw: json.RawMessage(`{"labels":{}}`)})
	want(t, "open", e.gitlabIssue(t, "open", 4, "type::bug"), "202", `"job":"labels"`)
	waitFor(t, func() bool { return len(e.recent()) == 1 })
	r := e.recent()[0]
	issue := "https://" + e.gl + "/g/app/-/issues/4"
	if r.Kind != "labels" || r.State != Done || r.Trigger != "issue" || r.URL != issue || r.Number != 4 || r.TokensIn != 400 || r.LabelsTokens != 420 ||
		strings.Join(r.Labels, ",") != "type::bug,area::ui" || strings.Join(r.LabelsApplied, ",") != "type::bug" {
		t.Errorf("record: %+v", r)
	}
	task := e.tasks()[0]
	if task.Kind != "labels" || task.URL != issue || !task.Post || task.Checkout != nil {
		t.Errorf("task: %+v", task)
	}
	env, err := executor.Env(task)
	if err != nil || strings.Contains(env["CODEREVIEW_OVERRIDES"], "label_issues") || !strings.Contains(env["CODEREVIEW_OVERRIDES"], `"mode":"apply"`) {
		t.Errorf("overrides: %s %v", env["CODEREVIEW_OVERRIDES"], err)
	}
	if e.posted() != "" {
		t.Errorf("the console itself stays quiet: %s", e.posted())
	}

	want(t, "GitHub", e.send(t, "github", "issues", map[string]any{"action": "reopened", "issue": map[string]any{"number": 8, "labels": []any{map[string]string{"name": "area::ui"}}},
		"repository": map[string]any{"full_name": "o/r"}}), "202")
	waitFor(t, func() bool { return len(e.recent()) == 2 })
	if u := e.tasks()[1].URL; !strings.HasSuffix(u, "/o/r/issues/8") {
		t.Errorf("GitHub issue URL: %s", u)
	}

	// No job: an edit, a covered issue, a repository that isn't reviewed.
	want(t, "edit", e.gitlabIssue(t, "update", 4), "ignored", "issue action update")
	want(t, "covered", e.gitlabIssue(t, "open", 5, "Type::Feature", "area::api"), "ignored", "already has a label in every scope")
	if _, err := e.st.CreateRepo(context.Background(), "gitlab", e.gl, "g/off", store.ModeDisabled, "a"); err != nil {
		t.Fatal(err)
	}
	want(t, "disabled", e.send(t, "gitlab", "Issue Hook", map[string]any{"object_kind": "issue", "project": map[string]any{"path_with_namespace": "g/off"},
		"object_attributes": map[string]any{"iid": 1, "action": "open"}}), "ignored", "not enabled")
	if n := len(e.tasks()); n != 2 {
		t.Errorf("%d tasks, want 2", n)
	}
}

func TestIssueLabelsOff(t *testing.T) {
	e := newIssueEnv(t, config.Overrides{Labels: &config.Labels{Mode: "apply", Allow: []string{"type::*"}}}, nil)
	want(t, "off by default", e.gitlabIssue(t, "open", 4), "ignored", "issue labels are off")
	want(t, "command", e.gitlabNote(t, 4, "dev", "@codereview labels"), "ignored", "issue labels are off")
	e = newIssueEnv(t, labelling("off"), nil)
	want(t, "labels off", e.gitlabIssue(t, "open", 4), "ignored", "labels are off for this repository")
}

func TestIssueLabelsClosedWhileWaiting(t *testing.T) {
	e := newIssueEnv(t, labelling("suggest", "type::*"), nil)
	ref := vcs.Ref{Platform: "gitlab", Host: e.gl, Repo: "g/app", Number: 4}
	tgt := e.s.gitlabTarget(e.s.hosts.Enabled("gitlab")[0], ref.Repo)
	if err := e.s.enqueueIssueLabels(tgt, ref, issueLabelOpts{Auto: true}, time.Hour, ""); err != nil {
		t.Fatal(err)
	}
	want(t, "close", e.gitlabIssue(t, "close", 4), "cancelled its waiting label job")
	if p, _ := e.s.queue.Stats(); p != 0 || len(e.tasks()) != 0 {
		t.Errorf("%d pending, %d tasks", p, len(e.tasks()))
	}
}

func TestIssueLabelsCommand(t *testing.T) {
	e := newIssueEnv(t, labelling("suggest", "type::*"), &executor.Result{LabelsCovered: true, Labels: []string{}})
	want(t, "command", e.gitlabNote(t, 4, "dev", "@codereview labels"), "202", `"job":"labels"`)
	waitFor(t, func() bool { return len(e.recent()) == 1 })
	if r := e.recent()[0]; r.Trigger != "command" || r.State != Skipped || !strings.Contains(r.Note, "every scope") {
		t.Errorf("record: %+v", r)
	}
	// The answer goes to the issue, never to the merge request !4.
	want(t, "answer", e.posted(), "/projects/g%2Fapp/issues/4/notes", "already has a label")
	want(t, "question", e.gitlabNote(t, 4, "dev", "@codereview what is this about?"), "ignored", "only knows the labels command")
	want(t, "chatter", e.gitlabNote(t, 4, "dev", "same here"), "ignored", "not a comment on a merge request")
	want(t, "guest", e.gitlabNote(t, 4, "guest", "@codereview labels"), "ignored", "can't run commands here")
	waitFor(t, func() bool { return strings.Contains(e.posted(), "Only people who can push") })
	if strings.Contains(e.posted(), "merge_requests") {
		t.Errorf("posted on a merge request: %s", e.posted())
	}
	// Five an hour per person on one issue; one is used.
	for range perPRPerHour - 1 {
		want(t, "again", e.gitlabNote(t, 4, "dev", "@codereview labels"), "202")
	}
	want(t, "limit", e.gitlabNote(t, 4, "dev", "@codereview labels"), "ignored", "on this issue")

	want(t, "GitHub", e.send(t, "github", "issue_comment", map[string]any{"action": "created", "issue": map[string]any{"number": 8},
		"comment": map[string]any{"id": 3, "body": "@codereview labels", "user": map[string]any{"login": "dev", "type": "User"}}, "repository": map[string]any{"full_name": "o/r"}}), "202", `"job":"labels"`)
}

func TestIssueLabelsBudget(t *testing.T) {
	e := newIssueEnv(t, labelling("suggest", "type::*"), nil)
	ctx := context.Background()
	st, _ := e.s.settings.Stored(ctx)
	budget := int64(100)
	st.RepoDailyTokenBudget = &budget
	if _, err := e.s.settings.Put(ctx, st, "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := e.st.InsertJob(ctx, store.Job{Kind: "labels", Platform: "gitlab", Host: e.gl, Repo: "g/app", Number: 1, State: "done", Enqueued: now, Started: now, Finished: now, TokensIn: 150}); err != nil {
		t.Fatal(err)
	}
	want(t, "open", e.gitlabIssue(t, "open", 4), "202")
	waitFor(t, func() bool { return len(e.recent()) == 1 })
	if r := e.recent()[0]; r.State != Skipped || !strings.Contains(r.Note, "token budget") || len(e.tasks()) != 0 {
		t.Errorf("over budget: %+v, %d tasks", r, len(e.tasks()))
	}
	// An admin's request isn't budgeted.
	if err := e.s.LabelIssueNow(ctx, vcs.Ref{Platform: "gitlab", Host: e.gl, Repo: "g/app", Number: 4}, "admin@x"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(e.tasks()) == 1 && len(e.recent()) == 2 })
	if r := e.recent()[0]; r.Trigger != "ui" || r.RequestedBy != "admin@x" {
		t.Errorf("admin: %+v", r)
	}
	if err := e.s.LabelIssueNow(ctx, vcs.Ref{Platform: "bitbucket", Host: "bitbucket.org", Repo: "w/r", Number: 4}, "a"); err == nil {
		t.Error("Bitbucket issues have no labels")
	}
}

// A waiting label job survives a restart as one about an issue.
func TestIssueLabelsRequeue(t *testing.T) {
	e := newIssueEnv(t, labelling("suggest", "type::*"), nil)
	p := queuedPayload{Kind: "labels", Platform: "gitlab", Host: e.gl, Repo: "g/app", Number: 4, Auto: true, Trigger: "issue"}
	if err := e.s.requeue(store.QueuedJob{ID: "x"}, p); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(e.tasks()) == 1 })
	if got := e.tasks()[0]; got.Kind != "labels" || !strings.HasSuffix(got.URL, "/-/issues/4") {
		t.Errorf("task: %+v", got)
	}
}

// TestLabelTestJob: a label test runs the CLI on the merge request without
// posting, keeps its picks in the result only, and survives a restart.
func TestLabelTestJob(t *testing.T) {
	raw := json.RawMessage(`{"labels":{"suggested":[{"name":"type::bug"}]},"preview":true}`)
	e := newIssueEnv(t, config.Overrides{}, &executor.Result{Raw: raw, Labels: []string{"type::bug"}, TokensIn: 10, TokensOut: 2, LabelsTokens: 12, Model: "m"})
	ref := vcs.Ref{Platform: vcs.GitLab, Host: e.gl, Repo: "team/app", Number: 4}
	ov := &config.Overrides{Labels: &config.Labels{Mode: config.LabelsSuggest, Allow: []string{"type::*"}}}
	if err := e.s.TestLabels(context.Background(), ref, ov, "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(e.s.queue.Snapshot().Recent) == 1 })
	rec := e.s.queue.Snapshot().Recent[0]
	if rec.Kind != store.KindLabelTest || rec.State != Done || rec.RequestedBy != "alice@example.com" || rec.Labels != nil || rec.TokensIn != 10 || string(rec.Result) != string(raw) {
		t.Errorf("record: %+v", rec)
	}
	e.fx.mu.Lock()
	task := e.fx.tasks[len(e.fx.tasks)-1]
	e.fx.mu.Unlock()
	if task.Kind != "labels" || task.Post || !strings.HasSuffix(task.URL, "/team/app/-/merge_requests/4") {
		t.Errorf("task: %+v", task)
	}
	p := payloadFor(store.KindLabelTest, target{}, ref)
	p.By, p.Overrides = "alice@example.com", ov
	if err := e.s.requeue(store.QueuedJob{ID: "x"}, p); err != nil {
		t.Errorf("requeue: %v", err)
	}
	waitFor(t, func() bool { return len(e.s.queue.Snapshot().Recent) == 2 })
	if len(e.posts) != 0 {
		t.Errorf("posted %v", e.posts)
	}
	if err := e.s.TestLabels(context.Background(), vcs.Ref{Platform: vcs.GitLab, Host: "unknown.example", Repo: "a/b", Number: 1}, ov, "x"); err == nil {
		t.Error("a host the console doesn't know")
	}
}
