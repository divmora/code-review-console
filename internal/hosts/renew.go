package hosts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/divmora/code-review-console/internal/httpx"
	"github.com/divmora/code-review-console/internal/store"
)

// Renewal is a GitLab token's automatic renewal (issue #214): some days
// before its end date the console rotates it with
// POST /api/v4/personal_access_tokens/self/rotate and saves the new one.
// Off by default; set per host and per credential.
type Renewal struct {
	Auto bool `json:"auto,omitempty" yaml:"auto,omitempty"`
	// DaysBefore is how many days before the end date to renew (0: 14).
	DaysBefore int `json:"days_before,omitempty" yaml:"days_before,omitempty"`
	// LifetimeDays is how long a new token lasts (0: as long as the
	// current one did, see NewEndDate).
	LifetimeDays int `json:"lifetime_days,omitempty" yaml:"lifetime_days,omitempty"`
}

// DefaultRenewDaysBefore is when renewal starts without DaysBefore: the
// same two weeks the expiry warning starts at.
const DefaultRenewDaysBefore = 14

// Before is how many days before the end date the token is renewed.
func (r Renewal) Before() int {
	if r.DaysBefore > 0 {
		return r.DaysBefore
	}
	return DefaultRenewDaysBefore
}

// Validate checks the renewal settings of a host or credential on platform.
func (r Renewal) Validate(platform string) error {
	if r.Auto && platform != GitLab {
		return errors.New("automatic token renewal is for GitLab tokens only")
	}
	if r.DaysBefore < 0 || r.DaysBefore > 90 {
		return errors.New("renew: days before the end date must be 1 to 90")
	}
	if r.LifetimeDays < 0 || r.LifetimeDays > 3650 {
		return errors.New("renew: a new token's lifetime must be 1 to 3650 days")
	}
	if r.LifetimeDays > 0 && r.LifetimeDays <= r.Before() {
		return fmt.Errorf("renew: a new token must last longer than the %d days before its end date it is renewed at", r.Before())
	}
	return nil
}

// TokenKey names the token h acts with: "host:<id>" for the host's own,
// "credential:<id>" for a credential's. Token renewals are kept by it.
func TokenKey(h Host) string {
	if h.Credential != 0 {
		return "credential:" + strconv.FormatInt(h.Credential, 10)
	}
	return "host:" + strconv.FormatInt(h.ID, 10)
}

// Fingerprint identifies a token without revealing it (a truncated
// SHA-256), so a failed renewal can block exactly that token.
func Fingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:12])
}

// RotateScopes are the scopes that let a GitLab token rotate itself.
var RotateScopes = []string{"api", "self_rotate"}

// RenewBlocker says why h's token can't renew itself ("" when it can, as
// far as the console knows): not GitLab, no token, a config-file host, or
// a token without the api or self_rotate scope.
func (r *Registry) RenewBlocker(h Host) string {
	switch {
	case h.Platform != GitLab:
		return "only GitLab tokens can be renewed automatically"
	case h.Token == "":
		return "no token to renew"
	case r.Mode() != "database" || r.st == nil || r.box == nil:
		return "this host comes from the config file: the console can't write a new token back there"
	}
	e, ok := r.expiryOf(h)
	if ok && e.Scopes != nil && !slices.ContainsFunc(e.Scopes, func(s string) bool { return slices.Contains(RotateScopes, s) }) {
		return "this token can't renew itself: it needs the api or self_rotate scope (it has " + strings.Join(e.Scopes, ", ") + ")"
	}
	if ok && e.Known && e.Expires.IsZero() {
		return "this token has no end date"
	}
	return ""
}

// expiryOf is what is known about the expiry of the token h acts with.
func (r *Registry) expiryOf(h Host) (TokenExpiry, bool) {
	if h.Credential != 0 {
		return r.CredentialExpiryOf(h.Credential)
	}
	return r.TokenExpiryOf(h.ID)
}

// ExpiryOf is what is known about the expiry of the token h acts with
// (its credential's, or the host's own).
func (r *Registry) ExpiryOf(h Host) (TokenExpiry, bool) { return r.expiryOf(h) }

// NewEndDate is the end date to ask for when renewing a token: the
// configured lifetime, else as long as the current token lasted (from its
// creation to its end date), else 90 days. A lifetime that would renew
// the new token at once again gets 30 days more than the renewal window.
func NewEndDate(now time.Time, e TokenExpiry, r Renewal) time.Time {
	days := r.LifetimeDays
	if days == 0 {
		days = 90
		if !e.Created.IsZero() && !e.Expires.IsZero() {
			d := e.Expires.Sub(dayOf(e.Created))
			days = int((d + 12*time.Hour) / (24 * time.Hour))
		}
		if days <= r.Before() {
			days = r.Before() + 30
		}
	}
	return dayOf(now).AddDate(0, 0, days)
}

func dayOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// RotateError is a failed rotation. Safe is true when GitLab certainly did
// not rotate the token (it answered with a refusal, or the connection was
// never made): the old token still works and a later try may use it.
// Otherwise the old token may be revoked, and it must never be rotated
// again (GitLab's reuse detection would revoke the new one too).
type RotateError struct {
	Safe   bool
	Status int
	Msg    string
}

