package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license/licensetest"
	"github.com/divmora/code-review-console/internal/executor"
)

// endedServer is a console whose GitLab answers every merge request with
// state.
func endedServer(t *testing.T, exec executor.Executor, state string) (*Server, string) {
	t.Helper()
	gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/merge_requests/") {
			_, _ = io.WriteString(w, `{"title":"x","state":"`+state+`","sha":"aaaa","diff_refs":{"base_sha":"b","head_sha":"aaaa","start_sha":"b"}}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(gl.Close)
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, _ := config.Load("")
	cfg.GitLab = []config.GitLab{{BaseURL: gl.URL, Token: "t", WebhookSecret: "s"}}
	cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
	cfg.Model = "m"
	s, err := newHooked(t, cfg, exec, quiet, Deps{License: licensetest.Full(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(s) })
	u, _ := url.Parse(gl.URL)
	return s, u.Host
}

// TestMergedDuringReview: code-review-bot reports a merge request merged
// while it was reviewed (issue #218): the review is done, its approval
// not_needed, and it is marked merged, not counted as a failure.
func TestMergedDuringReview(t *testing.T) {
	exec := &blockingExec{release: make(chan struct{}), res: &executor.Result{Raw: []byte(`{"posted":1,"approval":"not_needed","merged_during_review":true}`),
		Posted: 1, Approval: "not_needed", ApprovalReason: "merged before the review finished", Ended: "merged"}}
	close(exec.release)
	s, host := endedServer(t, exec, "merged")
	tgt := s.gitlabTarget(mustHost(t, s, host), "")
	ref := vcs.Ref{Platform: "gitlab", Host: host, Repo: "g/app", Number: 1}
	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 1 })
	if r := lastRecent(s); r.State != Done || r.Approval != "not_needed" || r.Ended != "merged" || r.Note != "merged before the review finished" {
		t.Errorf("merged during the review: %+v", r)
	}

	// Approvals off: still marked.
	exec.res = &executor.Result{Posted: 1, Ended: "closed"}
	ref.Number = 2
	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 2 })
	if r := lastRecent(s); r.Approval != "" || r.Ended != "closed" || r.Note != "closed before the review finished" {
		t.Errorf("closed during the review, approvals off: %+v", r)
	}
}

// TestFilesIncompleteNote: the code host didn't list every changed file
// (code-review-bot 0.27.2). The note says so, also when files were left out
// over the limit: that alone would promise that the next review gets to them.
func TestFilesIncompleteNote(t *testing.T) {
	exec := &blockingExec{release: make(chan struct{}), res: &executor.Result{Posted: 1, Approval: "not_approved",
		FilesIncomplete: "GitHub lists at most 3000 changed files", ChangedFiles: 3000, CoveredFiles: 150}}
	close(exec.release)
	s, host := endedServer(t, exec, "opened")
	ref := vcs.Ref{Platform: "gitlab", Host: host, Repo: "g/app", Number: 1}
	if err := s.enqueueReview(s.gitlabTarget(mustHost(t, s, host), ""), ref, reviewOpts{Auto: true}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 1 })
	if r := lastRecent(s); r.State != Done || r.Note != "not all changed files reviewed: GitHub lists at most 3000 changed files" {
		t.Errorf("incomplete list of files: %+v", r)
	}
}

// TestOldCLIApproveOnMergedMR: an older CLI tries to approve a merge request
// merged during the review and GitLab answers 401. The console looks at the
// merge request before calling it a failure (issue #218).
func TestOldCLIApproveOnMergedMR(t *testing.T) {
	reason := `approve: gitlab POST /projects/g%2Fapp/merge_requests/1/approve: HTTP 401: {"message":"401 Unauthorized"}`
	for _, c := range []struct{ state, want, ended string }{
		{"merged", "not_needed", "merged"},
		{"closed", "not_needed", "closed"},
		{"opened", "failed", ""}, // a real 401 stays a failure
	} {
		t.Run(c.state, func(t *testing.T) {
			exec := &blockingExec{release: make(chan struct{}), res: &executor.Result{Posted: 1, Approval: "failed", ApprovalReason: reason}}
			close(exec.release)
			s, host := endedServer(t, exec, c.state)
			tgt := s.gitlabTarget(mustHost(t, s, host), "")
			ref := vcs.Ref{Platform: "gitlab", Host: host, Repo: "g/app", Number: 1}
			if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true}, false); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 1 })
			r := lastRecent(s)
			if r.State != Done || r.Approval != c.want || r.Ended != c.ended {
				t.Errorf("%+v", r)
			}
			if c.ended == "" && !strings.HasPrefix(r.Note, "could not approve") {
				t.Errorf("note: %q", r.Note)
			}
		})
	}
}
