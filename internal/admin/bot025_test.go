package admin

import (
	"bytes"
	"testing"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/execsettings"
)

// TestBot025ServiceTier: a model profile's service_tier needs 0.25.0 on the
// Executor.
func TestBot025ServiceTier(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}})
	e.idp.as(map[string]any{"sub": "u1", "email": "alice@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)
	put := func(tag, tier string) (int, []byte) {
		e.adm.Executor = execsettings.New(config.Executor{Type: "docker", Docker: config.DockerExecutor{Image: "ghcr.io/divmora/code-review-bot:" + tag}}, e.st)
		return e.do(t, "PUT", "/admin/api/models/kimi", csrf, map[string]any{"config": map[string]any{
			"provider": "bedrock", "model": "moonshotai.kimi-k3.1", "region": "ap-south-1", "service_tier": tier}})
	}

	if code, body := put("0.24.0", "flex"); code != 400 || !bytes.Contains(body, []byte("service_tier need code-review-bot 0.25.0")) {
		t.Errorf("service_tier on 0.24.0: %d %s", code, body)
	}
	if code, body := put("0.25.0", "flex"); code != 200 || !bytes.Contains(body, []byte(`"service_tier":"flex"`)) {
		t.Errorf("service_tier on 0.25.0: %d %s", code, body)
	}
	if code, body := put("0.25.0", "cheap"); code != 400 || !bytes.Contains(body, []byte("service_tier")) {
		t.Errorf("bad service_tier: %d %s", code, body)
	}
}
