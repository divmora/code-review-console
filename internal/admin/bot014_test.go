package admin

import (
	"bytes"
	"testing"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/execsettings"
)

// TestBot014Settings: the prompt-cost settings of code-review-bot issue #86
// (review.prompt_layout; a model profile's prompt_cache, reasoning_effort
// and request_fields) need 0.14.0 on the Executor.
func TestBot014Settings(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}})
	e.idp.as(map[string]any{"sub": "u1", "email": "alice@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)
	at := func(tag string) {
		e.adm.Executor = execsettings.New(config.Executor{Type: "docker", Docker: config.DockerExecutor{Image: "ghcr.io/divmora/code-review-bot:" + tag}}, e.st)
	}
	tune := map[string]any{"workers": 4, "queue_size": 100, "job_timeout": "20m", "debounce": "30s", "history": 200,
		"engine": map[string]any{"prompt_layout": "shared"}}
	plain := map[string]any{"config": map[string]any{"provider": "bedrock", "model": "moonshotai.kimi-k3.1", "region": "ap-south-1"}}

	at("0.13.0")
	if code, body := e.do(t, "PUT", "/admin/api/tuning", csrf, tune); code != 400 || !bytes.Contains(body, []byte("prompt_layout need code-review-bot 0.14.0")) {
		t.Errorf("prompt_layout on 0.13.0: %d %s", code, body)
	}
	for _, k := range []string{"prompt_cache", "reasoning_effort", "request_fields"} {
		cfg := map[string]any{"provider": "bedrock", "model": "moonshotai.kimi-k3.1", "region": "ap-south-1"}
		cfg[k] = map[string]any{"prompt_cache": "off", "reasoning_effort": "low", "request_fields": map[string]any{"top_k": 40}}[k]
		if code, body := e.do(t, "PUT", "/admin/api/models/kimi", csrf, map[string]any{"config": cfg}); code != 400 || !bytes.Contains(body, []byte(k+" need code-review-bot 0.14.0")) {
			t.Errorf("%s on 0.13.0: %d %s", k, code, body)
		}
	}
	if code, body := e.do(t, "PUT", "/admin/api/models/kimi", csrf, plain); code != 200 {
		t.Errorf("a profile without the new keys on 0.13.0: %d %s", code, body)
	}

	at("0.14.0")
	if code, body := e.do(t, "PUT", "/admin/api/tuning", csrf, tune); code != 200 || !bytes.Contains(body, []byte(`"prompt_layout":"shared"`)) {
		t.Errorf("prompt_layout on 0.14.0: %d %s", code, body)
	}
	model := map[string]any{"config": map[string]any{"provider": "bedrock", "model": "moonshotai.kimi-k3.1", "region": "ap-south-1",
		"prompt_cache": "auto", "reasoning_effort": "low", "request_fields": map[string]any{"top_k": 40}}}
	code, body := e.do(t, "PUT", "/admin/api/models/kimi", csrf, model)
	if code != 200 || !bytes.Contains(body, []byte(`"reasoning_effort":"low"`)) || !bytes.Contains(body, []byte(`"request_fields":{"top_k":40}`)) {
		t.Errorf("new keys on 0.14.0: %d %s", code, body)
	}
	model["config"].(map[string]any)["reasoning_effort"] = "minimal"
	if code, body := e.do(t, "PUT", "/admin/api/models/kimi", csrf, model); code != 400 || !bytes.Contains(body, []byte("reasoning_effort")) {
		t.Errorf("bad reasoning_effort: %d %s", code, body)
	}
}
