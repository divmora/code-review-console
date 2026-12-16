// Package expiry warns before something that keeps reviews running
// expires: the Divmora license and the code host tokens. The admin panel
// shows the warnings as a banner, Setup and the host rows; the server
// logs them once a day.
package expiry

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/divmora/code-review-console/internal/ee/license"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/store"
)

// Soon is how far ahead warnings start.
const Soon = 14 * 24 * time.Hour

// Severity of a warning.
const (
	Warn = "warn" // expires within Soon
	Bad  = "bad"  // expired (or the license is in its grace period)
)

// Warning is one thing about to expire, or expired.
type Warning struct {
	Kind   string `json:"kind"` // license or host
	HostID int64  `json:"host_id,omitempty"`
	// CredentialID is set for a credential's token (issue #136).
	CredentialID int64     `json:"credential_id,omitempty"`
	Name         string    `json:"name"`
	Expires      time.Time `json:"expires"`
	Days         int       `json:"days"` // whole days left (negative: days ago)
	Severity     string    `json:"severity"`
	Message      string    `json:"message"`
}

// DaysLeft is the number of whole days from now until t (rounded up, so
// "expires tomorrow" is 1); negative once t has passed.
func DaysLeft(t, now time.Time) int {
	d := t.Sub(now).Hours() / 24
	if d >= 0 {
		return int(math.Ceil(d))
	}
	return int(math.Floor(d))
}

// TokenTime is when a token stops working, in UTC with the time, so the
// cut-off is unambiguous ("22 Dec 2026, 00:00 UTC" for a GitLab token
// dated 22 Dec: it stops at the start of that day).
func TokenTime(t time.Time) string {
	return t.UTC().Format("2 Jan 2006, 15:04 UTC")
}

// License returns a warning for a license that expires within Soon (a
// license in its grace period or expired already has its own banner).
func License(st license.Status, now time.Time) (Warning, bool) {
	if st.State != license.Active || st.Expires.IsZero() || st.Expires.Sub(now) > Soon {
		return Warning{}, false
	}
	days := DaysLeft(st.Expires, now)
	return Warning{Kind: "license", Name: "Divmora license", Expires: st.Expires, Days: days, Severity: Warn,
		Message: fmt.Sprintf("The Divmora license expires on %s (%s). After its grace period paid features stop: more hosts, rules, learnings, budgets, the Docker and Kubernetes executors.",
			st.Expires.UTC().Format("2 Jan 2006"), inDays(days))}, true
}

// Host returns a warning for a host whose token expires within Soon or
// has expired.
func Host(h hosts.Host, e hosts.TokenExpiry, now time.Time) (Warning, bool) {
	if !e.Known || e.Expires.IsZero() || e.Expires.Sub(now) > Soon {
		return Warning{}, false
	}
	name := h.Name
	if name == "" {
		name = h.Host
	}
	days := DaysLeft(e.Expires, now)
	w := Warning{Kind: "host", HostID: h.ID, Name: name, Expires: e.Expires, Days: days, Severity: Warn}
	if !now.Before(e.Expires) {
		w.Severity = Bad
		w.Message = fmt.Sprintf("The token of %s expired on %s: reviews and replies on it fail until it is replaced.", name, TokenTime(e.Expires))
		return w, true
	}
	w.Message = fmt.Sprintf("The token of %s expires on %s (%s): reviews and replies on it stop then. Create a new token and paste it into the host.",
		name, TokenTime(e.Expires), inDays(days))
	return w, true
}

