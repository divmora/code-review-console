package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license/licensetest"
	"github.com/divmora/code-review-console/internal/executor"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/learnings"
	"github.com/divmora/code-review-console/internal/settings"
	"github.com/divmora/code-review-console/internal/store"
	"github.com/divmora/code-review-console/internal/store/storetest"
)

// learnServer is a console with one GitLab host served by api.
func learnServer(t *testing.T, api http.Handler, exec executor.Executor) (*Server, *storetest.Memory, string) {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, _ := config.Load("")
	cfg.GitLab = []config.GitLab{{BaseURL: srv.URL, Token: "t", WebhookSecret: "glsecret"}}
	cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
	cfg.Model = "m"
	st := storetest.New()
	yes := true
	_ = st.PutSetting(context.Background(), settings.Key, settingsWith(func(x *settingsStored) { x.LearningsAutoActivate = &yes }), "a@x")
	s, err := newHooked(t, cfg, exec, quiet, Deps{Store: st, License: licensetest.Full(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.queue.Shutdown(context.Background()) })
	return s, st, strings.TrimPrefix(srv.URL, "http://")
}

func learningByText(t *testing.T, st *storetest.Memory, text string) store.Learning {
	t.Helper()
	ls, _ := st.ListLearnings(context.Background())
	for _, l := range ls {
		if l.Text == text {
			return l
		}
	}
	t.Fatalf("no learning %q in %+v", text, ls)
	return store.Learning{}
}

// TestLearningForOneChange: a rule the CLI says is about this change only
// reaches that merge request's reviews, and goes when it is merged.
func TestLearningForOneChange(t *testing.T) {
	exec := &fakeExec{res: &executor.Result{Raw: json.RawMessage(`{"learning":true,"text":"The retry helper belongs elsewhere.","this_change":true,"reason":"other ticket"}`)}}
	s, st, host := learnServer(t, (&fakeGitLabAPI{starter: "gitlab-bot"}).handler(), exec)
	ctx := context.Background()
	send := func(body string) {
		t.Helper()
		req := httptest.NewRequest("POST", hookPath("gitlab", 1), bytes.NewReader([]byte(body)))
		req.Header.Set("X-Gitlab-Token", "glsecret")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code >= 300 {
			t.Fatalf("webhook: %d %s", w.Code, w.Body)
		}
	}
	send(`{"object_kind":"note","user":{"username":"dev"},"project":{"path_with_namespace":"Acme/Pay"},"merge_request":{"iid":7},` +
		`"object_attributes":{"id":55,"note":"That comes from another ticket.","noteable_type":"MergeRequest","discussion_id":"d1"}}`)
	waitFor(t, func() bool { ls, _ := st.ListLearnings(ctx); return len(ls) == 1 })
	const text = "The retry helper belongs elsewhere."
	if l := learningByText(t, st, text); !l.PROnly || l.SourceNumber != 7 || l.SourceRepo != "acme/pay" || l.Status != store.LearningActive {
		t.Fatalf("learning = %+v", l)
	}
	ref := vcs.Ref{Platform: vcs.GitLab, Host: host, Repo: "Acme/Pay", Number: 7}
	other := ref
	other.Number = 8
	if a, b := len(s.learningsFor(ctx, ref)), len(s.learningsFor(ctx, other)); a != 1 || b != 0 {
		t.Errorf("its merge request gets %d, another %d", a, b)
	}

	hook := func(action, state string) string {
		return `{"object_kind":"merge_request","user":{"username":"dev"},"project":{"path_with_namespace":"Acme/Pay"},` +
			`"object_attributes":{"iid":7,"action":"` + action + `","state":"` + state + `"}}`
	}
	send(hook("close", "closed"))
	if l := learningByText(t, st, text); l.Status != store.LearningActive || l.SourceState != store.SourceClosed {
		t.Errorf("closed, may be reopened: %+v", l)
	}
	send(hook("merge", "merged"))
	if l := learningByText(t, st, text); l.Status != store.LearningDisabled || l.Reason != store.ReasonOutdated || l.SourceState != store.SourceMerged {
		t.Errorf("merged: %+v", l)
	}
}

// TestLearningLikeARejectedOne: a rule close to one an admin rejected waits,
// and "codereview learn" is told about both the rejected and waiting ones.
func TestLearningLikeARejectedOne(t *testing.T) {
	s, st, host := learnServer(t, (&fakeGitLabAPI{starter: "gitlab-bot"}).handler(), &fakeExec{})
	ctx := context.Background()
	ref := vcs.Ref{Platform: vcs.GitLab, Host: host, Repo: "acme/pay", Number: 7}
	add := func(status, reason, text string) {
		l, err := st.CreateLearning(ctx, store.Learning{Platform: "gitlab", Host: host, Scope: "acme/pay", Text: text, Status: status}, "bot")
		if err != nil {
			t.Fatal(err)
		}
		if reason != "" {
			l.Status, l.Reason = store.LearningDisabled, reason
			if _, err := st.UpdateLearning(ctx, *l, "a@x"); err != nil {
				t.Fatal(err)
			}
		}
	}
	add(store.LearningActive, store.ReasonWrong, "Account numbers are compared without leading zeros.")
	add(store.LearningActive, store.ReasonOutdated, "Legacy controllers are frozen until spring.")
	add(store.LearningPending, "", "Tests use a fixed clock.")
	add(store.LearningActive, "", "Money is stored in cents.")
	var known []string
	for _, l := range s.knownLearnings(ctx, ref) {
		known = append(known, l.Text)
	}
	if got := strings.Join(known, "|"); got != "Money is stored in cents.|Account numbers are compared without leading zeros.|Tests use a fixed clock." {
		t.Errorf("known: %s", got)
	}
	tgt, err := s.targetFor(vcs.GitLab, host, 0, ref.Repo)
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		"Compare account numbers without the leading zeros.": store.LearningPending,
		"Legacy controllers are frozen until summer.":        store.LearningActive,
	} {
		l, err := s.saveLearning(ctx, tgt, ref, text, "", "command", webURL(ref), "dev", "ref:"+text, false)
		if err != nil || l.Status != want {
			t.Errorf("%q: %+v %v, want %s", text, l, err, want)
		}
	}
}

