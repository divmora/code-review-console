package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/divmora/code-review-console/internal/config"
)

// waitWith runs wait on a job. status answers each read of it: an error, or
// whether the job is done; try counts from 1. It returns how often it was read.
func waitWith(t *testing.T, ctx context.Context, maxOutage time.Duration, status func(try int) (done bool, err error)) (bool, int, error) {
	t.Helper()
	cs := fake.NewClientset()
	reads := 0
	cs.PrependReactor("get", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		reads++
		done, err := status(reads)
		if err != nil {
			return true, nil, err
		}
		job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j", Namespace: "ns"}}
		if done {
			job.Status.Succeeded = 1
		}
		return true, job, nil
	})
	k, err := NewKubernetesWithClient(config.KubeExecutor{Namespace: "ns", Image: "img:0.27.3"}, nil, cs)
	if err != nil {
		t.Fatal(err)
	}
	k.poll, k.maxOutage = 2*time.Millisecond, maxOutage
	ok, _, err := k.wait(ctx, "j")
	return ok, reads, err
}

// TestStatusReadRetried: failed status reads don't stop a running review
// (issue #263).
func TestStatusReadRetried(t *testing.T) {
	jobs := schema.GroupResource{Group: "batch", Resource: "jobs"}
	for name, fail := range map[string]error{
		"connection refused": errors.New("dial tcp 10.0.0.1:443: connect: connection refused"),
		"busy":               apierrors.NewTooManyRequests("slow down", 1),
		"unavailable":        apierrors.NewServiceUnavailable("restarting"),
		"timeout":            apierrors.NewServerTimeout(jobs, "get", 1),
		"401":                apierrors.NewUnauthorized("restarting"),
	} {
		t.Run(name, func(t *testing.T) {
			ok, reads, err := waitWith(t, context.Background(), time.Minute, func(try int) (bool, error) {
				if try == 2 || try == 3 {
					return false, fail
				}
				return try == 5, nil
			})
			if err != nil || !ok || reads != 5 {
				t.Errorf("ok %v, %d reads, err %v", ok, reads, err)
			}
		})
	}
}

// TestStatusOutageRestarts: the limit is on failures in a row, not on the
// time since the first one.
func TestStatusOutageRestarts(t *testing.T) {
	const outage = 100 * time.Millisecond
	start := time.Now()
	ok, _, err := waitWith(t, context.Background(), outage, func(try int) (bool, error) {
		if try%2 == 0 {
			return false, errKubelet
		}
		return time.Since(start) > 3*outage, nil
	})
	if err != nil || !ok {
		t.Errorf("ok %v, err %v", ok, err)
	}
}

func TestStatusReadGivesUp(t *testing.T) {
	jobs := schema.GroupResource{Group: "batch", Resource: "jobs"}
	for _, c := range []struct {
		name string
		fail error
		once bool
		want string
	}{
		{"no answer", errKubelet, false, "no answer for 20ms"},
		{"job gone", apierrors.NewNotFound(jobs, "j"), true, "not found"},
		{"not allowed", apierrors.NewForbidden(jobs, "j", errors.New("no")), true, "forbidden"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, reads, err := waitWith(t, context.Background(), 20*time.Millisecond, func(int) (bool, error) { return false, c.fail })
			if err == nil || !strings.Contains(err.Error(), c.want) || !errors.Is(err, c.fail) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
			if Transient(err) != nil {
				t.Error("a review that ran must never run again")
			}
			if (reads == 1) != c.once {
				t.Errorf("%d reads, want one: %v", reads, c.once)
			}
		})
	}
}

// TestStatusOutageDeadline: the job's deadline ends the wait during an outage.
func TestStatusOutageDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, _, err := waitWith(t, ctx, time.Minute, func(int) (bool, error) { return false, errKubelet })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
}
