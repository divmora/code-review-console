package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/divmora/code-review-console/internal/config"
)

func disruption(reason string) corev1.PodStatus {
	return corev1.PodStatus{Phase: corev1.PodFailed, Conditions: []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: reason}}}
}

func exited(code int32) corev1.PodStatus {
	return corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code}},
	}}}
}

// TestDisruptedReview: a failed job is transient when its pod was stopped
// from outside, and only then (issue #268).
func TestDisruptedReview(t *testing.T) {
	now := metav1.Now()
	nodes := schema.GroupResource{Resource: "nodes"}
	logs := func(out string, err error) func(int) (string, error) {
		return func(int) (string, error) { return out, err }
	}
	ownError := logs("error: model error\n", nil)
	cancelled := "error: call model: context canceled\n"
	for _, c := range []struct {
		name string
		pod  *corev1.PodStatus // nil: no pod
		del  *metav1.Time
		job  func(*batchv1.Job)
		log  func(try int) (string, error)
		// reason is the TransientError's ("" = not transient), want the message.
		reason, want string
	}{
		{name: "drained", pod: new(disruption("EvictionByEvictionAPI")), log: ownError, reason: ReasonPodEvicted, want: "evicted from its node"},
		{name: "preempted", pod: new(disruption(corev1.PodReasonPreemptionByScheduler)), log: ownError, reason: ReasonPodEvicted, want: "evicted from its node"},
		{name: "node lost", pod: new(disruption("DeletionByTaintManager")), log: ownError, reason: ReasonNodeGone, want: "the node running the review was shut down"},
		{name: "graceful node shutdown", pod: &corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Terminated"}, log: ownError, reason: ReasonNodeGone, want: "shut down"},
		{name: "pod gone", log: ownError, reason: ReasonPodEvicted, want: "removed before it finished"},
		{name: "pod being deleted", pod: new(exited(1)), del: &now, log: ownError, reason: ReasonPodEvicted, want: "removed before it finished"},
		{name: "node out of reach", pod: new(exited(1)), log: logs("", errKubelet), reason: ReasonNodeGone, want: "the node running the review was shut down"},
		{name: "node deleted", pod: new(exited(1)), log: logs("", apierrors.NewNotFound(nodes, "ip-10-0-0-1")), reason: ReasonNodeGone, want: "shut down"},
		{name: "cancelled, then out of reach", pod: new(exited(1)), log: func(try int) (string, error) {
			if try < 3 {
				return cancelled, nil
			}
			return "", errKubelet
		}, reason: ReasonNodeGone, want: "shut down"},

		{name: "own error", pod: new(exited(1)), log: ownError, want: "model error"},
		{name: "cancelled on a healthy node", pod: new(exited(1)), log: logs(cancelled, nil), want: "context canceled"},
		{name: "over its own storage limit", pod: &corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "Pod ephemeral local storage usage exceeds the total limit"}, log: ownError, want: "model error"},
		{name: "log refused", pod: new(exited(1)), log: logs("", apierrors.NewForbidden(schema.GroupResource{Resource: "pods/log"}, "p", errors.New("no"))), want: "forbidden"},
		{name: "API server out of reach", pod: new(exited(1)), log: logs("", errors.New("dial tcp 10.0.0.1:443: connect: connection refused")), want: "read job logs"},
		{name: "deadline", job: func(j *batchv1.Job) {
			j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: batchv1.JobReasonDeadlineExceeded}}
		}, log: ownError, want: "without a pod"},
		{name: "deadline, condition not set yet", job: func(j *batchv1.Job) {
			secs := int64(60)
			j.Spec.ActiveDeadlineSeconds = &secs
			j.Status.StartTime = &metav1.Time{Time: time.Now().Add(-time.Minute)}
		}, log: ownError, want: "without a pod"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs := fake.NewClientset()
			cs.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
				job := a.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
				job.Status.Failed = 1
				if c.job != nil {
					c.job(job)
				}
				if c.pod == nil {
					return false, nil, nil
				}
				return false, nil, cs.Tracker().Add(&corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Name: job.Name + "-abc", Namespace: "ns", Labels: map[string]string{"codereview/job": job.Name}, DeletionTimestamp: c.del},
					Status:     *c.pod,
				})
			})
			reads := 0
			cs.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
				if a.GetSubresource() != "log" {
					return false, nil, nil
				}
				reads++
				out, err := c.log(reads)
				return true, &runtime.Unknown{Raw: []byte(out)}, err
			})
			k, err := NewKubernetesWithClient(config.KubeExecutor{Namespace: "ns", Image: "img:0.28.0"}, nil, cs)
			if err != nil {
				t.Fatal(err)
			}
			k.logWait = time.Millisecond
			_, err = k.Run(context.Background(), Task{ID: "x", Kind: "review", URL: "https://gitlab.example.com/g/p/-/merge_requests/1"})
			got := ""
			if te := Transient(err); te != nil {
				got = te.Reason
			}
			if err == nil || got != c.reason || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v (reason %q), want reason %q with %q", err, got, c.reason, c.want)
			}
			if c.reason != "" && strings.Contains(err.Error(), "10.") {
				t.Errorf("the message shows an internal address: %v", err)
			}
		})
	}
}

// TestDisruptedAfterStop: a job the console stopped or that ran out of time
// is never run again, whatever happened to its pod.
func TestDisruptedAfterStop(t *testing.T) {
	k, err := NewKubernetesWithClient(config.KubeExecutor{Namespace: "ns"}, nil, fake.NewClientset())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := k.failedOutput(ctx, "j"); err == nil || Transient(err) != nil {
		t.Errorf("err = %v, want one that isn't transient", err)
	}
}
