package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/executor"
	"github.com/divmora/code-review-console/internal/store"
)

// A renewal waits only for the saved jobs that run with its token (reviews,
// answers, help, diagrams). Short jobs that aren't saved (remember, learn,
// finding outcomes) and calls made while a webhook is answered (a comment
// author's role, a discussion's first note) can still hold the old token
// when GitLab revokes it, on any replica. They get a 401 then, and these
// helpers let them try again with the new token instead of failing.

// reasonTokenRenewed is the queue's reason for a job that met its token
// being renewed.
const reasonTokenRenewed = "its GitLab token was renewed"

// renewedLeeway widens "renewed since the call started": a replica can use
// a host it loaded a little before the renewal saved the new token.
const renewedLeeway = time.Minute

// unauthorized reports whether err is a code host's 401.
func unauthorized(err error) bool {
	var he *vcs.HTTPError
	return errors.As(err, &he) && he.Status == http.StatusUnauthorized
}

// renewedSince reports whether the token key was being rotated, or was
// renewed, since start: a 401 then most likely came from the old token.
// With wait > 0 it first waits (at most wait, or until ctx ends) for a
// rotation to finish. When it reports true after a finished renewal, the
// hosts have been reloaded, so the new token is in use on this replica.
func (s *Server) renewedSince(ctx context.Context, key string, start time.Time, wait time.Duration) bool {
	if s.store == nil || key == "" {
		return false
	}
	deadline := time.Now().Add(wait)
	for {
		rs, err := s.store.ListTokenRenewals(ctx, ownerStale)
		if err != nil {
			return false
		}
		var r store.TokenRenewal
		for _, x := range rs {
			if x.Token == key {
				r = x
			}
		}
		if r.State == store.RenewRotating && r.OwnerAlive {
			if wait <= 0 {
				return true // a job: the queue holds it until the rotation ends
			}
			if time.Now().After(deadline) || sleepCtx(ctx, renewRetryPoll) != nil {
				return false
			}
			continue
		}
		if r.RenewedAt.IsZero() || r.RenewedAt.Before(start.Add(-renewedLeeway)) {
			return false
		}
		if _, err := s.hosts.Refresh(ctx); err != nil {
			s.logger.Warn("could not check for code host changes", "error", err)
		}
		return true
	}
}

// renewRetryPoll is how often a call waiting for a rotation checks again.
var renewRetryPoll = 500 * time.Millisecond

// renewSafe wraps the Run of a job that isn't saved, so a renewal doesn't
// wait for it: a 401 after its token was renewed (or while it was being
// rotated) becomes a transient error, which the queue retries. The retry
// waits for the renewal (Job.Hold) and gets the new token (Server.current).
func (s *Server) renewSafe(platform, host string, hostID int64, repo string, run func(context.Context, *Report) error) func(context.Context, *Report) error {
	return func(ctx context.Context, rep *Report) error {
		start := time.Now()
		err := run(ctx, rep)
		if err == nil || !unauthorized(err) {
			return err
		}
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if s.renewedSince(c, s.tokenKeyOf(platform, host, hostID, repo), start, 0) {
			return &executor.TransientError{Reason: reasonTokenRenewed, Err: err}
		}
		return err
	}
}
