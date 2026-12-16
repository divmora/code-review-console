package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/hosts"
)

// fakeGitLab answers /user and /personal_access_tokens/self per token:
// user, expiry date ("" = never) and scopes; a token it doesn't know is
// rejected, and "glpat-down" gets a 503.
func fakeGitLab(t *testing.T, tokens map[string][3]string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("PRIVATE-TOKEN")
		if tok == "glpat-down" {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		v, ok := tokens[tok]
		if !ok {
			http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v4/user":
			_, _ = io.WriteString(w, `{"username":"`+v[0]+`"}`)
		case "/api/v4/personal_access_tokens/self":
			exp := "null"
			if v[1] != "" {
				exp = `"` + v[1] + `"`
			}
			scopes := `"` + strings.Join(strings.Split(v[2], ","), `","`) + `"`
			_, _ = io.WriteString(w, `{"expires_at":`+exp+`,"scopes":[`+scopes+`]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// TestNewTokenCheckedBeforeSave: a save with a new token checks it with
// the code host first; a rejected token, one without the api scope, or
// one the host couldn't be asked about is not saved (unless saved
// anyway), and another user or an earlier end needs a confirmation
// (issue #213).
func TestNewTokenCheckedBeforeSave(t *testing.T) {
	far := time.Now().AddDate(1, 0, 0).Format("2006-01-02")
	later := time.Now().AddDate(1, 6, 0).Format("2006-01-02")
	soon := time.Now().AddDate(0, 0, 5).Format("2006-01-02")
	gl := fakeGitLab(t, map[string][3]string{
		"glpat-old":   {"review-bot", far, "api"},
		"glpat-new":   {"review-bot", later, "api"},
		"glpat-other": {"someone", later, "api"},
		"glpat-early": {"review-bot", soon, "api"},
		"glpat-read":  {"review-bot", later, "read_api,read_repository"},
	})
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}})
	e.idp.as(map[string]any{"sub": "u1", "email": "alice@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)

	// A new host with a bad token isn't added.
	if code, body := e.do(t, "POST", "/admin/api/hosts", csrf, map[string]any{"platform": "gitlab", "base_url": gl.URL, "token": "glpat-typo"}); code != http.StatusBadRequest ||
		!bytes.Contains(body, []byte(`"code":"token_rejected"`)) {
		t.Fatalf("bad token on a new host: %d %s", code, body)
	}
	if len(e.adm.Hosts.All()) != 0 {
		t.Fatal("a host with a rejected token was added")
	}
	code, body := e.do(t, "POST", "/admin/api/hosts", csrf, map[string]any{"platform": "gitlab", "base_url": gl.URL, "token": "glpat-old"})
	if code != http.StatusCreated || !bytes.Contains(body, []byte(`"check":{"ok":true,"summary":"OK as @review-bot"`)) || !bytes.Contains(body, []byte(`"change":{"user":"review-bot"`)) {
		t.Fatalf("create: %d %s", code, body)
	}
	var hv struct{ ID int64 }
	_ = json.Unmarshal(body, &hv)
	put := func(body map[string]any) (int, string) {
		body["enabled"] = true
		code, b := e.do(t, "PUT", fmt.Sprintf("/admin/api/hosts/%d", hv.ID), csrf, body)
		return code, string(b)
	}
	token := func() string {
		h, _ := e.adm.Hosts.Get(hv.ID)
		return h.Token
	}

	// Rejected, or without the api scope: not saved, the old token stays.
	if code, body := put(map[string]any{"token": "glpat-revoked"}); code != http.StatusBadRequest || !strings.Contains(body, "rejected the new token") || !strings.Contains(body, "current token is kept") {
		t.Errorf("revoked: %d %s", code, body)
	}
	if code, body := put(map[string]any{"token": "glpat-read"}); code != http.StatusBadRequest || !strings.Contains(body, `"code":"missing_scope"`) || !strings.Contains(body, "it has: read_api, read_repository") {
		t.Errorf("missing scope: %d %s", code, body)
	}
	if token() != "glpat-old" {
		t.Fatalf("a refused token replaced the old one: %q", token())
	}

	// The code host can't be asked: refused unless saved anyway.
	if code, body := put(map[string]any{"token": "glpat-down"}); code != http.StatusConflict || !strings.Contains(body, `"code":"unreachable"`) {
		t.Errorf("unreachable: %d %s", code, body)
	}
	if token() != "glpat-old" {
		t.Fatal("an unchecked token was saved without Save anyway")
	}

	// Another user, or an earlier end: confirm first.
	if code, body := put(map[string]any{"token": "glpat-other"}); code != http.StatusConflict || !strings.Contains(body, `"code":"confirm"`) ||
		!strings.Contains(body, "belongs to @someone, not @review-bot") {
		t.Errorf("other user: %d %s", code, body)
	}
	if code, body := put(map[string]any{"token": "glpat-early"}); code != http.StatusConflict || !strings.Contains(body, "earlier than the current one") || !strings.Contains(body, "ends in 5 days") {
		t.Errorf("earlier end: %d %s", code, body)
	}
	if token() != "glpat-old" {
		t.Fatal("a token that needed a confirmation was saved without one")
	}

	// A good token: saved, and the answer says what changed.
	code, b := put(map[string]any{"token": "glpat-new"})
	if code != http.StatusOK || token() != "glpat-new" || !strings.Contains(b, `"message":"connected as @review-bot; the token now ends `) || !strings.Contains(b, "(was ") {
		t.Fatalf("good token: %d %s", code, b)
	}
	// Edits without a new token aren't checked.
	if code, body := put(map[string]any{"name": "Renamed"}); code != http.StatusOK || strings.Contains(body, `"change"`) {
		t.Errorf("no new token: %d %s", code, body)
	}
	// Confirmed: saved, and the change names the old user.
	if code, body := put(map[string]any{"token": "glpat-other", "confirm": true}); code != http.StatusOK || token() != "glpat-other" || !strings.Contains(body, "(was @review-bot)") {
		t.Errorf("confirmed: %d %s", code, body)
	}
	// Saved anyway: kept, marked unchecked.
	if code, body := put(map[string]any{"token": "glpat-down", "save_anyway": true}); code != http.StatusOK || token() != "glpat-down" || !strings.Contains(body, `"unchecked":true`) {
		t.Errorf("save anyway: %d %s", code, body)
	}
	// A rejected token isn't saved even with both.
	if code, _ := put(map[string]any{"token": "glpat-revoked", "save_anyway": true, "confirm": true}); code != http.StatusBadRequest || token() != "glpat-down" {
		t.Errorf("rejected with save_anyway: %d", code)
	}

	// Credentials by group: the same check.
	cp := fmt.Sprintf("/admin/api/hosts/%d/credentials", hv.ID)
	if code, body := e.do(t, "POST", cp, csrf, map[string]any{"pattern": "acme", "token": "glpat-revoked"}); code != http.StatusBadRequest || !bytes.Contains(body, []byte("token_rejected")) {
		t.Errorf("credential, rejected: %d %s", code, body)
	}
	code, body = e.do(t, "POST", cp, csrf, map[string]any{"pattern": "acme", "token": "glpat-new"})
	if code != http.StatusCreated || !bytes.Contains(body, []byte(`"change":{"user":"review-bot"`)) {
		t.Fatalf("credential: %d %s", code, body)
	}
	var cv struct{ ID int64 }
	_ = json.Unmarshal(body, &cv)
	if code, body := e.do(t, "PUT", fmt.Sprintf("/admin/api/credentials/%d", cv.ID), csrf, map[string]any{"pattern": "acme", "enabled": true, "token": "glpat-other"}); code != http.StatusConflict ||
		!bytes.Contains(body, []byte("not @review-bot")) {
		t.Errorf("credential, other user: %d %s", code, body)
	}
	if c, _ := e.adm.Hosts.Credential(cv.ID); c.Token != "glpat-new" {
		t.Errorf("credential token replaced: %q", c.Token)
	}
}

// TestNewHostSecret: which saves bring a token to check first.
func TestNewHostSecret(t *testing.T) {
	gl := hosts.Host{Platform: hosts.GitLab, Secrets: hosts.Secrets{Token: "a"}}
	bbAPI := hosts.Host{Platform: hosts.Bitbucket, Settings: hosts.Settings{Email: "a@x"}, Secrets: hosts.Secrets{APIToken: "k"}}
	changed := func(h hosts.Host, f func(*hosts.Host)) hosts.Host { f(&h); return h }
	for name, c := range map[string]struct {
		old  *hosts.Host
		h    hosts.Host
		want bool
	}{
		"new host":            {nil, gl, true},
		"same token":          {&gl, gl, false},
		"new token":           {&gl, changed(gl, func(h *hosts.Host) { h.Token = "b" }), true},
		"token removed":       {&gl, changed(gl, func(h *hosts.Host) { h.Token = "" }), false},
		"github app key":      {nil, hosts.Host{Platform: hosts.GitHub, Settings: hosts.Settings{AppID: 1}, Secrets: hosts.Secrets{AppPrivateKey: "pem"}}, false},
		"bitbucket api token": {nil, bbAPI, true},
		"bitbucket email":     {&bbAPI, changed(bbAPI, func(h *hosts.Host) { h.Email = "b@x" }), true},
		"bitbucket access":    {nil, hosts.Host{Platform: hosts.Bitbucket, Secrets: hosts.Secrets{Token: "t"}}, false},
	} {
		if got := newHostSecret(c.old, c.h); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
