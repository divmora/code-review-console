package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestTokenRenewals: one replica at a time renews a token; a failed
// rotation blocks the same token but not a replaced one; a renewal of a
// stopped replica is taken over (draining) or failed (rotating); saving
// the new token audits it and ends the renewal (issue #214).
func TestTokenRenewals(t *testing.T) {
	p := openTest(t)
	ctx := context.Background()
	if _, err := p.pool.Exec(ctx, `TRUNCATE token_renewals, queue_owners, queued_jobs, hosts CASCADE`); err != nil {
		t.Fatal(err)
	}
	for _, o := range []string{"a", "b"} {
		if err := p.HeartbeatOwner(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	h, err := p.PutHost(ctx, HostRow{Platform: "gitlab", Host: "gl.example.com", BaseURL: "https://gl.example.com", Enabled: true, Secrets: "sealed-old"}, "a@x")
	if err != nil {
		t.Fatal(err)
	}
	key := "host:1"
	r, ok, err := p.BeginTokenRenewal(ctx, key, "a", "fp1", "auto", OwnerStale)
	if err != nil || !ok || r.State != RenewDraining || !r.OwnerAlive || !r.Active() {
		t.Fatalf("begin: %+v %v %v", r, ok, err)
	}
	if _, ok, _ := p.BeginTokenRenewal(ctx, key, "b", "fp1", "auto", OwnerStale); ok {
		t.Fatal("a second replica got the renewal")
	}
	if err := p.UpdateTokenRenewal(ctx, key, "b", RenewRotating, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("another replica moved it: %v", err)
	}
	if err := p.UpdateTokenRenewal(ctx, key, "a", RenewRotating, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.SaveRenewedToken(ctx, RenewedToken{Token: key, Owner: "b", HostID: h.ID, Secrets: "x", Actor: "auto"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("saved by another replica: %v", err)
	}
	if err := p.SaveRenewedToken(ctx, RenewedToken{Token: key, Owner: "a", HostID: h.ID, Secrets: "sealed-new", Actor: "auto", AuditTarget: "gitlab:gl.example.com",
		Detail: map[string]any{"old_expires": "2026-12-20", "new_expires": "2027-03-16"}}); err != nil {
		t.Fatal(err)
	}
	rows, _ := p.ListHosts(ctx)
	if rows[0].Secrets != "sealed-new" {
		t.Errorf("secrets: %q", rows[0].Secrets)
	}
	audit, _ := p.ListAudit(ctx, 5)
	if audit[0].Action != "host.token.renew" || audit[0].Target != "gitlab:gl.example.com" {
		t.Errorf("audit: %+v", audit[0])
	}
	rs, _ := p.ListTokenRenewals(ctx, OwnerStale)
	if len(rs) != 1 || rs[0].State != RenewIdle || rs[0].RenewedAt.IsZero() {
		t.Fatalf("after saving: %+v", rs)
	}

	// A rotation that failed blocks that token only.
	if _, ok, _ := p.BeginTokenRenewal(ctx, key, "a", "fp2", "auto", OwnerStale); !ok {
		t.Fatal("begin again")
	}
	_ = p.UpdateTokenRenewal(ctx, key, "a", RenewRotating, "")
	if err := p.UpdateTokenRenewal(ctx, key, "a", RenewFailed, "502"); err != nil {
		t.Fatal(err)
	}
	if r, ok, _ := p.BeginTokenRenewal(ctx, key, "a", "fp2", "auto", OwnerStale); ok || r.State != RenewFailed || r.Error != "502" {
		t.Errorf("same token after a failure: %+v %v", r, ok)
	}
	if _, ok, _ := p.BeginTokenRenewal(ctx, key, "b", "fp3", "admin@x", OwnerStale); !ok {
		t.Error("a replaced token is blocked")
	}

	// A replica that stopped: draining is taken over, rotating fails.
	if _, err := p.pool.Exec(ctx, `UPDATE queue_owners SET seen_at = now() - interval '1 hour' WHERE owner = 'b'`); err != nil {
		t.Fatal(err)
	}
	if r, ok, _ := p.BeginTokenRenewal(ctx, key, "a", "fp3", "auto", OwnerStale); !ok || r.Owner != "a" {
		t.Errorf("draining of a stopped replica: %+v %v", r, ok)
	}
	_ = p.UpdateTokenRenewal(ctx, key, "a", RenewRotating, "")
	if _, err := p.pool.Exec(ctx, `UPDATE queue_owners SET seen_at = now() - interval '1 hour' WHERE owner = 'a'`); err != nil {
		t.Fatal(err)
	}
	if r, ok, _ := p.BeginTokenRenewal(ctx, key, "b", "fp3", "auto", OwnerStale); ok || r.Active() {
		t.Errorf("rotating of a stopped replica, same token: %+v %v", r, ok)
	}
	stopped, err := p.ExpireTokenRenewals(ctx, OwnerStale)
	if err != nil || len(stopped) != 1 || stopped[0].State != RenewFailed || stopped[0].Error != InterruptedRotation {
		t.Errorf("expire: %+v %v", stopped, err)
	}

	// Started saved jobs, on any replica.
	_ = p.PutQueued(ctx, QueuedJob{ID: "q1", Key: "k", Owner: "a", Kind: "review", Payload: []byte(`{}`), ReadyAt: time.Now()})
	_ = p.PutQueued(ctx, QueuedJob{ID: "q2", Key: "k2", Owner: "b", Kind: "review", Payload: []byte(`{}`), ReadyAt: time.Now()})
	_ = p.StartQueued(ctx, "q2")
	running, err := p.RunningQueued(ctx)
	if err != nil || len(running) != 1 || running[0].ID != "q2" {
		t.Errorf("running: %+v %v", running, err)
	}
	_ = p.DeleteQueued(ctx, "q1")
	_ = p.DeleteQueued(ctx, "q2")
}
