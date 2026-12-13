package server

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license/licensetest"
	"github.com/divmora/code-review-console/internal/executor"
	"github.com/divmora/code-review-console/internal/store/storetest"
	"github.com/divmora/code-review-console/internal/tuning"
)

// blockingExec runs until its context ends or release is closed, like a
// review CLI that is still talking to the model.
type blockingExec struct {
	mu      sync.Mutex
	started int
	release chan struct{}
	res     *executor.Result
}

func (b *blockingExec) Name() string { return "blocking" }
func (b *blockingExec) Run(ctx context.Context, _ executor.Task) (*executor.Result, error) {
	b.mu.Lock()
	b.started++
	b.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, &executor.RunError{Message: "review job stopped: " + ctx.Err().Error()}
	case <-b.release:
	}
	if b.res != nil {
		return b.res, nil
	}
	return &executor.Result{}, nil
}

func (b *blockingExec) runs() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.started
}

func supersedeServer(t *testing.T, exec executor.Executor) *Server {
	t.Helper()
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, _ := config.Load("")
	cfg.GitLab = []config.GitLab{{BaseURL: "http://127.0.0.1:1", Token: "t", WebhookSecret: "s"}}
	cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
	cfg.Model = "m"
	s, err := newHooked(t, cfg, exec, quiet, Deps{License: licensetest.Full(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(s) })
	return s
}

func lastRecent(s *Server) Record {
	r := s.queue.Snapshot().Recent
	if len(r) == 0 {
		return Record{}
	}
	return r[0]
}

// TestNewerPushStopsRunningReview: a push of another commit stops the
// running automatic review of the old one, which is recorded as skipped
// (not failed), and the new commit is reviewed (issue #188).
func TestNewerPushStopsRunningReview(t *testing.T) {
	exec := &blockingExec{release: make(chan struct{})}
	s := supersedeServer(t, exec)
	tgt := s.gitlabTarget(mustHost(t, s, "127.0.0.1:1"), "")
	ref := vcs.Ref{Platform: "gitlab", Host: "127.0.0.1:1", Repo: "g/app", Number: 1}

	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true, Head: "aaaaaaaaaa"}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return exec.runs() == 1 })
	// The same head again (a reviewer added, a title edit): keeps running.
	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true, Head: "aaaaaaaaaa"}, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(s.queue.Snapshot().Recent); n != 0 {
		t.Fatalf("a push of the same head must not stop the review: %+v", s.queue.Snapshot().Recent)
	}
	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true, Head: "bbbbbbbbbb"}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 1 })
	r := lastRecent(s)
	if r.State != Skipped || r.Error != "" || !strings.Contains(r.Note, "superseded by a newer push (bbbbbbb)") || r.Head != "aaaaaaaaaa" {
		t.Errorf("superseded review: %+v", r)
	}
	// The merged pending job (same head, then the newer one) runs next.
	waitFor(t, func() bool { return exec.runs() == 2 })
	close(exec.release)
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 2 })
	if r := lastRecent(s); r.State != Done || r.Head != "bbbbbbbbbb" {
		t.Errorf("review of the new head: %+v", r)
	}
}

// TestRequestedReviewIsNotStopped: a review asked for with a command or
// from the admin panel finishes even when a newer commit is pushed.
func TestRequestedReviewIsNotStopped(t *testing.T) {
	exec := &blockingExec{release: make(chan struct{})}
	s := supersedeServer(t, exec)
	tgt := s.gitlabTarget(mustHost(t, s, "127.0.0.1:1"), "")
	ref := vcs.Ref{Platform: "gitlab", Host: "127.0.0.1:1", Repo: "g/app", Number: 2}
	if err := s.enqueueReview(tgt, ref, reviewOpts{}, false); err != nil { // @bot review
		t.Fatal(err)
	}
	waitFor(t, func() bool { return exec.runs() == 1 })
	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true, Head: "cccccccccc"}, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(s.queue.Snapshot().Recent); n != 0 {
		t.Fatalf("a requested review must finish: %+v", s.queue.Snapshot().Recent)
	}
	close(exec.release)
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 2 })
}

// TestApprovalConflictIsSuperseded: GitLab's 409 on approve means a newer
// commit landed; it is reported as superseded, not as a failed approval.
func TestApprovalConflictIsSuperseded(t *testing.T) {
	exec := &blockingExec{release: make(chan struct{}), res: &executor.Result{Approval: "failed",
		ApprovalReason: `approve: gitlab POST /projects/g%2Fapp/merge_requests/3/approve: HTTP 409: {"message":"SHA does not match HEAD of source branch: abc"}`}}
	close(exec.release)
	s := supersedeServer(t, exec)
	tgt := s.gitlabTarget(mustHost(t, s, "127.0.0.1:1"), "")
	ref := vcs.Ref{Platform: "gitlab", Host: "127.0.0.1:1", Repo: "g/app", Number: 3}
	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true, Head: "dddddddddd"}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 1 })
	r := lastRecent(s)
	if r.State != Done || r.Approval != "superseded" || !strings.HasPrefix(r.Note, "approval superseded by a newer push") {
		t.Errorf("409 on approve: %+v", r)
	}

	// Any other refusal is still a failed approval.
	exec.res = &executor.Result{Approval: "failed", ApprovalReason: "approve: gitlab POST /projects/g%2Fapp/merge_requests/3/approve: HTTP 401: {}"}
	ref.Number = 4
	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 2 })
	if r := lastRecent(s); r.Approval != "failed" || !strings.HasPrefix(r.Note, "could not approve") {
		t.Errorf("401 on approve: %+v", r)
	}
}

