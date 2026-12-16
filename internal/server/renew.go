package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/store"
)

// Automatic renewal of GitLab tokens (issue #214). GitLab revokes the old
// token the moment it rotates it, and review jobs get a copy of the token
// when they start, so a renewal:
//
//  1. takes the token's renewal row (store.BeginTokenRenewal): only one
//     replica renews a token, and new jobs with the token wait (Job.Hold);
//  2. waits for the running jobs with the token, on every replica, to
//     finish (saved jobs that started, store.RunningQueued);
//  3. writes "rotating" (so the database is known to be writable), then
//     rotates with an explicit end date;
//  4. saves the new token, trying again for a while (GitLab shows it only
//     once), with an audit entry, and lets the jobs go on.
//
// A rotation that may have revoked the old token but left no saved new
// one marks the token failed: it is never rotated again (GitLab's reuse
// detection would revoke the token family), and the panel says to
// replace it by hand.

// renewTimings are the renewal's waits; tests shorten them.
var renewTimings = struct {
	every    time.Duration // how often automatic renewals are checked
	grace    time.Duration // after draining starts, before counting jobs
	poll     time.Duration // between counts of running jobs
	saveWait time.Duration // first wait before saving again
	saves    int           // tries to save the new token
}{every: time.Hour, grace: 15 * time.Second, poll: 5 * time.Second, saveWait: 2 * time.Second, saves: 6}

// renewalMaxAge is how long past the drain limit a renewal may hold its
// token's jobs: one that never recorded its end (the database failed)
// stops holding them then.
const renewalMaxAge = 10 * time.Minute

// RenewAuto is the audit actor of automatic renewals.
const RenewAuto = "automatic token renewal"

// renewalHost is the host acting with the token to renew: the host's own
// (credID 0) or a credential's.
func (s *Server) renewalHost(hostID, credID int64) (hosts.Host, error) {
	h, ok := s.hosts.Get(hostID)
	if !ok {
		return hosts.Host{}, store.ErrNotFound
	}
	if credID != 0 {
		c, ok := s.hosts.Credential(credID)
		if !ok || c.HostID != hostID {
			return hosts.Host{}, store.ErrNotFound
		}
		h = h.WithCredential(c)
	}
	return h, nil
}

// RenewToken starts renewing a host's token (credID 0) or a credential's
// now ("Renew now" in the admin panel). It checks what it can at once
// and says why the renewal can't start (shown to the admin as is); the
// renewal itself runs in the background (it waits for running reviews).
func (s *Server) RenewToken(ctx context.Context, hostID, credID int64, by string) error {
	if s.store == nil {
		return errors.New("renewing tokens needs the database")
	}
	h, err := s.renewalHost(hostID, credID)
	if err != nil {
		return err
	}
	if why := s.hosts.RenewBlocker(h); why != "" {
		return errors.New(why)
	}
	if why := s.renewBusy(ctx, h); why != "" {
		return errors.New(why)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), s.drainLimit()+5*time.Minute)
		defer cancel()
		_ = s.renew(ctx, h, by)
	}()
	return nil
}

// renewBusy says why h's token can't be renewed now: a renewal runs, or a
// failed one blocks it.
func (s *Server) renewBusy(ctx context.Context, h hosts.Host) string {
	rs, err := s.store.ListTokenRenewals(ctx, ownerStale)
	if err != nil {
		return "the database can't be read: " + err.Error()
	}
	for _, r := range rs {
		if r.Token == hosts.TokenKey(h) {
			return busyReason(r, hosts.Fingerprint(h.Token))
		}
	}
	return ""
}

func busyReason(r store.TokenRenewal, fingerprint string) string {
	switch {
	case r.Active():
		return "the token is being renewed already"
	case (r.State == store.RenewFailed || r.State == store.RenewRotating) && r.Fingerprint == fingerprint:
		return "a renewal of this token failed in a way that may have revoked it (" + r.Error + "): replace the token by hand"
	}
	return ""
}

// drainLimit is how long a renewal waits for running jobs: the job
// timeout and two minutes.
func (s *Server) drainLimit() time.Duration {
	return s.tuning.Get(context.Background()).JobTimeoutDuration() + 2*time.Minute
}

