package admin

import (
	"bytes"
	"testing"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/execsettings"
)

// TestBot027Settings: the deletion settings of code-review-bot issue #149
// (review.deletion_batches, review.approve.unused_deletions) need 0.27.0 on
// the Executor.
func TestBot027Settings(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}})
	e.idp.as(map[string]any{"sub": "u1", "email": "alice@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)
	at := func(tag string) {
		e.adm.Executor = execsettings.New(config.Executor{Type: "docker", Docker: config.DockerExecutor{Image: "ghcr.io/divmora/code-review-bot:" + tag}}, e.st)
	}
	tune := map[string]any{"workers": 4, "queue_size": 100, "job_timeout": "20m", "debounce": "30s", "history": 200,
		"engine": map[string]any{"deletion_batches": 6}}
	on := map[string]any{"approve": true, "approve_unused_deletions": true}

	at("0.26.1")
	if code, body := e.do(t, "PUT", "/admin/api/tuning", csrf, tune); code != 400 || !bytes.Contains(body, []byte("deletion_batches need code-review-bot 0.27.0")) {
		t.Errorf("deletion_batches on 0.26.1: %d %s", code, body)
	}
	if code, body := e.do(t, "PUT", "/admin/api/settings", csrf, on); code != 400 || !bytes.Contains(body, []byte("need code-review-bot 0.27.0")) {
		t.Errorf("unused deletions on 0.26.1: %d %s", code, body)
	}
	if code, body := e.do(t, "PUT", "/admin/api/settings", csrf, map[string]any{"approve": true}); code != 200 || !bytes.Contains(body, []byte(`"approve_unused_deletions":false`)) {
		t.Errorf("off by default, and saves on 0.26.1: %d %s", code, body)
	}

	at("0.27.1")
	if code, body := e.do(t, "PUT", "/admin/api/tuning", csrf, tune); code != 200 || !bytes.Contains(body, []byte(`"deletion_batches":6`)) {
		t.Errorf("deletion_batches on 0.27.1: %d %s", code, body)
	}
	if code, body := e.do(t, "PUT", "/admin/api/settings", csrf, on); code != 200 || !bytes.Contains(body, []byte(`"approve_unused_deletions":true`)) {
		t.Errorf("unused deletions on 0.27.1: %d %s", code, body)
	}
}
