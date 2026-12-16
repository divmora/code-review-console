package admin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/divmora/code-review-console/internal/expiry"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/store"
)

// Renewer renews code host tokens now (the server, issue #214). It returns
// why when the renewal can't start (store.ErrNotFound for an unknown host
// or credential); the renewal itself runs in the background.
type Renewer interface {
	RenewToken(ctx context.Context, hostID, credID int64, by string) error
}

// renewalView is what the Code hosts page shows about a token's automatic
// renewal.
type renewalView struct {
	// Blocker says why the token can't renew itself ("" when it can).
	Blocker string `json:"blocker,omitempty"`
	// State is "", "renewing" or "failed" (a renewal may have revoked the
	// token and no new one was saved: replace it by hand).
	State     string    `json:"state,omitempty"`
	RenewedAt time.Time `json:"renewed_at,omitzero"`
	By        string    `json:"by,omitempty"`
	// Error is why the last renewal failed, ErrorAt when.
	Error   string    `json:"error,omitempty"`
	ErrorAt time.Time `json:"error_at,omitzero"`
	// From is when automatic renewal starts (the end date less the
	// renewal window), when it is on and the end date is known.
	From time.Time `json:"from,omitzero"`
}

// renewals are the stored token renewals by token key (empty on error:
// they are a hint, not a reason to fail the page).
func (a *Admin) renewals(ctx context.Context) map[string]store.TokenRenewal {
	out := map[string]store.TokenRenewal{}
	rs, err := a.store.ListTokenRenewals(ctx, store.OwnerStale)
	if err != nil {
		a.logger.Warn("token renewals unavailable", "error", err)
		return out
	}
	for _, r := range rs {
		out[r.Token] = r
	}
	return out
}

// viewRenewal describes the renewal of the token h acts with (nil for a
// host that isn't GitLab or has no token).
func (a *Admin) viewRenewal(h hosts.Host, rs map[string]store.TokenRenewal) *renewalView {
	if h.Platform != hosts.GitLab || h.Token == "" {
		return nil
	}
	v := &renewalView{Blocker: a.Hosts.RenewBlocker(h)}
	if e, ok := a.Hosts.ExpiryOf(h); ok && h.Renew.Auto && e.Known && !e.Expires.IsZero() {
		v.From = e.Expires.AddDate(0, 0, -h.Renew.Before())
	}
	r, ok := rs[hosts.TokenKey(h)]
	if !ok {
		return v
	}
	v.RenewedAt = r.RenewedAt
	if !r.RenewedAt.IsZero() {
		v.By = r.By
	}
	// A failure of an earlier token (replaced by hand since) is history.
	if r.Fingerprint != hosts.Fingerprint(h.Token) {
		return v
	}
	switch {
	case r.Active():
		v.State, v.By = "renewing", r.By
	case expiry.RenewalBroken(r):
		v.State = "failed"
	}
	if r.Error != "" && r.ErrorAt.After(r.RenewedAt) {
		v.Error, v.ErrorAt = r.Error, r.ErrorAt
	}
	if v.State == "failed" && v.Error == "" {
		v.Error = store.InterruptedRotation
	}
	return v
}

// expiryWarnings are the license and token warnings, with what the
// token renewals add (issue #214).
func (a *Admin) expiryWarnings(ctx context.Context) []expiry.Warning {
	now := time.Now()
	ws := expiry.All(a.Lic.Status(), a.Hosts, now)
	if a.Hosts == nil {
		return ws
	}
	rs, err := a.store.ListTokenRenewals(ctx, store.OwnerStale)
	if err != nil {
		return ws
	}
	return expiry.Renewals(ws, a.Hosts, rs, now)
}

// apiRenewHost renews a host's own GitLab token now ("Renew now").
func (a *Admin) apiRenewHost(w http.ResponseWriter, r *http.Request, s *store.Session) {
	h, ok := a.hostByID(w, r)
	if !ok {
		return
	}
	a.renewNow(w, r, s, h.ID, 0)
}

// apiRenewCredential renews a credential's GitLab token now.
func (a *Admin) apiRenewCredential(w http.ResponseWriter, r *http.Request, s *store.Session) {
	c, h, ok := a.credentialByID(w, r)
	if !ok {
		return
	}
	a.renewNow(w, r, s, h.ID, c.ID)
}

func (a *Admin) renewNow(w http.ResponseWriter, r *http.Request, s *store.Session, hostID, credID int64) {
	if a.Renewer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "token renewal is not available"})
		return
	}
	err := a.Renewer.RenewToken(r.Context(), hostID, credID, s.Email)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case err != nil:
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"state": "renewing",
			"message": "Renewing: new reviews with this token wait, running ones finish, then GitLab issues the new token."})
	}
}