// renew renews h's token (see the top of this file). by is the admin, or
// RenewAuto.
func (s *Server) renew(ctx context.Context, h hosts.Host, by string) error {
	key, fp := hosts.TokenKey(h), hosts.Fingerprint(h.Token)
	name := h.Name
	if h.Credential != 0 {
		if c, ok := s.hosts.Credential(h.Credential); ok {
			base, _ := s.hosts.Get(h.ID)
			name = c.Label(base)
		}
	}
	log := s.logger.With("token", name, "by", by)
	row, ok, err := s.store.BeginTokenRenewal(ctx, key, s.owner, fp, by, ownerStale)
	if err != nil {
		log.Error("token not renewed: the database can't be written", "error", err)
		return fmt.Errorf("the database can't be written, so the token was not renewed: %w", err)
	}
	if !ok {
		why := "the token is being renewed already"
		if row != nil {
			why = firstNonEmpty(busyReason(*row, fp), why)
		}
		log.Info("token not renewed", "reason", why)
		return errors.New(why)
	}
	// end records why the renewal stopped. state is idle when the old
	// token still works, failed when it may not.
	end := func(state, reason string) error {
		// Retried: a renewal left draining would hold the token's jobs
		// (until renewalMaxAge).
		for try := 1; ; try++ {
			err := s.store.UpdateTokenRenewal(context.WithoutCancel(ctx), key, s.owner, state, reason)
			if err == nil || errors.Is(err, store.ErrNotFound) || try >= 3 {
				if err != nil {
					log.Warn("could not record the end of a token renewal", "error", err)
				}
				break
			}
			time.Sleep(renewTimings.saveWait)
		}
		if state == store.RenewFailed {
			log.Error("token renewal failed: replace the token by hand", "reason", reason)
		} else {
			log.Warn("token not renewed; it is tried again later", "reason", reason)
		}
		return errors.New(reason)
	}
	log.Info("renewing the token: new reviews with it wait until it is done")
	if err := s.drainToken(ctx, key); err != nil {
		return end(store.RenewIdle, err.Error())
	}
	// The token may have changed while reviews finished (saved by hand).
	cur, err := s.renewalHost(h.ID, h.Credential)
	if err != nil || cur.Token != h.Token {
		return end(store.RenewIdle, "the token changed while the renewal waited for running reviews; nothing renewed")
	}
	if err := s.store.UpdateTokenRenewal(ctx, key, s.owner, store.RenewRotating, ""); err != nil {
		return end(store.RenewIdle, "the database can't be written, so the token was not renewed: "+err.Error())
	}
	old, _ := s.hosts.ExpiryOf(h)
	want := hosts.NewEndDate(time.Now(), old, h.Renew)
	newToken, newEnd, err := hosts.Rotate(ctx, h, want)
	if err != nil {
		var re *hosts.RotateError
		if errors.As(err, &re) && re.Safe {
			return end(store.RenewIdle, err.Error())
		}
		return end(store.RenewFailed, err.Error()+": the old token may be revoked. Create a new token and paste it into the host")
	}
	// GitLab shows the new token once: keep trying to save it.
	rt, err := s.hosts.RenewedToken(h, newToken)
	if err == nil {
		rt.Token, rt.Owner, rt.Actor = key, s.owner, by
		rt.AuditTarget = h.Platform + ":" + h.Host
		if h.Credential != 0 {
			rt.AuditTarget = strconv.FormatInt(h.Credential, 10)
		}
		rt.Detail = map[string]any{"host_id": h.ID, "old_expires": dateOrNone(old.Expires), "new_expires": dateOrNone(firstTime(newEnd, want)),
			"requested_expires": want.Format("2006-01-02"), "secrets_changed": []string{"token:renewed"}}
		if h.Credential != 0 {
			rt.Detail["credential_id"] = h.Credential
		}
		wait := renewTimings.saveWait
		for try := 1; ; try++ {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			err = s.hosts.SaveRenewed(sctx, rt)
			cancel()
			if err == nil || errors.Is(err, store.ErrNotFound) || try >= renewTimings.saves {
				break
			}
			log.Warn("could not save the renewed token; trying again", "try", try, "error", err)
			time.Sleep(wait)
			wait *= 2
		}
	}
	if err != nil {
		return end(store.RenewFailed, "GitLab issued a new token but the console could not save it ("+err.Error()+"), and the old token no longer works. Create a new token and paste it into the host")
	}
	// What GitLab says about the new token: its end date and scopes.
	nh := h
	nh.Token = newToken
	e := hosts.LookupTokenExpiry(ctx, nh)
	if e.Error != "" || !e.Known {
		e = hosts.TokenExpiry{Known: !newEnd.IsZero(), Expires: newEnd, Checked: time.Now(), Scopes: old.Scopes, Created: time.Now()}
	}
	s.hosts.RecordTokenExpiry(nh, e)
	log.Info("token renewed", "old_expires", dateOrNone(old.Expires), "new_expires", dateOrNone(e.Expires))
	return nil
}

