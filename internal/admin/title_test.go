package admin

import (
	"bytes"
	"context"
	"strconv"
	"testing"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/execsettings"
)

// TestTitleSettings: title settings on a repository, a rule and in the
// repository defaults need code-review-bot 0.28.0 on the Executor (issue #266).
func TestTitleSettings(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}})
	e.idp.as(map[string]any{"sub": "u1", "email": "alice@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)
	repo, _ := e.st.CreateRepo(context.Background(), "gitlab", "g.example", "team/app", "enabled", "a@x")
	path := "/admin/api/repos/" + strconv.FormatInt(repo.ID, 10)
	at := func(tag string) {
		e.adm.Executor = execsettings.New(config.Executor{Type: "docker", Docker: config.DockerExecutor{Image: "ghcr.io/divmora/code-review-bot:" + tag}}, e.st)
	}
	title := map[string]any{"mode": "apply", "base_branches": []string{"!staging"}, "ticket_from_branch": true}
	put := func(settings map[string]any) (int, []byte) {
		return e.do(t, "PUT", path, csrf, map[string]any{"mode": "enabled", "settings": settings})
	}
	tune := map[string]any{"workers": 4, "queue_size": 100, "job_timeout": "20m", "debounce": "30s", "history": 200,
		"engine": map[string]any{"defaults": map[string]any{"title": title}}}
	old := []byte("title settings need code-review-bot 0.28.0")

	at("0.27.4")
	for _, s := range []map[string]any{{"title": title}, {"auto_title_instructions": "Use English."}} {
		if code, body := put(s); code != 400 || !bytes.Contains(body, old) {
			t.Errorf("%v on 0.27.4: %d %s", s, code, body)
		}
	}
	if code, body := e.do(t, "PUT", "/admin/api/tuning", csrf, tune); code != 400 || !bytes.Contains(body, old) {
		t.Errorf("defaults on 0.27.4: %d %s", code, body)
	}

	at("0.28.0")
	if code, body := put(map[string]any{"title": title, "auto_title_instructions": "Use English."}); code != 200 ||
		!bytes.Contains(body, []byte(`"title":{"mode":"apply","base_branches":["!staging"],"ticket_from_branch":true},"auto_title_instructions":"Use English."`)) {
		t.Errorf("0.28.0: %d %s", code, body)
	}
	if code, body := put(map[string]any{"title": map[string]any{"ticket_pattern": "("}}); code != 400 {
		t.Errorf("invalid pattern: %d %s", code, body)
	}
	if code, body := e.do(t, "PUT", "/admin/api/tuning", csrf, tune); code != 200 {
		t.Errorf("defaults on 0.28.0: %d %s", code, body)
	}
}
