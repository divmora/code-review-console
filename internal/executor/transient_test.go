package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/divmora/code-review-console/internal/config"
)

var jobsGR = schema.GroupResource{Group: "batch", Resource: "jobs"}

func TestKubeTransient(t *testing.T) {
	ctx := context.Background()
	quota := apierrors.NewForbidden(jobsGR, "crb-x", errors.New("exceeded quota: code-review, requested: count/jobs.batch=1, used: count/jobs.batch=20, limited: count/jobs.batch=20"))
	cases := []struct {
		name string
		err  error
		want string // reason, "" = not transient
	}{
		{"quota", quota, ReasonQuota},
		{"other forbidden", apierrors.NewForbidden(jobsGR, "crb-x", errors.New(`User "x" cannot create resource "jobs"`)), ""},
		{"429", apierrors.NewTooManyRequests("slow down", 1), ReasonAPIBusy},
		{"500", apierrors.NewInternalError(errors.New("etcdserver: leader changed")), ReasonAPIDown},
		{"503", apierrors.NewServiceUnavailable("unavailable"), ReasonAPIDown},
		{"504", apierrors.NewTimeoutError("timeout", 1), ReasonAPIDown},
		{"connection refused", fmt.Errorf("post: %w", syscall.ECONNREFUSED), ReasonAPIDown},
		{"invalid", apierrors.NewInvalid(schema.GroupKind{Group: "batch", Kind: "Job"}, "crb-x", nil), ""},
		{"plain", errors.New("x509: certificate signed by unknown authority"), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := kubeTransient(ctx, fmt.Errorf("create job: %w", c.err))
			got := ""
			if te := Transient(err); te != nil {
				got = te.Reason
			}
			if got != c.want {
				t.Errorf("reason = %q, want %q (%v)", got, c.want, err)
			}
			if !strings.HasPrefix(err.Error(), "create job: ") {
				t.Errorf("message changed: %v", err)
			}
		})
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if Transient(kubeTransient(cancelled, apierrors.NewTooManyRequests("x", 1))) != nil {
		t.Error("an error after the job was stopped must not be retried")
	}
}

// TestRunQuotaIsTransient: a Job the quota refuses fails Run with a
// TransientError, and its Secret is cleaned up (issue #189).
func TestRunQuotaIsTransient(t *testing.T) {
	cs := fake.NewClientset()
	cs.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(jobsGR, "crb-x", errors.New("exceeded quota: code-review, requested: pods=1"))
	})
	k, _ := NewKubernetesWithClient(config.KubeExecutor{Namespace: "ns", Image: "img:0.12.0"}, nil, cs)
	_, err := k.Run(context.Background(), Task{ID: "x", Kind: "review", URL: "https://gitlab.example.com/g/p/-/merge_requests/1"})
	te := Transient(err)
	if te == nil || te.Reason != ReasonQuota || !strings.Contains(err.Error(), "exceeded quota") {
		t.Fatalf("want a transient quota error, got %v", err)
	}
	secs, _ := cs.CoreV1().Secrets("ns").List(context.Background(), metav1.ListOptions{})
	if len(secs.Items) != 0 {
		t.Errorf("the job's secret was left behind: %d", len(secs.Items))
	}
}

func TestPodQuotaAndImagePullTransient(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset(&corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "crb-q.1", Namespace: "ns"},
		InvolvedObject: corev1.ObjectReference{Kind: "Job", Name: "crb-q", Namespace: "ns"},
		Reason:         "FailedCreate",
		Message:        `pods "crb-q-abc" is forbidden: exceeded quota: code-review, requested: requests.cpu=1, used: requests.cpu=8, limited: requests.cpu=8`,
	})
	pod := func(name, reason, msg string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-abc", Namespace: "ns", Labels: map[string]string{"codereview/job": name}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: msg}},
			}}},
		}
	}
	for _, p := range []*corev1.Pod{
		pod("crb-busy", "ImagePullBackOff", "Back-off pulling image: 429 Too Many Requests"),
		pod("crb-gone", "ErrImagePull", "failed to resolve reference: ghcr.io/divmora/code-review-bot:9.9.9: not found"),
		pod("crb-cfg", "CreateContainerConfigError", `secret "crb-cfg" not found`),
	} {
		if _, err := cs.CoreV1().Pods("ns").Create(ctx, p, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	k, _ := NewKubernetesWithClient(config.KubeExecutor{Namespace: "ns"}, nil, cs)
	for name, want := range map[string]string{"crb-q": ReasonQuota, "crb-busy": ReasonImagePull, "crb-gone": "", "crb-cfg": ""} {
		err := k.checkPodStuck(ctx, name)
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		got := ""
		if te := Transient(err); te != nil {
			got = te.Reason
		}
		if got != want {
			t.Errorf("%s: reason %q, want %q (%v)", name, got, want, err)
		}
	}
}