// All returns the warnings for the license and every enabled host, the
// most urgent first.
func All(st license.Status, reg *hosts.Registry, now time.Time) []Warning {
	out := []Warning{}
	if w, ok := License(st, now); ok {
		out = append(out, w)
	}
	if reg != nil {
		for _, h := range reg.Enabled("") {
			if e, ok := reg.TokenExpiryOf(h.ID); ok {
				if w, ok := Host(h, e, now); ok {
					out = append(out, w)
				}
			}
			for _, c := range reg.ActiveCredentials(h) {
				e, ok := reg.CredentialExpiryOf(c.ID)
				if !ok {
					continue
				}
				named := h
				named.Name = c.Label(h)
				if w, ok := Host(named, e, now); ok {
					w.CredentialID = c.ID
					out = append(out, w)
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Expires.Before(out[j].Expires) })
	return out
}

func inDays(n int) string {
	switch {
	case n <= 0:
		return "today"
	case n == 1:
		return "tomorrow"
	}
	return fmt.Sprintf("in %d days", n)
}

// Renewals adds what the automatic renewals of the tokens (issue #214)
// say to ws: why the last renewal failed, that a renewal runs, or that
// one is planned. A renewal that may have revoked the token without
// saving a new one is a warning of its own, whatever the end date. rs are
// the stored renewals; one recorded for an earlier token (replaced by
// hand since) is ignored.
func Renewals(ws []Warning, reg *hosts.Registry, rs []store.TokenRenewal, now time.Time) []Warning {
	if reg == nil || len(ws)+len(rs) == 0 {
		return ws
	}
	tokens := map[string]hosts.Host{}
	for _, h := range reg.Enabled(hosts.GitLab) {
		tokens[hosts.TokenKey(h)] = h
		for _, c := range reg.ActiveCredentials(h) {
			hc := h.WithCredential(c)
			hc.Name = c.Label(h)
			tokens[hosts.TokenKey(hc)] = hc
		}
	}
	byKey := map[string]store.TokenRenewal{}
	for _, r := range rs {
		if h, ok := tokens[r.Token]; ok && h.Token != "" && r.Fingerprint == hosts.Fingerprint(h.Token) {
			byKey[r.Token] = r
		}
	}
	warned := map[string]bool{}
	for i, w := range ws {
		if w.Kind != "host" {
			continue
		}
		key := "host:" + strconv.FormatInt(w.HostID, 10)
		if w.CredentialID != 0 {
			key = "credential:" + strconv.FormatInt(w.CredentialID, 10)
		}
		h, ok := tokens[key]
		if !ok {
			continue
		}
		r, hasRow := byKey[key]
		switch {
		case hasRow && RenewalBroken(r):
			warned[key] = true
			ws[i].Severity = Bad
			ws[i].Message = brokenMessage(w.Name, r)
		case hasRow && r.Active():
			ws[i].Message += " It is being renewed now."
		case hasRow && r.Error != "" && r.ErrorAt.After(r.RenewedAt):
			ws[i].Message += " Automatic renewal failed: " + r.Error + "."
		case h.Renew.Auto && now.Before(w.Expires):
			ws[i].Message += " Automatic renewal is on: the console renews it before then."
		}
	}
	for key, r := range byKey {
		if warned[key] || !RenewalBroken(r) {
			continue
		}
		h := tokens[key]
		name := h.Name
		if name == "" {
			name = h.Host
		}
		w := Warning{Kind: "host", HostID: h.ID, CredentialID: h.Credential, Name: name, Expires: r.ErrorAt, Severity: Bad, Message: brokenMessage(name, r)}
		ws = append(ws, w)
	}
	sort.SliceStable(ws, func(i, j int) bool {
		if (ws[i].Severity == Bad) != (ws[j].Severity == Bad) {
			return ws[i].Severity == Bad
		}
		return ws[i].Expires.Before(ws[j].Expires)
	})
	return ws
}

// RenewalBroken reports a renewal that may have revoked its token without
// saving a new one: failed, or interrupted while rotating.
func RenewalBroken(r store.TokenRenewal) bool {
	return r.State == store.RenewFailed || (r.State == store.RenewRotating && !r.OwnerAlive)
}

func brokenMessage(name string, r store.TokenRenewal) string {
	why := r.Error
	if why == "" {
		why = store.InterruptedRotation
	}
	return fmt.Sprintf("The automatic renewal of the token of %s failed: %s. Reviews on it fail until a new token is saved.", name, strings.TrimSuffix(why, "."))
}
