package executor

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A review pod can be stopped from outside: its node is reclaimed (a spot
// interruption), drained or lost, or a more important pod needs the room.
// That is no failure of the review, so the job is a TransientError and runs
// again (issue #268). The messages below are posted on the pull request:
// they name no address and no node.
var (
	errNodeGone   = &TransientError{Reason: ReasonNodeGone, Err: errors.New("the node running the review was shut down")}
	errPodEvicted = &TransientError{Reason: ReasonPodEvicted, Err: errors.New("the review was evicted from its node before it finished")}
	errPodRemoved = &TransientError{Reason: ReasonPodEvicted, Err: errors.New("the review's pod was removed before it finished, for example with its node")}
)

// deadlineExceeded tells whether a failed job ran out of time. Kubernetes
// then deletes the pod itself, which must not look like a lost node.
func deadlineExceeded(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if (c.Type == batchv1.JobFailed || c.Type == batchv1.JobFailureTarget) &&
			c.Status == corev1.ConditionTrue && c.Reason == batchv1.JobReasonDeadlineExceeded {
			return true
		}
	}
	// The failed pod can be counted before the condition is set.
	d := j.Spec.ActiveDeadlineSeconds
	return d != nil && j.Status.StartTime != nil && time.Since(j.Status.StartTime.Time) >= time.Duration(*d)*time.Second
}

// disrupted looks at a failed job's pod and returns a TransientError when
// the pod was stopped from outside, or is gone.
func (k *Kubernetes) disrupted(ctx context.Context, name string) *TransientError {
	pods, err := k.cs.CoreV1().Pods(k.cfg.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "codereview/job=" + name})
	if err != nil {
		return nil
	}
	if len(pods.Items) == 0 {
		return errPodRemoved
	}
	return podDisrupted(&pods.Items[0])
}

// podDisrupted is disrupted for one pod. A pod the kubelet evicted for using
// more than its own storage limits has the reason Evicted but no
// DisruptionTarget condition: that is the review's own failure, and would
// happen again.
func podDisrupted(p *corev1.Pod) *TransientError {
	switch p.Status.Reason {
	case "Terminated", "NodeShutdown", "Shutdown", "NodeLost": // the kubelet's graceful node shutdown, or a lost node
		return errNodeGone
	}
	for _, c := range p.Status.Conditions {
		if c.Type != corev1.DisruptionTarget || c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Reason {
		case "DeletionByTaintManager", "DeletionByPodGC":
			return errNodeGone
		}
		return errPodEvicted // a drain, preemption, or a node short of memory or disk
	}
	if p.DeletionTimestamp != nil {
		return errPodRemoved
	}
	return nil
}

// nodeUnreachable tells whether a log read failed because the API server
// can't reach the pod's node, or no longer knows it. An API server that
// doesn't answer the console is something else.
func nodeUnreachable(err error) bool {
	var st apierrors.APIStatus
	if !errors.As(err, &st) {
		return false
	}
	s := st.Status()
	if s.Code == 404 {
		return s.Details != nil && s.Details.Kind == "nodes"
	}
	if s.Code < 500 {
		return false
	}
	for _, m := range []string{"dial tcp", "dialing backend", "connection refused", "connection reset", "no route to host", "i/o timeout", "TLS handshake timeout"} {
		if strings.Contains(s.Message, m) {
			return true
		}
	}
	return false
}

// stoppedOutside tells whether the CLI ended the way it does on SIGTERM. The
// console never sends one to a job it waits for, so the kubelet did.
func stoppedOutside(exit int, stderr string) bool {
	return exit == 143 || exit != 0 && strings.Contains(lastErrorLine(stderr), "context canceled")
}

// failedOutput reads a failed job's log. The error is a TransientError when
// the pod was stopped from outside rather than failed by itself.
func (k *Kubernetes) failedOutput(ctx context.Context, name string) (string, int, error) {
	lost := func(te *TransientError, cause error) error {
		if ctx.Err() != nil {
			return ctx.Err() // stopped or timed out: never run again
		}
		slog.Warn("kubernetes executor: the review was stopped from outside", "job", name, "reason", te.Reason, "error", cause)
		return te
	}
	if te := k.disrupted(ctx, name); te != nil {
		return "", -1, lost(te, te.Err)
	}
	logs, exit, err := k.podOutput(ctx, name)
	if err == nil && !stoppedOutside(exit, logs) {
		return logs, exit, nil
	}
	// A node going down answers for a moment longer, before the pod shows
	// it: look again for as long as podOutput tries.
	wait := k.logWait
	for try := 1; ; try++ {
		if te := k.disrupted(ctx, name); te != nil {
			return "", exit, lost(te, te.Err)
		}
		if err != nil {
			if nodeUnreachable(err) {
				return "", exit, lost(errNodeGone, err)
			}
			return "", exit, err
		}
		if try == logTries {
			return logs, exit, nil
		}
		select {
		case <-ctx.Done():
			return logs, exit, nil
		case <-time.After(wait):
		}
		wait = min(2*wait, maxLogWait)
		if _, _, _, rerr := k.readPod(ctx, name); rerr != nil && nodeUnreachable(rerr) {
			return "", exit, lost(errNodeGone, rerr)
		}
	}
}
