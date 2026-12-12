package admin

import (
	"bytes"
	"testing"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/execsettings"
)

// TestBot010Settings: cross-file context and max_tokens_cap need
// code-review-bot 0.10.0 on the Executor; the security score check is
// saved with the other approval settings (50 when not sent).
func TestBot010Settings(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}})
	e.idp.as(map[string]any{"sub": "u1", "email": "alice@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)
	at := func(tag string) {
		e.adm.Executor = execsettings.New(config.Executor{Type: "docker", Docker: config.DockerExecutor{Image: "ghcr.io/divmora/code-review-bot:" + tag}}, e.st)
	}
	tune := map[string]any{"workers": 4, "queue_size": 100, "job_timeout": "20m", "debounce": "30s", "history": 200,
		"engine": map[string]any{"cross_file": map[string]any{"enabled": false}}}
	model := map[string]any{"config": map[string]any{"provider": "openai", "model": "gpt-x", "max_tokens": 8192, "max_tokens_cap": 16384}}

	at("0.9.0")
	if code, body := e.do(t, "PUT", "/admin/api/tuning", csrf, tune); code != 400 || !bytes.Contains(body, []byte("cross-file context need code-review-bot 0.10.0")) {
		t.Errorf("cross_file on 0.9.0: %d %s", code, body)
	}
	if code, body := e.do(t, "PUT", "/admin/api/models/big", csrf, model); code != 400 || !bytes.Contains(body, []byte("max_tokens_cap need code-review-bot 0.10.0")) {
		t.Errorf("max_tokens_cap on 0.9.0: %d %s", code, body)
	}
	at("0.10.0")
	if code, body := e.do(t, "PUT", "/admin/api/tuning", csrf, tune); code != 200 || !bytes.Contains(body, []byte(`"cross_file":{"enabled":false}`)) {
		t.Errorf("cross_file on 0.10.0: %d %s", code, body)
	}
	if code, body := e.do(t, "PUT", "/admin/api/models/big", csrf, model); code != 200 || !bytes.Contains(body, []byte(`"max_tokens_cap":16384`)) {
		t.Errorf("max_tokens_cap on 0.10.0: %d %s", code, body)
	}

	code, body := e.do(t, "PUT", "/admin/api/settings", csrf, map[string]any{"approve": true})
	if code != 200 || !bytes.Contains(body, []byte(`"approve_min_security_score":50`)) {
		t.Errorf("default security score: %d %s", code, body)
	}
	code, body = e.do(t, "PUT", "/admin/api/settings", csrf, map[string]any{"approve": true, "approve_min_security_score": 0})
	if code != 200 || !bytes.Contains(body, []byte(`"approve_min_security_score":0`)) {
		t.Errorf("security score off: %d %s", code, body)
	}
	if code, _ := e.do(t, "PUT", "/admin/api/settings", csrf, map[string]any{"approve_min_security_score": 101}); code != 400 {
		t.Errorf("101 must be refused: %d", code)
	}
}
