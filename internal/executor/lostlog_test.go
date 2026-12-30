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

// runWithLog runs a review whose job has finished (failed: with exit code
// 2). log answers each read of the pod's log; try counts from 1. It returns
// Run's result and how often the log was read.
func runWithLog(t *testing.T, failed bool, log func(cs *fake.Clientset, try int, marker string) (string, error)) (*Result, int, error) {
	t.Helper()
	cs := fake.NewClientset()
	marker, reads := "", 0
	cs.PrependReactor("create", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		marker = string(a.(k8stesting.CreateAction).GetObject().(*corev1.Secret).Data["CODEREVIEW_RESULT_MARKER"])
		return false, nil, nil
	})
	cs.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		job := a.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		code := int32(0)
		if failed {
			job.Status.Failed, code = 1, 2
		} else {
			job.Status.Succeeded = 1
		}
		return false, nil, cs.Tracker().Add(&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: job.Name + "-abc", Namespace: "ns", Labels: map[string]string{"codereview/job": job.Name}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code}},
			}}},
		})
	})
	cs.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "log" {
			return false, nil, nil
		}
		reads++
		out, err := log(cs, reads, marker)
		return true, &runtime.Unknown{Raw: []byte(out)}, err
	})
	k, err := NewKubernetesWithClient(config.KubeExecutor{Namespace: "ns", Image: "img:0.27.3"}, nil, cs)
	if err != nil {
		t.Fatal(err)
	}
	k.logWait = time.Millisecond
	res, err := k.Run(context.Background(), Task{ID: "x", Kind: "review", URL: "https://gitlab.example.com/g/p/-/merge_requests/1"})
	return res, reads, err
}

var errKubelet = apierrors.NewInternalError(errors.New(`dial tcp 10.0.0.1:10250: connect: connection refused`))

// TestLogReadRetried: a finished review whose log can't be read at first is
// read again, not failed (issue #261).
func TestLogReadRetried(t *testing.T) {
	res, reads, err := runWithLog(t, false, func(_ *fake.Clientset, try int, marker string) (string, error) {
		if try < 3 {
			return "", errKubelet
		}
		return "level=INFO msg=x\n" + marker + "\n{\"posted\": 2, \"model\": \"m\"}\n" + marker + "-END\n", nil
	})
	if err != nil || res.Posted != 2 || reads != 3 {
		t.Fatalf("res %+v, err %v, %d reads", res, err, reads)
	}
}

func TestLostLog(t *testing.T) {
	podLog := schema.GroupResource{Resource: "pods/log"}
	for _, c := range []struct {
		name   string
		failed bool
		log    func(cs *fake.Clientset, try int, marker string) (string, error)
		lost   bool
		reads  int
		want   string
	}{
		{"never answers", false, func(*fake.Clientset, int, string) (string, error) { return "", errKubelet }, true, logTries, "connection refused"},
		{"pod removed", false, func(cs *fake.Clientset, _ int, _ string) (string, error) {
			pods, _ := cs.Tracker().List(schema.GroupVersionResource{Version: "v1", Resource: "pods"}, schema.GroupVersionKind{Version: "v1", Kind: "Pod"}, "ns")
			for _, p := range pods.(*corev1.PodList).Items {
				_ = cs.Tracker().Delete(schema.GroupVersionResource{Version: "v1", Resource: "pods"}, "ns", p.Name)
			}
			return "", errKubelet
		}, true, 1, "without a pod"},
		{"not allowed", false, func(*fake.Clientset, int, string) (string, error) {
			return "", apierrors.NewForbidden(podLog, "p", errors.New("no"))
		}, true, 1, "forbidden"},
		{"message instead of the log", false, func(*fake.Clientset, int, string) (string, error) {
			return "unable to retrieve container logs for containerd://abc", nil
		}, true, 1, "unable to retrieve container logs"},
		{"failed review, log not allowed", true, func(*fake.Clientset, int, string) (string, error) {
			return "", apierrors.NewForbidden(podLog, "p", errors.New("no"))
		}, false, 1, "read job logs"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, reads, err := runWithLog(t, c.failed, c.log)
			var lost *LostResultError
			if err == nil || errors.As(err, &lost) != c.lost || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want lost %v with %q", err, c.lost, c.want)
			}
			if Transient(err) != nil {
				t.Error("a review that ran to its end must never run again")
			}
			if reads != c.reads {
				t.Errorf("%d reads, want %d", reads, c.reads)
			}
		})
	}
}
