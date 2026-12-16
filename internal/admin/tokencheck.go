package admin

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/divmora/code-review-console/internal/expiry"
	"github.com/divmora/code-review-console/internal/hosts"
)

// A save that brings a new token checks it before it replaces the working
// one (issue #213): a wrong paste, a revoked token or another user's token
// is refused, so reviews keep running with the old token.

// tokenOpts are what the admin answered to an earlier refusal.
type tokenOpts struct {
	// SaveAnyway saves a token the code host couldn't be asked about
	// (offline, or not reachable from the console).
	SaveAnyway bool `json:"save_anyway"`
	// Confirm accepts the warnings: another user, or an earlier end.
	Confirm bool `json:"confirm"`
}

// tokenChange tells the admin what a saved token changed.
type tokenChange struct {
	User         string             `json:"user,omitempty"`
	PreviousUser string             `json:"previous_user,omitempty"`
	Expiry       *hosts.TokenExpiry `json:"token_expiry,omitempty"`
	// PreviousExpiry is what was known about the token it replaced.
	PreviousExpiry *hosts.TokenExpiry `json:"previous_token_expiry,omitempty"`
	// Unchecked is set when it was saved without a check (Save anyway).
	Unchecked bool   `json:"unchecked,omitempty"`
	Message   string `json:"message"`
}

// tokenCheck is the check of a new token, kept to be recorded once saved.
type tokenCheck struct {
	res    hosts.Check
	user   string
	expiry *hosts.TokenExpiry
	change tokenChange
}

// newHostSecret reports whether h brings a token that differs from old's
// (nil old: a new host) and can be checked before it is saved. Removing a
// token isn't one, nor is a GitHub App key (an App has no user to ask
// about) or a Bitbucket access token (it has no user either).
func newHostSecret(old *hosts.Host, h hosts.Host) bool {
	var was hosts.Host
	if old != nil {
		was = *old
	}
	switch h.Platform {
	case hosts.GitHub, hosts.GitLab:
		return h.Token != "" && h.Token != was.Token
	case hosts.Bitbucket:
		return h.Token == "" && h.APIToken != "" && h.Email != "" && (h.APIToken != was.APIToken || h.Email != was.Email || was.Token != "")
	}
	return false
}

// precheckToken checks target's new token before it is saved. prev is the
// check and expiry of the token it replaces (nil for none). It answers
// the request and returns false when the save must not go ahead.
func (a *Admin) precheckToken(w http.ResponseWriter, r *http.Request, target hosts.Host, prevCheck *hosts.Check, prevExpiry *hosts.TokenExpiry, opts tokenOpts) (*tokenCheck, bool) {
	// An approved change request was confirmed by the approving admin.
	if r.Context().Value(replayKey{}) != nil {
		opts.Confirm = true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res, user, e, rejected := probeToken(ctx, target)
	res.Source = "save"
	tc := &tokenCheck{res: res, user: user, expiry: e}
	if prevCheck != nil && prevCheck.OK {
		tc.change.PreviousUser = prevCheck.User
	}
	if prevExpiry != nil && prevExpiry.Known && prevExpiry.Error == "" {
		tc.change.PreviousExpiry = prevExpiry
	}
	if !res.OK {
		if rejected {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": "token_rejected", "check": res,
				"error": "Not saved: the code host rejected the new token (" + res.Message + "). The current token is kept."})
			return nil, false
		}
		if !opts.SaveAnyway {
			writeJSON(w, http.StatusConflict, map[string]any{"code": "unreachable", "check": res,
				"error": "Couldn't check the new token: " + res.Message + ". Save it anyway only if the code host can't be reached from the console yet."})
			return nil, false
		}
		tc.change.Unchecked = true
		tc.change.Message = "saved without a check: the code host couldn't be reached (" + res.Summary + ")"
		return tc, true
	}
	tc.change.User = user
	if e != nil && e.Error == "" {
		tc.change.Expiry = e
	}
	if target.Platform == hosts.GitLab && e != nil && e.Scopes != nil && !slices.Contains(e.Scopes, "api") {
		got := "none"
		if len(e.Scopes) > 0 {
			got = strings.Join(e.Scopes, ", ")
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": "missing_scope", "check": res, "scopes": e.Scopes,
			"error": "Not saved: the new token lacks the api scope (it has: " + got + "). Reviews post comments, so create a token with the api scope. The current token is kept."})
		return nil, false
	}
	if warnings := tokenWarnings(tc.change, time.Now()); len(warnings) > 0 && !opts.Confirm {
		writeJSON(w, http.StatusConflict, map[string]any{"code": "confirm", "check": res, "warnings": warnings, "user": user, "token_expiry": e,
			"error": strings.Join(warnings, " ")})
		return nil, false
	}
	tc.change.Message = changeMessage(tc.change)
	return tc, true
}

// tokenWarnings are what an admin confirms before the new token is saved:
// another user than the last successful check, or an earlier end.
func tokenWarnings(c tokenChange, now time.Time) []string {
	var out []string
	if c.PreviousUser != "" && c.User != "" && !strings.EqualFold(c.PreviousUser, c.User) {
		out = append(out, "The new token belongs to @"+c.User+", not @"+c.PreviousUser+": mentions, reviewer requests and approvals will come from @"+c.User+".")
	}
	if c.Expiry == nil || !c.Expiry.Known || c.Expiry.Expires.IsZero() {
		return out
	}
	end := c.Expiry.Expires
	if p := c.PreviousExpiry; p != nil && p.Known && (p.Expires.IsZero() || end.Before(p.Expires)) {
		was := "never ends"
		if !p.Expires.IsZero() {
			was = "ends on " + expiry.TokenTime(p.Expires)
		}
		out = append(out, "The new token ends on "+expiry.TokenTime(end)+", earlier than the current one ("+was+").")
	}
	if d := expiry.DaysLeft(end, now); d <= 14 {
		out = append(out, "The new token ends in "+strconv.Itoa(d)+" days ("+expiry.TokenTime(end)+").")
	}
	return out
}

// changeMessage is "connected as @bot; the token now ends 16 Mar 2027
// (was 22 Dec 2026)".
func changeMessage(c tokenChange) string {
	msg := "connected as @" + c.User
	if c.PreviousUser != "" && !strings.EqualFold(c.PreviousUser, c.User) {
		msg += " (was @" + c.PreviousUser + ")"
	}
	if c.Expiry == nil || !c.Expiry.Known {
		return msg
	}
	if c.Expiry.Expires.IsZero() {
		msg += "; the token never ends"
	} else {
		msg += "; the token now ends " + expiry.TokenTime(c.Expiry.Expires)
	}
	if p := c.PreviousExpiry; p != nil && p.Known {
		if p.Expires.IsZero() {
			msg += " (was: never)"
		} else {
			msg += " (was " + expiry.TokenTime(p.Expires) + ")"
		}
	}
	return msg
}

// record keeps the check and expiry of a token that was just saved, as
// Test would, so the host's row shows them at once.
func (tc *tokenCheck) record(a *Admin, saved hosts.Host) {
	if tc.change.Unchecked {
		return
	}
	if saved.Credential != 0 {
		a.Hosts.RecordCredentialCheck(saved.Credential, tc.res)
	} else {
		a.Hosts.RecordCheck(saved.ID, tc.res)
	}
	if tc.expiry != nil {
		a.Hosts.RecordTokenExpiry(saved, *tc.expiry)
	}
}