func dateOrNone(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

func firstTime(v ...time.Time) time.Time {
	for _, t := range v {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

// drainToken waits until no job that started with the token key runs, on
// any replica (saved jobs), for at most drainLimit. New jobs already wait
// (Job.Hold); the grace covers jobs that were starting as the renewal
// began.
func (s *Server) drainToken(ctx context.Context, key string) error {
	deadline := time.Now().Add(s.drainLimit())
	if err := sleepCtx(ctx, renewTimings.grace); err != nil {
		return err
	}
	for {
		n, err := s.runningWith(ctx, key)
		if err != nil {
			return fmt.Errorf("could not check for running reviews: %w", err)
		}
		if n == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d review(s) with this token were still running after %s, so it was not renewed", n, s.drainLimit().Round(time.Minute))
		}
		if err := sleepCtx(ctx, renewTimings.poll); err != nil {
			return err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// runningWith counts the started saved jobs that use the token key.
func (s *Server) runningWith(ctx context.Context, key string) (int, error) {
	jobs, err := s.store.RunningQueued(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, q := range jobs {
		var p queuedPayload
		if json.Unmarshal(q.Payload, &p) == nil && s.tokenKeyOf(p.Platform, p.Host, p.HostID, p.Repo) == key {
			n++
		}
	}
	return n, nil
}

// tokenKeyOf is the token a job for repo on a host uses ("" when the
// host is gone).
func (s *Server) tokenKeyOf(platform, host string, hostID int64, repo string) string {
	var h hosts.Host
	ok := false
	if hostID != 0 {
		h, ok = s.hosts.Get(hostID)
	} else {
		h, ok = s.hosts.Find(platform, host)
	}
	if !ok {
		return ""
	}
	return hosts.TokenKey(s.hosts.ForRepo(h, repo))
}

// tokenHold is a job's Hold: it waits while its token is renewed. After a
// renewal on another replica it reloads the hosts first, so the job gets
// the new token.
func (s *Server) tokenHold(platform, host string, hostID int64, repo string) func(context.Context) string {
	return func(ctx context.Context) string {
		if s.store == nil {
			return ""
		}
		rs, err := s.store.ListTokenRenewals(ctx, ownerStale)
		if err != nil || len(rs) == 0 {
			return "" // fail open: a renewal can't run without the database either
		}
		key := s.tokenKeyOf(platform, host, hostID, repo)
		for _, r := range rs {
			if r.Token != key {
				continue
			}
			if r.Active() && time.Since(r.StartedAt) < s.drainLimit()+renewalMaxAge {
				return "waiting for its GitLab token to be renewed"
			}
			if time.Since(r.RenewedAt) < 10*time.Minute {
				if _, err := s.hosts.Refresh(ctx); err != nil {
					s.logger.Warn("could not check for code host changes", "error", err)
				}
			}
		}
		return ""
	}
}

// current is tgt rebuilt from the hosts as they are now, so a job that
// waited gets a token renewed (or replaced) meanwhile. A host that is
// gone or disabled keeps tgt (the job fails as it would have).
func (s *Server) current(tgt target, repo string) target {
	if tgt.host.ID == 0 {
		return tgt
	}
	t, err := s.targetByID(tgt.host.Platform, tgt.host.ID, tgt.installation, repo)
	if err != nil {
		return tgt
	}
	return t
}

// renewLoop renews the tokens that have automatic renewal on when they
// come within their renewal window, and ends the renewals of replicas
// that stopped. Every replica runs it; the renewal row lets one renew.
func (s *Server) renewLoop() {
	select {
	case <-s.stopPrune:
		return
	case <-time.After(2 * time.Minute): // after the first expiry check
	}
	tk := time.NewTicker(renewTimings.every)
	defer tk.Stop()
	for {
		s.renewDue(context.Background())
		select {
		case <-s.stopPrune:
			return
		case <-tk.C:
		}
	}
}

// renewDue runs the automatic renewals that are due, one at a time.
func (s *Server) renewDue(ctx context.Context) {
	if s.store == nil {
		return
	}
	ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
	stopped, err := s.store.ExpireTokenRenewals(ectx, ownerStale)
	cancel()
	if err != nil {
		s.logger.Warn("could not check token renewals", "error", err)
	}
	for _, r := range stopped {
		if r.State == store.RenewFailed {
			s.logger.Error("a token renewal was interrupted while rotating: replace the token by hand", "token", r.Token)
		}
	}
	for _, h := range s.renewalsDue(time.Now()) {
		rctx, cancel := context.WithTimeout(ctx, s.drainLimit()+5*time.Minute)
		_ = s.renew(rctx, h, RenewAuto)
		cancel()
	}
}

// renewalsDue are the tokens with automatic renewal on whose end date is
// within their renewal window, and that can renew themselves.
func (s *Server) renewalsDue(now time.Time) []hosts.Host {
	var out []hosts.Host
	due := func(h hosts.Host) {
		if !h.Renew.Auto || h.Token == "" || s.hosts.RenewBlocker(h) != "" {
			return
		}
		e, ok := s.hosts.ExpiryOf(h)
		if !ok || !e.Known || e.Expires.IsZero() || e.Error != "" {
			return
		}
		if e.Expires.Sub(now) <= time.Duration(h.Renew.Before())*24*time.Hour && now.Before(e.Expires) {
			out = append(out, h)
		}
	}
	for _, h := range s.hosts.Enabled(hosts.GitLab) {
		due(h)
		for _, c := range s.hosts.ActiveCredentials(h) {
			due(h.WithCredential(c))
		}
	}
	return out
}
