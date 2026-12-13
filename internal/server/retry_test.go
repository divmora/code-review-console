package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/executor"
	"github.com/divmora/code-review-console/internal/store/storetest"
)

var errQuota = &executor.TransientError{Reason: executor.ReasonQuota, Err: errors.New(`create job: jobs.batch "crb-x" is forbidden: exceeded quota: code-review`)}

func retryQueue(t *testing.T, limit int) *Queue {
	t.Helper()
	q := NewQueue(1, 10, time.Minute, 10, slog.New(slog.NewTextHandler(io.Discard, nil)))
	q.SetRetry(limit, 20*time.Millisecond, 40*time.Millisecond)
	t.Cleanup(func() { q.Shutdown(context.Background()) })
	return q
}

// TestQueueRetriesTransientErrors: a job Kubernetes refuses for a full
// quota waits and runs again, instead of failing (issue #189).
func TestQueueRetriesTransientErrors(t *testing.T) {
	q := retryQueue(t, 3)
	q.SetRetry(3, 300*time.Millisecond, 300*time.Millisecond) // long enough to see it wait
	var tries atomic.Int32
	var retried []Record
	q.OnRetry = func(r Record) { retried = append(retried, r) }
	var quiet []bool
	err := q.Submit(&Job{Key: "k", Meta: Meta{Kind: "review"}, Run: func(ctx context.Context, rep *Report) error {
		if tries.Add(1) <= 2 {
			quiet = append(quiet, WillRetry(ctx, errQuota))
			return errQuota
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(q.Snapshot().Pending) == 1 && tries.Load() == 1 })
	p := q.Snapshot().Pending[0]
	if p.State != Pending || p.Waiting != "namespace quota full, try 2 of 4" || p.Retries != 1 || time.Until(p.ReadyAt) < 100*time.Millisecond {
		t.Errorf("waiting to try again: %+v", p)
	}
	waitFor(t, func() bool { return len(q.Snapshot().Recent) == 1 })
	r := q.Snapshot().Recent[0]
	if r.State != Done || tries.Load() != 3 || r.Note != "ran on try 3 (namespace quota full)" || r.Error != "" {
		t.Errorf("done on the third try: %+v (tries %d)", r, tries.Load())
	}
	if len(retried) != 2 || len(quiet) != 2 || !quiet[0] || !quiet[1] {
		t.Errorf("OnRetry twice, and Run knew a retry was coming: %d %v", len(retried), quiet)
	}
}

func TestQueueRetryGivesUp(t *testing.T) {
	q := retryQueue(t, 2)
	var tries atomic.Int32
	var last bool
	_ = q.Submit(&Job{Key: "k", Run: func(ctx context.Context, rep *Report) error {
		tries.Add(1)
		last = !WillRetry(ctx, errQuota)
		return errQuota
	}})
	waitFor(t, func() bool { return len(q.Snapshot().Recent) == 1 })
	r := q.Snapshot().Recent[0]
	if r.State != Failed || tries.Load() != 3 || !last || !strings.HasPrefix(r.Error, "namespace quota full: gave up after 3 tries: create job:") {
		t.Errorf("failed after the limit: %+v (tries %d, last %v)", r, tries.Load(), last)
	}
}

func TestQueueOtherErrorsFailAtOnce(t *testing.T) {
	q := retryQueue(t, 5)
	var tries atomic.Int32
	_ = q.Submit(&Job{Key: "k", Run: func(ctx context.Context, rep *Report) error {
		tries.Add(1)
		return &executor.RunError{ExitCode: 1, Message: "model error"}
	}})
	waitFor(t, func() bool { return len(q.Snapshot().Recent) == 1 })
	if r := q.Snapshot().Recent[0]; r.State != Failed || tries.Load() != 1 || r.Error != "model error" {
		t.Errorf("not retried: %+v", r)
	}
	// Retries off: a transient error fails at once too.
	q2 := retryQueue(t, 0)
	_ = q2.Submit(&Job{Key: "k", Run: func(ctx context.Context, rep *Report) error { return errQuota }})
	waitFor(t, func() bool { return len(q2.Snapshot().Recent) == 1 })
	if r := q2.Snapshot().Recent[0]; r.State != Failed || r.Error != errQuota.Error() {
		t.Errorf("with retries off: %+v", r)
	}
}

// TestQueueRetryMergesWithNewerJob: a push that arrives while a job runs
// into the quota joins its retry; the job then runs once, with both.
func TestQueueRetryMergesWithNewerJob(t *testing.T) {
	q := retryQueue(t, 3)
	release := make(chan struct{})
	var runs atomic.Int32
	var merged atomic.Bool
	var dropped []string
	q.OnDrop = func(id string) { dropped = append(dropped, id) }
	_ = q.Submit(&Job{Key: "k", Durable: "first", Run: func(ctx context.Context, rep *Report) error {
		runs.Add(1)
		<-release
		return errQuota
	}})
	waitFor(t, func() bool { return runs.Load() == 1 })
	_ = q.Submit(&Job{Key: "k", Durable: "second", Merge: func(*Job) { merged.Store(true) }, Run: func(ctx context.Context, rep *Report) error {
		runs.Add(1)
		return nil
	}})
	close(release)
	waitFor(t, func() bool { return len(q.Snapshot().Recent) == 1 })
	r := q.Snapshot().Recent[0]
	if r.State != Done || runs.Load() != 2 || !merged.Load() || r.Note != "ran on try 2 (namespace quota full)" {
		t.Errorf("one more run, with the newer job: %+v (runs %d, merged %v)", r, runs.Load(), merged.Load())
	}
	if len(dropped) != 1 || dropped[0] != "first" {
		t.Errorf("the older saved copy is dropped: %v", dropped)
	}
}

// TestRetryKeepsSavedCopyWaiting: a review that could not start goes back
// to wait in the database too, so a restart queues it again instead of
// recording it as interrupted.
func TestRetryKeepsSavedCopyWaiting(t *testing.T) {
	st := storetest.New()
	s := durableServer(t, st)
	defer stop(s)
	s.queue.SetRetry(3, time.Hour, time.Hour)
	s.exec.(*fakeExec).err = errQuota
	ref := vcs.Ref{Platform: "gitlab", Host: "127.0.0.1:1", Repo: "grp/app", Number: 11}
	if err := s.ReviewNow(context.Background(), ref, false, "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { snap := s.queue.Snapshot(); return len(snap.Pending) == 1 && snap.Pending[0].Retries == 1 })
	q := st.Queued()
	if len(q) != 1 || !q[0].StartedAt.IsZero() || time.Until(q[0].ReadyAt) < 30*time.Minute {
		t.Errorf("saved copy waits again: %+v", q)
	}
	if got := s.metrics.retries.Value(map[string]string{"kind": "review", "reason": executor.ReasonQuota}); got != 1 {
		t.Errorf("codereview_job_retries_total = %v", got)
	}
}