func TestCheckLearnings(t *testing.T) {
	merged := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	mux := http.NewServeMux()
	reply := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
	}
	mux.HandleFunc("GET /api/v4/projects/{id}/merge_requests/7", reply(`{"state":"merged","merged_at":"`+merged.Format(time.RFC3339)+`"}`))
	mux.HandleFunc("GET /api/v4/projects/{id}/merge_requests/8", reply(`{"state":"opened"}`))
	mux.HandleFunc("GET /api/v4/projects/{id}/repository/tree", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("path") {
		case "", "app":
			_, _ = io.WriteString(w, `[{"path":"app"},{"path":"app/Pay.php"}]`)
		default:
			w.WriteHeader(404)
		}
	})
	s, st, host := learnServer(t, mux, &fakeExec{})
	ctx := context.Background()
	_, _ = st.TouchRepo(ctx, "gitlab", host, "acme/pay")
	add := func(text, scope, path string, number int, prOnly bool) {
		t.Helper()
		if _, err := st.CreateLearning(ctx, store.Learning{Platform: "gitlab", Host: host, Scope: scope, Path: path, Text: text, Status: store.LearningActive,
			LearningFacts: store.LearningFacts{SourceRepo: "acme/pay", SourceNumber: number, PROnly: prOnly}}, "bot"); err != nil {
			t.Fatal(err)
		}
	}
	add("merged", "acme/pay", "app/*.php", 7, false)
	add("open", "acme/pay", "new/**", 8, false)
	add("only its own", "acme/pay", "", 7, true)
	add("folder gone", "acme/pay", "old/**", 0, false)
	add("file gone", "acme/pay", "app/Old.php", 0, false)
	add("whole group", "acme", "old/**", 0, false)
	add("unreadable", "acme/pay", "", 9, false)
	s.checkLearnings(ctx)
	for text, want := range map[string]string{"merged": learnings.FlagMerged, "open": "", "folder gone": learnings.FlagNoFiles,
		"file gone": learnings.FlagNoFiles, "whole group": "", "unreadable": ""} {
		if got := strings.Join(learnings.Flags(learningByText(t, st, text)), ","); got != want {
			t.Errorf("%s: flags %q, want %q", text, got, want)
		}
	}
	if l := learningByText(t, st, "merged"); l.SourceClosedAt == nil || !l.SourceClosedAt.Equal(merged) {
		t.Errorf("the time of the merge, not of the check: %v", l.SourceClosedAt)
	}
	if l := learningByText(t, st, "only its own"); l.Status != store.LearningDisabled {
		t.Errorf("limited to a merged merge request: %+v", l)
	}
	if ls, _ := st.ClaimLearningChecks(ctx, time.Now().Add(-learningCheckEvery), 50); len(ls) != 0 {
		t.Errorf("checked again within the day: %d", len(ls))
	}
}

func TestPathMatchesGitHub(t *testing.T) {
	gone := false
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case gone:
			w.WriteHeader(404)
		case strings.HasSuffix(r.URL.Path, "/git/trees/HEAD:api"):
			_, _ = io.WriteString(w, `{"tree":[{"path":"v1/a.go"}]}`)
		case strings.HasSuffix(r.URL.Path, "/git/trees/HEAD:big"):
			_, _ = io.WriteString(w, `{"tree":[{"path":"a.go"}],"truncated":true}`)
		case strings.HasSuffix(r.URL.Path, "/git/trees/HEAD"):
			_, _ = io.WriteString(w, `{"tree":[{"path":"main.go"}]}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer gh.Close()
	s := testServer(t)
	tgt := target{host: hosts.Host{Platform: hosts.GitHub, BaseURL: gh.URL}, secrets: func(context.Context) (map[string]string, error) { return map[string]string{"GITHUB_TOKEN": "t"}, nil }}
	for p, want := range map[string][2]bool{"api/**/*.go": {true, true}, "api/*.php": {false, true}, "gone/x/**": {false, true}, "*.go": {true, true},
		"big/*.php": {false, false}, "api/[a].go": {false, false}} {
		if found, known, err := s.pathMatches(context.Background(), tgt, "o/r", p); err != nil || found != want[0] || known != want[1] {
			t.Errorf("%s: found %v known %v %v", p, found, known, err)
		}
	}
	// A repository the token can't read answers 404 for everything.
	gone = true
	if _, known, err := s.pathMatches(context.Background(), tgt, "o/r", "gone/**"); known || err == nil {
		t.Errorf("unreadable repository: known %v %v", known, err)
	}
}
