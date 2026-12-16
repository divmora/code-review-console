package hosts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/divmora/code-review-console/internal/ee/license"
	"github.com/divmora/code-review-console/internal/httpx"
)

// TokenExpiry is what the console knows about when a host's token stops
// working. It is looked up when a host is saved or tested, at start and
// once a day, and kept in memory (each replica checks for itself).
type TokenExpiry struct {
	// Expires is when the token stops working; zero with Known means it
	// never expires.
	Expires time.Time `json:"expires,omitzero"`
	// Known is false when the code host doesn't say (a GitHub App, a
	// Bitbucket token, or an older GitLab).
	Known   bool      `json:"known"`
	Checked time.Time `json:"checked,omitzero"`
	// Error is why the last lookup failed ("" = it worked).
	Error string `json:"error,omitempty"`
	// Scopes are the token's scopes, when the code host says (GitLab);
	// nil when it doesn't.
	Scopes []string `json:"scopes,omitempty"`
	// Created is when the token was created, when the code host says
	// (GitLab): a renewed token lasts as long by default.
	Created time.Time `json:"created,omitzero"`
}

// expiryClient bounds lookups; tests replace it.
var expiryClient = httpx.Client(10*time.Second, false)

// LookupTokenExpiry asks the code host when h's token expires:
//   - GitLab: GET /api/v4/personal_access_tokens/self (personal, group
//     and project access tokens), field expires_at.
//   - GitHub (a token, not an App): the github-authentication-token-
//     expiration header GitHub sends with responses to expiring tokens.
//
// A GitHub App mints short-lived tokens itself, and Bitbucket doesn't
// report expiry, so those are not Known.
func LookupTokenExpiry(ctx context.Context, h Host) TokenExpiry {
	out := TokenExpiry{Checked: time.Now()}
	switch {
	case h.Platform == GitLab && h.Token != "":
		exp, known, scopes, created, err := gitlabExpiry(ctx, h)
		out.Expires, out.Known, out.Scopes, out.Created = exp, known, scopes, created
		if err != nil {
			out.Error = err.Error()
		}
	case h.Platform == GitHub && h.Token != "" && h.AppID == 0:
		exp, err := githubExpiry(ctx, h)
		out.Expires, out.Known = exp, err == nil
		if err != nil {
			out.Error = err.Error()
		}
	}
	return out
}