// TestMinimumIntervalBetweenReviews: with a minimum interval, a push soon
// after a review waits for it; a command doesn't.
func TestMinimumIntervalBetweenReviews(t *testing.T) {
	exec := &blockingExec{release: make(chan struct{})}
	close(exec.release)
	s := supersedeServer(t, exec)
	s.tuning = tuning.New(s.cfg, storetest.New())
	ctx := context.Background()
	set := s.tuning.Get(ctx)
	set.MinInterval = "10m"
	if _, err := s.tuning.Put(ctx, tuning.Update{Settings: set}, nil, "a@x"); err != nil {
		t.Fatal(err)
	}
	tgt := s.gitlabTarget(mustHost(t, s, "127.0.0.1:1"), "")
	ref := vcs.Ref{Platform: "gitlab", Host: "127.0.0.1:1", Repo: "g/app", Number: 5}
	// The first review has nothing to wait for but the debounce.
	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true, Head: "e1"}, true); err != nil {
		t.Fatal(err)
	}
	p := s.queue.Snapshot().Pending
	if len(p) != 1 || time.Until(p[0].ReadyAt) > time.Minute {
		t.Fatalf("first push waits only the debounce: %+v", p)
	}
	s.queue.Cancel(reviewKey(ref), "test")
	// Pretend a review of this MR completed just now.
	s.queue.mu.Lock()
	s.queue.lastDone[reviewKey(ref)] = time.Now()
	s.queue.mu.Unlock()
	if err := s.enqueueReview(tgt, ref, reviewOpts{Auto: true, Head: "e2"}, true); err != nil {
		t.Fatal(err)
	}
	p = s.queue.Snapshot().Pending
	if len(p) != 1 || time.Until(p[0].ReadyAt) < 9*time.Minute {
		t.Fatalf("a push right after a review waits for the interval: %+v", p)
	}
	// "@bot review" merges in and runs at once.
	if err := s.enqueueReview(tgt, ref, reviewOpts{}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return exec.runs() == 1 })

}

func TestTuningMinIntervalValidation(t *testing.T) {
	s := tuning.Settings{}.Effective()
	for _, v := range []string{"", "0s", "10m", "24h"} {
		s.MinInterval = v
		if err := s.Validate(nil); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	for _, v := range []string{"-1m", "25h", "soon"} {
		s.MinInterval = v
		if err := s.Validate(nil); err == nil {
			t.Errorf("%q should be refused", v)
		}
	}
	s.MinInterval = "15m"
	if s.MinIntervalDuration() != 15*time.Minute {
		t.Error(s.MinIntervalDuration())
	}
	s.MinInterval = ""
	if s.MinIntervalDuration() != 0 {
		t.Error("empty is off")
	}
}

// TestStaleReviewIsSuperseded: code-review-bot 0.13.0 posts nothing when a
// newer commit landed during the review. The run is kept, with its result
// and tokens, as skipped (so Impact leaves its findings out); a run whose
// comments went out before the push stays done, its approval superseded.
func TestStaleReviewIsSuperseded(t *testing.T) {
	raw := []byte(`{"posted":0,"findings":[{"path":"a.go","severity":"major","title":"x"}],"approval":"stale","stale":true,"current_head_sha":"eeeeeeeeee"}`)
	exec := &blockingExec{release: make(chan struct{}), res: &executor.Result{Raw: raw, Stale: true, CurrentHead: "eeeeeeeeee",
		Approval: "stale", TokensIn: 100, TokensOut: 10, Files: 1, Model: "m", Scores: &executor.Scores{Quality: 50, Security: 50, Maintainability: 50}}}
	close(exec.release)
	s := supersedeServer(t, exec)
	tgt := s.gitlabTarget(mustHost(t, s, "127.0.0.1:1"), "")
	ref := vcs.Ref{Platform: "gitlab", Host: "127.0.0.1:1", Repo: "g/app", Number: 5}
	if err := s.enqueueReview(tgt, ref, reviewOpts{}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 1 })
	r := lastRecent(s)
	if r.State != Skipped || r.Note != "superseded by a newer push (eeeeeee): not posted" || r.Approval != "" || r.Scores != nil ||
		r.TokensIn != 100 || string(r.Result) != string(raw) {
		t.Errorf("stale review: %+v", r)
	}

	exec.res = &executor.Result{Raw: []byte(`{"posted":2,"approval":"stale","stale":true,"current_head_sha":"ffffffffff"}`),
		Posted: 2, Stale: true, CurrentHead: "ffffffffff", Approval: "stale"}
	ref.Number = 6
	if err := s.enqueueReview(tgt, ref, reviewOpts{}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 2 })
	if r := lastRecent(s); r.State != Done || r.Approval != "superseded" || r.Note != "approval superseded by a newer push (fffffff)" || r.Comments != 2 {
		t.Errorf("stale approval: %+v", r)
	}
}
