package admin

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/hosts"
)

// addHost configures a code host for tests that add repositories, rules
// or learnings (they are refused on hosts that aren't configured).
func (e *env) addHost(t *testing.T, platform, baseURL string, enabled bool) hosts.Host {
	t.Helper()
	h, err := e.adm.Hosts.Save(context.Background(), hosts.Host{Platform: platform, BaseURL: baseURL, Enabled: enabled, Secrets: hosts.Secrets{Token: "t"}}, "a@x")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestTargets: Add repository, Add rule and Add learning take the
// platform and host from the configured code hosts, Bitbucket included,
// and refuse a host the console has no code host for (issue #182).
func TestTargets(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"admin@example.com"}})
	e.idp.as(map[string]any{"sub": "admin@example.com", "email": "admin@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)
	post := func(path string, body map[string]any) (int, string) {
		code, b := e.do(t, "POST", path, csrf, body)
		return code, string(b)
	}

	// Nothing configured yet: refused, naming what to do.
	if code, body := post("/admin/api/repos", map[string]any{"platform": "bitbucket", "path": "ws/repo"}); code != http.StatusBadRequest || !strings.Contains(body, "no Bitbucket code host is configured") {
		t.Errorf("no host: %d %s", code, body)
	}

	e.addHost(t, hosts.Bitbucket, "", true)
	e.addHost(t, hosts.GitLab, "https://gitlab.one.example", true)
	e.addHost(t, hosts.GitLab, "https://gitlab.two.example", false) // disabled still counts

	// Bitbucket: the only host is the default; workspace/repo only.
	code, body := post("/admin/api/repos", map[string]any{"platform": "bitbucket", "path": "ws/repo"})
	if code != http.StatusCreated || !strings.Contains(body, `"host":"bitbucket.org"`) {
		t.Errorf("bitbucket repo: %d %s", code, body)
	}
	if code, body := post("/admin/api/repos", map[string]any{"platform": "bitbucket", "path": "ws/sub/repo"}); code != http.StatusBadRequest || !strings.Contains(body, "workspace/repo") {
		t.Errorf("bitbucket path: %d %s", code, body)
	}
	if code, body := post("/admin/api/rules", map[string]any{"platform": "bitbucket", "host": "bitbucket.org", "pattern": "ws", "enabled": true}); code != http.StatusCreated {
		t.Errorf("bitbucket rule: %d %s", code, body)
	}

	// Several GitLab hosts: one must be picked, and it must be one of them.
	if code, body := post("/admin/api/repos", map[string]any{"platform": "gitlab", "path": "g/p"}); code != http.StatusBadRequest || !strings.Contains(body, "pick a host") {
		t.Errorf("ambiguous: %d %s", code, body)
	}
	for path, extra := range map[string][2]string{"/admin/api/repos": {"path", "g/p"}, "/admin/api/rules": {"pattern", "g"}, "/admin/api/learnings": {"text", "x"}} {
		code, body := post(path, map[string]any{"platform": "gitlab", "host": "gitlab.com", extra[0]: extra[1]})
		if code != http.StatusBadRequest || !strings.Contains(body, "gitlab.com is not a configured GitLab code host (gitlab.one.example, gitlab.two.example)") {
			t.Errorf("%s unconfigured host: %d %s", path, code, body)
		}
	}
	if code, body := post("/admin/api/repos", map[string]any{"platform": "gitlab", "host": "GitLab.Two.Example", "path": "g/p"}); code != http.StatusCreated || !strings.Contains(body, `"host":"gitlab.two.example"`) {
		t.Errorf("disabled host: %d %s", code, body)
	}
	if code, body := post("/admin/api/repos", map[string]any{"platform": "svn", "host": "x", "path": "g/p"}); code != http.StatusBadRequest || !strings.Contains(body, "github, gitlab or bitbucket") {
		t.Errorf("platform: %d %s", code, body)
	}

	// The hosts list carries what the pickers need.
	if _, b := e.do(t, "GET", "/admin/api/hosts", "", nil); !bytes.Contains(b, []byte(`"host":"bitbucket.org"`)) {
		t.Errorf("hosts: %s", b)
	}
}