func gitlabExpiry(ctx context.Context, h Host) (time.Time, bool, []string, time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(h.BaseURL, "/")+"/api/v4/personal_access_tokens/self", nil)
	if err != nil {
		return time.Time{}, false, nil, time.Time{}, err
	}
	req.Header.Set("PRIVATE-TOKEN", h.Token)
	c := expiryClient
	if h.SkipTLSVerify {
		c = httpx.Client(expiryClient.Timeout, true)
	}
	resp, err := c.Do(req)
	if err != nil {
		return time.Time{}, false, nil, time.Time{}, fmt.Errorf("token expiry: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return time.Time{}, false, nil, time.Time{}, nil // older GitLab: not reported
	case http.StatusUnauthorized:
		return time.Time{}, false, nil, time.Time{}, fmt.Errorf("GitLab rejected the token (expired or revoked)")
	default:
		return time.Time{}, false, nil, time.Time{}, fmt.Errorf("token expiry: GitLab answered HTTP %d", resp.StatusCode)
	}
	var body struct {
		ExpiresAt *string    `json:"expires_at"`
		Scopes    []string   `json:"scopes"`
		CreatedAt *time.Time `json:"created_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return time.Time{}, false, nil, time.Time{}, fmt.Errorf("token expiry: %w", err)
	}
	var created time.Time
	if body.CreatedAt != nil {
		created = *body.CreatedAt
	}
	if body.ExpiresAt == nil || *body.ExpiresAt == "" {
		return time.Time{}, true, body.Scopes, created, nil // never expires
	}
	// A date: GitLab stops accepting the token at 00:00 UTC on it (issue
	// #132), not at the end of that day.
	d, err := time.Parse("2006-01-02", *body.ExpiresAt)
	if err != nil {
		return time.Time{}, false, nil, time.Time{}, fmt.Errorf("token expiry: %q: %w", *body.ExpiresAt, err)
	}
	return d, true, body.Scopes, created, nil
}

func githubExpiry(ctx context.Context, h Host) (time.Time, error) {
	base := strings.TrimRight(h.BaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/user", nil)
	if err != nil {
		return time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+h.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := expiryClient.Do(req)
	if err != nil {
		return time.Time{}, fmt.Errorf("token expiry: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return time.Time{}, fmt.Errorf("GitHub rejected the token (expired or revoked)")
	}
	if resp.StatusCode != http.StatusOK {
		return time.Time{}, fmt.Errorf("token expiry: GitHub answered HTTP %d", resp.StatusCode)
	}
	v := resp.Header.Get("Github-Authentication-Token-Expiration")
	if v == "" {
		return time.Time{}, nil // a token without an expiry
	}
	for _, layout := range []string{"2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700", time.RFC3339} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("token expiry: unreadable %q", v)
}

// CheckTokenExpiry looks up h's token expiry and remembers it.
func (r *Registry) CheckTokenExpiry(ctx context.Context, h Host) TokenExpiry {
	e := LookupTokenExpiry(ctx, h)
	r.RecordTokenExpiry(h, e)
	return e
}

// RecordTokenExpiry remembers e as what is known about h's token (the
// host's own, or its credential's).
func (r *Registry) RecordTokenExpiry(h Host, e TokenExpiry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h.Credential != 0 {
		if r.credExpiry == nil {
			r.credExpiry = map[int64]TokenExpiry{}
		}
		r.credExpiry[h.Credential] = e
		return
	}
	if r.expiry == nil {
		r.expiry = map[int64]TokenExpiry{}
	}
	r.expiry[h.ID] = e
}

// RefreshTokenExpiry checks every enabled host and its active credentials.
func (r *Registry) RefreshTokenExpiry(ctx context.Context) {
	for _, h := range r.Enabled("") {
		if h.Token != "" || h.APIToken != "" {
			r.CheckTokenExpiry(ctx, h)
		}
		for _, c := range r.ActiveCredentials(h) {
			r.CheckTokenExpiry(ctx, h.WithCredential(c))
		}
	}
}

// ActiveCredentials are h's credentials in use: enabled, with the hosts
// license feature.
func (r *Registry) ActiveCredentials(h Host) []Credential {
	if !r.Lic.Has(license.Hosts) {
		return nil
	}
	var out []Credential
	for _, c := range r.Credentials(h.ID) {
		if c.Enabled {
			out = append(out, c)
		}
	}
	return out
}

// CredentialExpiryOf returns what is known about credential id's token.
func (r *Registry) CredentialExpiryOf(id int64) (TokenExpiry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.credExpiry[id]
	return e, ok
}

// RecordCredentialCheck remembers the latest check of credential id.
func (r *Registry) RecordCredentialCheck(id int64, c Check) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.credChecks == nil {
		r.credChecks = map[int64]Check{}
	}
	r.credChecks[id] = c
}

// CredentialCheckOf returns the latest check of credential id.
func (r *Registry) CredentialCheckOf(id int64) (Check, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.credChecks[id]
	return c, ok
}

// TokenExpiryOf returns what is known about host id's token.
func (r *Registry) TokenExpiryOf(id int64) (TokenExpiry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.expiry[id]
	return e, ok
}

// Check is the result of the last Test of a host's credentials.
type Check struct {
	OK bool `json:"ok"`
	// Summary is a few words for the table ("Token rejected (401)");
	// Message the full result or error.
	Summary string    `json:"summary"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
	// User is who the token belongs to, when the check got that far.
	User string `json:"user,omitempty"`
	// Source says what ran the check: "test" (the Test button) or
	// "startup" (the identity lookup at start and after host changes).
	Source string `json:"source,omitempty"`
}

// RecordCheck remembers the latest check of host id's credentials.
func (r *Registry) RecordCheck(id int64, c Check) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.checks == nil {
		r.checks = map[int64]Check{}
	}
	r.checks[id] = c
}

// CheckOf returns the latest check of host id's credentials.
func (r *Registry) CheckOf(id int64) (Check, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.checks[id]
	return c, ok
}

// Summarize turns a failed check's error into a few words an admin can act
// on; the full error stays in the message.
func Summarize(err error) string {
	m := strings.ToLower(err.Error())
	switch {
	case strings.Contains(m, "no such host"):
		return "Can't find the host (DNS)"
	case strings.Contains(m, "connection refused"), strings.Contains(m, "no route to host"), strings.Contains(m, "network is unreachable"):
		return "Can't reach the host"
	case strings.Contains(m, "timeout"), strings.Contains(m, "deadline exceeded"):
		return "The host didn't answer in time"
	case strings.Contains(m, "x509"), strings.Contains(m, "certificate"), strings.Contains(m, "tls"):
		return "TLS certificate problem"
	case strings.Contains(m, "401"), strings.Contains(m, "unauthorized"), strings.Contains(m, "bad credentials"):
		return "Token rejected (401)"
	case strings.Contains(m, "403"), strings.Contains(m, "forbidden"):
		return "Token lacks access (403)"
	case strings.Contains(m, "404"), strings.Contains(m, "not found"):
		return "Not found (404): check the URL"
	}
	return "Check failed"
}
