package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Token renewal states (issue #214). A row per token keeps the state of its
// automatic renewal: the state doubles as the lock that lets only one
// replica renew a token, and holds new review jobs for it while it runs.
const (
	// RenewIdle: no renewal running.
	RenewIdle = ""
	// RenewDraining: new jobs with the token wait; running ones finish.
	RenewDraining = "draining"
	// RenewRotating: the code host is being asked for a new token. The old
	// token may already be revoked.
	RenewRotating = "rotating"
	// RenewFailed: a rotation may have revoked the old token and no new
	// one was saved. The token is never rotated again (GitLab's reuse
	// detection would revoke the whole token family); saving a new token
	// by hand clears it.
	RenewFailed = "failed"
)

// OwnerStale is how long a replica's heartbeat may be missing before it
// counts as stopped (its saved jobs and token renewals are taken over).
const OwnerStale = 90 * time.Second

// TokenRenewal is the renewal state of one code host token.
type TokenRenewal struct {
	// Token is "host:<id>" or "credential:<id>".
	Token string `json:"token"`
	State string `json:"state"`
	// Owner is the replica that runs (or ran) the renewal; OwnerAlive
	// whether its heartbeat is recent.
	Owner      string `json:"-"`
	OwnerAlive bool   `json:"-"`
	// Fingerprint identifies the token the renewal started from (a hash,
	// never the token): a failed renewal blocks only that token.
	Fingerprint string    `json:"-"`
	StartedAt   time.Time `json:"started_at,omitzero"`
	// RenewedAt is the last successful renewal.
	RenewedAt time.Time `json:"renewed_at,omitzero"`
	// Error is why the last renewal failed ("" after a success).
	Error   string    `json:"error,omitempty"`
	ErrorAt time.Time `json:"error_at,omitzero"`
	// By is who started the last renewal ("auto" or an admin).
	By string `json:"by,omitempty"`
}

// Active reports whether a renewal runs (new jobs with the token wait):
// draining or rotating, on a replica that is alive.
func (r TokenRenewal) Active() bool {
	return (r.State == RenewDraining || r.State == RenewRotating) && r.OwnerAlive
}

// RenewedToken is a renewed token to save: the host's (or credential's)
// sealed secrets with the new token, and the audit entry.
type RenewedToken struct {
	Token        string // the renewal row
	Owner        string
	HostID       int64
	CredentialID int64 // 0: the host's own token
	Secrets      string
	Actor        string
	// AuditTarget and Detail go into the audit entry (no secrets).
	AuditTarget string
	Detail      map[string]any
}

// renewalsSQL is migration 29.
const renewalsSQL = `CREATE TABLE token_renewals (
	token       text PRIMARY KEY,
	state       text NOT NULL DEFAULT '',
	owner       text NOT NULL DEFAULT '',
	fingerprint text NOT NULL DEFAULT '',
	started_at  timestamptz,
	renewed_at  timestamptz,
	error       text NOT NULL DEFAULT '',
	error_at    timestamptz,
	by_actor    text NOT NULL DEFAULT ''
);`

const renewalCols = `r.token, r.state, r.owner, r.fingerprint, r.started_at, r.renewed_at, r.error, r.error_at, r.by_actor,
	EXISTS (SELECT 1 FROM queue_owners o WHERE o.owner = r.owner AND o.seen_at > now() - make_interval(secs => $1))`

func scanRenewal(row pgx.Row) (*TokenRenewal, error) {
	var r TokenRenewal
	var started, renewed, errAt *time.Time
	err := row.Scan(&r.Token, &r.State, &r.Owner, &r.Fingerprint, &started, &renewed, &r.Error, &errAt, &r.By, &r.OwnerAlive)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	for _, p := range []struct {
		src *time.Time
		dst *time.Time
	}{{started, &r.StartedAt}, {renewed, &r.RenewedAt}, {errAt, &r.ErrorAt}} {
		if p.src != nil {
			*p.dst = *p.src
		}
	}
	return &r, nil
}

func (p *Postgres) ListTokenRenewals(ctx context.Context, stale time.Duration) ([]TokenRenewal, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+renewalCols+` FROM token_renewals r ORDER BY r.token`, stale.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TokenRenewal{}
	for rows.Next() {
		r, err := scanRenewal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (p *Postgres) BeginTokenRenewal(ctx context.Context, token, owner, fingerprint, by string, stale time.Duration) (*TokenRenewal, bool, error) {
	// Taken when idle; when a replica that drained stopped, or a drain
	// never recorded its end for a day; or when a failed (or interrupted)
	// rotation was of another token, so the token has been replaced since.
	tag, err := p.pool.Exec(ctx, `
		INSERT INTO token_renewals AS t (token, state, owner, fingerprint, started_at, by_actor) VALUES ($1, 'draining', $2, $3, now(), $4)
		ON CONFLICT (token) DO UPDATE SET state = 'draining', owner = $2, fingerprint = $3, started_at = now(), by_actor = $4
		WHERE t.state = ''
		   OR (t.state = 'failed' AND t.fingerprint <> $3)
		   OR (t.state IN ('draining', 'rotating') AND (t.state = 'draining' OR t.fingerprint <> $3)
		       AND NOT EXISTS (SELECT 1 FROM queue_owners o WHERE o.owner = t.owner AND o.seen_at > now() - make_interval(secs => $5)))
		   OR (t.state = 'draining' AND t.started_at < now() - interval '1 day')`,
		token, owner, fingerprint, by, stale.Seconds())
	if err != nil {
		return nil, false, err
	}
	r, err := scanRenewal(p.pool.QueryRow(ctx, `SELECT `+renewalCols+` FROM token_renewals r WHERE r.token = $2`, stale.Seconds(), token))
	return r, err == nil && tag.RowsAffected() == 1, err
}

func (p *Postgres) UpdateTokenRenewal(ctx context.Context, token, owner, state, reason string) error {
	tag, err := p.pool.Exec(ctx, `UPDATE token_renewals SET state = $3,
			error = CASE WHEN $4 = '' AND $3 <> '' THEN error ELSE $4 END,
			error_at = CASE WHEN $4 = '' THEN error_at ELSE now() END
		WHERE token = $1 AND owner = $2 AND state IN ('draining', 'rotating')`, token, owner, state, reason)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (p *Postgres) SaveRenewedToken(ctx context.Context, in RenewedToken) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// Still ours and rotating: nothing else may have taken the token over.
	var state string
	if err := tx.QueryRow(ctx, `SELECT state FROM token_renewals WHERE token = $1 AND owner = $2 FOR UPDATE`, in.Token, in.Owner).Scan(&state); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if state != RenewRotating {
		return ErrNotFound
	}
	q, id, action := `UPDATE hosts SET secrets = $2, updated_at = now(), updated_by = $3 WHERE id = $1`, in.HostID, "host.token.renew"
	if in.CredentialID != 0 {
		q, id, action = `UPDATE host_credentials SET secrets = $2, updated_at = now(), updated_by = $3 WHERE id = $1`, in.CredentialID, "credential.token.renew"
	}
	tag, err := tx.Exec(ctx, q, id, in.Secrets, in.Actor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := audit(ctx, tx, in.Actor, action, in.AuditTarget, in.Detail); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE token_renewals SET state = '', renewed_at = now(), error = '', error_at = NULL WHERE token = $1`, in.Token); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) ExpireTokenRenewals(ctx context.Context, stale time.Duration) ([]TokenRenewal, error) {
	rows, err := p.pool.Query(ctx, `
		UPDATE token_renewals r SET
			state = CASE WHEN r.state = 'rotating' THEN 'failed' ELSE '' END,
			error = CASE WHEN r.state = 'rotating' THEN $2 ELSE 'the renewal stopped with its console replica before rotating; the token is unchanged' END,
			error_at = now()
		WHERE r.state IN ('draining', 'rotating')
		  AND NOT EXISTS (SELECT 1 FROM queue_owners o WHERE o.owner = r.owner AND o.seen_at > now() - make_interval(secs => $1))
		RETURNING `+renewalCols, stale.Seconds(), InterruptedRotation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TokenRenewal{}
	for rows.Next() {
		r, err := scanRenewal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// InterruptedRotation is the error of a renewal whose replica stopped
// while the code host was rotating the token.
const InterruptedRotation = "the renewal stopped while GitLab was rotating the token: the old token may be revoked and the new one was not saved. Create a new token and paste it into the host"

func (p *Postgres) RunningQueued(ctx context.Context) ([]QueuedJob, error) {
	rows, err := p.pool.Query(ctx, `SELECT id, key, owner, kind, payload, ready_at, created_at, started_at FROM queued_jobs WHERE started_at IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueuedJob{}
	for rows.Next() {
		var q QueuedJob
		if err := rows.Scan(&q.ID, &q.Key, &q.Owner, &q.Kind, &q.Payload, &q.ReadyAt, &q.CreatedAt, &q.StartedAt); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}