func (e *RotateError) Error() string { return e.Msg }

// rotateClient bounds rotations; tests replace it.
var rotateClient = expiryClient

// Rotate asks GitLab for a new token in place of h's, ending on expires
// (GitLab revokes the old one). It returns the new token and its end date.
func Rotate(ctx context.Context, h Host, expires time.Time) (string, time.Time, error) {
	body, _ := json.Marshal(map[string]string{"expires_at": expires.UTC().Format("2006-01-02")})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(h.BaseURL, "/")+"/api/v4/personal_access_tokens/self/rotate", strings.NewReader(string(body)))
	if err != nil {
		return "", time.Time{}, &RotateError{Safe: true, Msg: err.Error()}
	}
	req.Header.Set("PRIVATE-TOKEN", h.Token)
	req.Header.Set("Content-Type", "application/json")
	c := rotateClient
	if h.SkipTLSVerify {
		c = httpx.Client(c.Timeout, true)
	}
	resp, err := c.Do(req)
	if err != nil {
		// Only a connection that was never made is certainly not a
		// rotation: after the request went out, GitLab may have rotated.
		var op *net.OpError
		safe := errors.As(err, &op) && op.Op == "dial"
		return "", time.Time{}, &RotateError{Safe: safe, Msg: "rotate: " + err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", time.Time{}, rotateRefused(resp.StatusCode, raw)
	}
	var out struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
		// GitLab said 200: the old token is revoked, but no new one came.
		return "", time.Time{}, &RotateError{Status: resp.StatusCode, Msg: "rotate: GitLab answered without a new token"}
	}
	end, err := time.Parse("2006-01-02", out.ExpiresAt)
	if err != nil {
		end = time.Time{} // keep the token; the next expiry lookup finds the date
	}
	return out.Token, end, nil
}

// rotateRefused explains a refused rotation, with GitLab's own message.
func rotateRefused(status int, raw []byte) error {
	msg := gitlabMessage(raw)
	e := &RotateError{Status: status, Safe: status < 500}
	switch status {
	case http.StatusBadRequest:
		e.Msg = "GitLab refused the renewal (400)"
		if msg != "" {
			e.Msg += ": " + msg
		}
		e.Msg += ". If it is about the date, the new end date may be past the instance's maximum token lifetime: set a shorter lifetime"
	case http.StatusUnauthorized:
		// Expired or revoked already: rotating it again would count as
		// reuse, so it is not safe to try again.
		e.Safe = false
		e.Msg = "GitLab rejected the token (401): it has expired or was revoked. Create a new token and paste it into the host"
	case http.StatusForbidden:
		e.Msg = "GitLab doesn't let this token rotate itself (403): it needs the api or self_rotate scope"
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		e.Msg = fmt.Sprintf("this GitLab can't rotate the token through the API (%d): it needs a personal, group or project access token on GitLab 16.10 or later", status)
	default:
		e.Msg = fmt.Sprintf("GitLab answered HTTP %d to the renewal", status)
		if msg != "" {
			e.Msg += ": " + msg
		}
	}
	return e
}

// gitlabMessage is the "message" or "error" of a GitLab error body.
func gitlabMessage(raw []byte) string {
	var b struct {
		Message any    `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return ""
	}
	var m string
	switch v := b.Message.(type) {
	case string:
		m = v
	case nil:
	default:
		js, _ := json.Marshal(v)
		m = string(js)
	}
	if m == "" {
		m = b.Error
	}
	if len(m) > 300 {
		m = m[:300]
	}
	return m
}

// RenewedToken seals h's secrets with newToken in place of its token, for
// store.SaveRenewedToken (the caller fills in the renewal and audit).
func (r *Registry) RenewedToken(h Host, newToken string) (store.RenewedToken, error) {
	if r.box == nil {
		return store.RenewedToken{}, errors.New("no secret key")
	}
	var pt []byte
	var err error
	out := store.RenewedToken{HostID: h.ID, CredentialID: h.Credential}
	if h.Credential != 0 {
		c, ok := r.Credential(h.Credential)
		if !ok {
			return out, store.ErrNotFound
		}
		s := c.CredentialSecrets
		s.Token = newToken
		pt, err = json.Marshal(s)
	} else {
		cur, ok := r.Get(h.ID)
		if !ok {
			return out, store.ErrNotFound
		}
		s := cur.Secrets
		s.Token = newToken
		pt, err = json.Marshal(s)
	}
	if err != nil {
		return out, err
	}
	out.Secrets, err = r.box.Seal(pt)
	return out, err
}

// SaveRenewed stores a renewed token (see RenewedToken) and reloads.
func (r *Registry) SaveRenewed(ctx context.Context, t store.RenewedToken) error {
	if r.st == nil {
		return errors.New("no database")
	}
	if err := r.st.SaveRenewedToken(ctx, t); err != nil {
		return err
	}
	if err := r.Load(ctx); err != nil {
		return err
	}
	if r.OnChange != nil {
		r.OnChange()
	}
	return nil
}
