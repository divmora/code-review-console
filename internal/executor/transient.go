package executor

import (
	"context"
	"errors"
	"net"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	utilnet "k8s.io/apimachinery/pkg/util/net"
)

// TransientError is a job that could not run for a reason that usually
// goes away by itself, so the queue runs it again later. Either the review
// CLI never started (issue #189): a full namespace quota, a busy or
// unavailable Kubernetes API server, an image that can't be pulled right
// now. Or its pod was stopped from outside (issue #268): the node was shut
// down, or the pod evicted.
type TransientError struct {
	// Reason is short, for the queue: "namespace quota full".
	Reason string
	Err    error
}

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

// Transient returns the TransientError in err's chain, or nil.
func Transient(err error) *TransientError {
	var t *TransientError
	if errors.As(err, &t) {
		return t
	}
	return nil
}

// Reasons of transient errors.
const (
	ReasonQuota     = "namespace quota full"
	ReasonAPIBusy   = "Kubernetes API busy"
	ReasonAPIDown   = "Kubernetes API unavailable"
	ReasonImagePull = "image pull failing"
	// The pod was stopped from outside while it ran (disrupted.go).
	ReasonNodeGone   = "node shut down"
	ReasonPodEvicted = "pod evicted"
)

// kubeTransient marks err, from a create call to the Kubernetes API made
// before the review pod exists, as transient when retrying may work. A
// cancelled ctx is never transient: the job was stopped or timed out.
func kubeTransient(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	reason := ""
	switch {
	case quotaExceeded(err):
		reason = ReasonQuota
	case apierrors.IsTooManyRequests(err):
		reason = ReasonAPIBusy
	case apierrors.IsServerTimeout(err), apierrors.IsTimeout(err), apierrors.IsInternalError(err),
		apierrors.IsServiceUnavailable(err), apierrors.IsUnexpectedServerError(err):
		reason = ReasonAPIDown
	default:
		var st apierrors.APIStatus
		var ne net.Error
		switch {
		case errors.As(err, &st):
			if st.Status().Code >= 500 {
				reason = ReasonAPIDown
			}
		case utilnet.IsConnectionRefused(err), utilnet.IsConnectionReset(err), utilnet.IsProbableEOF(err),
			errors.As(err, &ne) && ne.Timeout():
			// No answer at all. A TLS or DNS error is not retried: it
			// needs a fix, not time.
			reason = ReasonAPIDown
		}
	}
	if reason == "" {
		return err
	}
	return &TransientError{Reason: reason, Err: err}
}

// quotaExceeded reports a ResourceQuota refusal ("... is forbidden:
// exceeded quota: code-review, requested: ...").
func quotaExceeded(err error) bool {
	return apierrors.IsForbidden(err) && strings.Contains(err.Error(), "exceeded quota")
}

// imageMissing reports an image pull failure that waiting won't fix: the
// image or tag doesn't exist, or access to it is denied.
func imageMissing(msg string) bool {
	m := strings.ToLower(msg)
	for _, s := range []string{"not found", "manifest unknown", "name unknown", "unauthorized", "denied", "invalid reference"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}
