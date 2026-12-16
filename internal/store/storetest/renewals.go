package storetest

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/divmora/code-review-console/internal/store"
)

func (m *Memory) alive(owner string, stale time.Duration) bool {
	seen, ok := m.owners[owner]
	return ok && time.Since(seen) <= stale
}

func (m *Memory) renewal(token string, stale time.Duration) *store.TokenRenewal {
	r, ok := m.renewals[token]
	if !ok {
		return nil
	}
	out := *r
	out.OwnerAlive = m.alive(r.Owner, stale)
	return &out
}

func (m *Memory) RunningQueued(context.Context) ([]store.QueuedJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.QueuedJob{}
	for _, q := range m.queued {
		if !q.StartedAt.IsZero() {
			out = append(out, q)
		}
	}
	return out, nil
}

func (m *Memory) ListTokenRenewals(_ context.Context, stale time.Duration) ([]store.TokenRenewal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.TokenRenewal{}
	for t := range m.renewals {
		out = append(out, *m.renewal(t, stale))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Token < out[j].Token })
	return out, nil
}

func (m *Memory) BeginTokenRenewal(_ context.Context, token, owner, fingerprint, by string, stale time.Duration) (*store.TokenRenewal, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.renewals == nil {
		m.renewals = map[string]*store.TokenRenewal{}
	}
	r, ok := m.renewals[token]
	if !ok {
		r = &store.TokenRenewal{Token: token}
		m.renewals[token] = r
	}
	dead := !m.alive(r.Owner, stale)
	take := !ok || r.State == store.RenewIdle ||
		(r.State == store.RenewFailed && r.Fingerprint != fingerprint) ||
		(r.State == store.RenewDraining && (dead || time.Since(r.StartedAt) > 24*time.Hour)) ||
		(r.State == store.RenewRotating && dead && r.Fingerprint != fingerprint)
	if take {
		r.State, r.Owner, r.Fingerprint, r.StartedAt, r.By = store.RenewDraining, owner, fingerprint, time.Now(), by
	}
	return m.renewal(token, stale), take, nil
}

func (m *Memory) UpdateTokenRenewal(_ context.Context, token, owner, state, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.FailRenewalWrites {
		return errMemory
	}
	r, ok := m.renewals[token]
	if !ok || r.Owner != owner || (r.State != store.RenewDraining && r.State != store.RenewRotating) {
		return store.ErrNotFound
	}
	r.State = state
	if reason != "" {
		r.Error, r.ErrorAt = reason, time.Now()
	}
	return nil
}

func (m *Memory) SaveRenewedToken(_ context.Context, in store.RenewedToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.FailSaveRenewed > 0 {
		m.FailSaveRenewed--
		return errMemory
	}
	r, ok := m.renewals[in.Token]
	if !ok || r.Owner != in.Owner || r.State != store.RenewRotating {
		return store.ErrNotFound
	}
	action := "host.token.renew"
	if in.CredentialID != 0 {
		c, ok := m.creds[in.CredentialID]
		if !ok {
			return store.ErrNotFound
		}
		c.Secrets, c.UpdatedAt, c.UpdatedBy = in.Secrets, time.Now(), in.Actor
		action = "credential.token.renew"
	} else {
		h, ok := m.hosts[in.HostID]
		if !ok {
			return store.ErrNotFound
		}
		h.Secrets, h.UpdatedAt, h.UpdatedBy = in.Secrets, time.Now(), in.Actor
	}
	m.hostsVersion++
	m.addAudit(in.Actor, action, in.AuditTarget, in.Detail)
	r.State, r.RenewedAt, r.Error, r.ErrorAt = store.RenewIdle, time.Now(), "", time.Time{}
	return nil
}

func (m *Memory) ExpireTokenRenewals(_ context.Context, stale time.Duration) ([]store.TokenRenewal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.TokenRenewal{}
	for t, r := range m.renewals {
		if (r.State != store.RenewDraining && r.State != store.RenewRotating) || m.alive(r.Owner, stale) {
			continue
		}
		if r.State == store.RenewRotating {
			r.State, r.Error = store.RenewFailed, store.InterruptedRotation
		} else {
			r.State, r.Error = store.RenewIdle, "the renewal stopped with its console replica before rotating; the token is unchanged"
		}
		r.ErrorAt = time.Now()
		out = append(out, *m.renewal(t, stale))
	}
	return out, nil
}

var errMemory = errors.New("storetest: write failed")

// OwnerSeen reports whether owner has sent a heartbeat (tests).
func (m *Memory) OwnerSeen(owner string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.owners[owner]
	return ok
}
