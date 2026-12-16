package hosts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRenewalValidate(t *testing.T) {
	for _, c := range []struct {
		r        Renewal
		platform string
		bad      string
	}{
		{Renewal{Auto: true}, GitLab, ""},
		{Renewal{Auto: true, DaysBefore: 7, LifetimeDays: 30}, GitLab, ""},
		{Renewal{Auto: true}, GitHub, "GitLab tokens only"},
		{Renewal{}, GitHub, ""},
		{Renewal{DaysBefore: 91}, GitLab, "1 to 90"},
		{Renewal{LifetimeDays: 10}, GitLab, "longer than the 14 days"},
		{Renewal{LifetimeDays: 4000}, GitLab, "1 to 3650"},
	} {
		err := c.r.Validate(c.platform)
		if (c.bad == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.bad)) {
			t.Errorf("%+v on %s: %v, want %q", c.r, c.platform, err, c.bad)
		}
	}
	h := Host{Platform: GitHub, Settings: Settings{Renew: Renewal{Auto: true}}}
	if h.Validate() == nil {
		t.Error("a GitHub host with renewal on was accepted")
	}
}

func TestNewEndDate(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	day := func(d time.Time) string { return d.Format("2006-01-02") }
	// As long as the current token lasted: created 1 Oct, ends 30 Dec (90 days).
	e := TokenExpiry{Known: true, Created: time.Date(2026, 10, 1, 9, 30, 0, 0, time.UTC), Expires: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)}
	if got := day(NewEndDate(now, e, Renewal{})); got != "2027-03-16" {
		t.Errorf("same lifetime: %s", got)
	}
	if got := day(NewEndDate(now, e, Renewal{LifetimeDays: 30})); got != "2027-01-15" {
		t.Errorf("configured lifetime: %s", got)
	}
	if got := day(NewEndDate(now, TokenExpiry{Known: true}, Renewal{})); got != "2027-03-16" {
		t.Errorf("unknown lifetime: %s", got)
	}
	// A one-week token (GitLab's default) would be renewed again at once.
	short := TokenExpiry{Known: true, Created: now.AddDate(0, 0, -6), Expires: now.AddDate(0, 0, 1)}
	if got := day(NewEndDate(now, short, Renewal{})); got != "2027-01-29" {
		t.Errorf("short lifetime: %s", got)
	}
}

func TestRotateErrors(t *testing.T) {
	status := http.StatusOK
	body := `{"token":"glpat-new","expires_at":"2027-03-16"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v4/personal_access_tokens/self/rotate" || r.Header.Get("PRIVATE-TOKEN") != "glpat-old" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	h := Host{Platform: GitLab, BaseURL: srv.URL, Secrets: Secrets{Token: "glpat-old"}}
	ctx := context.Background()
	tok, end, err := Rotate(ctx, h, time.Date(2027, 3, 16, 0, 0, 0, 0, time.UTC))
	if err != nil || tok != "glpat-new" || end.Format("2006-01-02") != "2027-03-16" {
		t.Fatalf("rotate: %q %v %v", tok, end, err)
	}
	for _, c := range []struct {
		status int
		body   string
		safe   bool
		msg    string
	}{
		{400, `{"message":"Expiration date must be before 2027-01-01"}`, true, "must be before 2027-01-01"},
		{401, `{"message":"401 Unauthorized"}`, false, "expired or was revoked"},
		{403, `{"message":"403 Forbidden"}`, true, "self_rotate"},
		{405, ``, true, "16.10"},
		{502, `bad gateway`, false, "HTTP 502"},
		{200, `{}`, false, "without a new token"},
	} {
		status, body = c.status, c.body
		_, _, err := Rotate(ctx, h, time.Now())
		var re *RotateError
		if !errors.As(err, &re) || re.Safe != c.safe || !strings.Contains(re.Msg, c.msg) {
			t.Errorf("%d: %v (safe %v), want safe %v and %q", c.status, err, re != nil && re.Safe, c.safe, c.msg)
		}
	}
	// No connection at all: GitLab never saw it.
	_, _, err = Rotate(ctx, Host{Platform: GitLab, BaseURL: "http://127.0.0.1:1", Secrets: Secrets{Token: "x"}}, time.Now())
	var re *RotateError
	if !errors.As(err, &re) || !re.Safe {
		t.Errorf("refused connection: %v", err)
	}
}

func TestTokenKeyAndCredentialRenew(t *testing.T) {
	h := Host{ID: 3, Platform: GitLab, Settings: Settings{Renew: Renewal{Auto: true}}}
	if TokenKey(h) != "host:3" {
		t.Error(TokenKey(h))
	}
	c := h.WithCredential(Credential{ID: 9, CredentialSecrets: CredentialSecrets{Token: "t"}})
	if TokenKey(c) != "credential:9" || c.Renew.Auto {
		t.Errorf("credential: %s, renew %+v (the host's must not apply)", TokenKey(c), c.Renew)
	}
	if Fingerprint("a") == Fingerprint("b") || strings.Contains(Fingerprint("glpat-x"), "glpat") {
		t.Error("fingerprint")
	}
}
