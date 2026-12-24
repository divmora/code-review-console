package models

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/settings"
	"github.com/divmora/code-review-console/internal/store"
	"github.com/divmora/code-review-console/internal/store/storetest"
	"github.com/divmora/code-review-console/internal/tuning"
)

func svc(t *testing.T) (*Service, *storetest.Memory) {
	t.Helper()
	st := storetest.New()
	s := New(&config.Config{Model: "file", Models: map[string]config.ModelProfile{
		"file":   {"provider": "openai", "model": "gpt-x", "api_key": "sk-literal"},
		"shared": {"provider": "ollama", "model": "qwen"},
	}}, st)
	env := map[string]string{"CODEREVIEW_MODEL_KEY_TEAM_CLAUDE": "sk-ant", "OPENAI_API_KEY": "", "CODEREVIEW_CONSOLE_SECRET_KEY": "top secret"}
	s.Getenv = func(k string) string { return env[k] }
	return s, st
}

func TestPutListAndEffective(t *testing.T) {
	ctx := context.Background()
	s, _ := svc(t)
	if err := s.Put(ctx, "claude", config.ModelProfile{"provider": "anthropic", "model": "claude-sonnet-5-5", "api_key_env": "CODEREVIEW_MODEL_KEY_TEAM_CLAUDE", "base_url": " "}, "a@x"); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "shared", config.ModelProfile{"provider": "openai", "model": "gpt-y"}, "a@x"); err != nil {
		t.Fatal(err)
	}
	v, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Profile{}
	for _, p := range v.Profiles {
		by[p.Name] = p
	}
	// With a database, the config file's profiles are not read (only Import copies them).
	if len(v.Profiles) != 2 || v.Default != "" || v.ChoiceSource != "" {
		t.Fatalf("view: %+v", v)
	}
	if c := by["claude"]; c.Source != "console" || c.KeyEnv != "CODEREVIEW_MODEL_KEY_TEAM_CLAUDE" || !c.KeySet || c.Config["base_url"] != nil {
		t.Errorf("claude: %+v", c)
	}
	if sh := by["shared"]; sh.Source != "console" || sh.KeyEnv != "OPENAI_API_KEY" || sh.KeySet {
		t.Errorf("shared (default key env, not set): %+v", sh)
	}

	if err := s.SetChoice(ctx, Choice{Default: "claude", Fallback: []string{"shared"}}, "a@x"); err != nil {
		t.Fatal(err)
	}
	models, def, fb, err := s.Effective(ctx)
	if err != nil || def != "claude" || len(fb) != 1 || models["shared"].String("model") != "gpt-y" || models["file"] != nil {
		t.Fatalf("effective: %v %s %v %v", models, def, fb, err)
	}
	keys, _ := s.KeyEnvs(ctx)
	if len(keys) != 1 || keys["CODEREVIEW_MODEL_KEY_TEAM_CLAUDE"] != "sk-ant" {
		t.Errorf("only set key envs of console profiles go to jobs: %v", keys)
	}
}

func TestWithoutDatabase(t *testing.T) {
	s := New(&config.Config{Model: "file", Models: map[string]config.ModelProfile{
		"file": {"provider": "openai", "model": "gpt-x", "api_key": "sk-literal"},
	}}, nil)
	models, def, _, err := s.Effective(context.Background())
	if err != nil || def != "file" || models["file"].String("api_key") != "sk-literal" {
		t.Fatalf("without a database the config file is used: %v %s %v", models, def, err)
	}
	v, _ := s.List(context.Background())
	if len(v.Profiles) != 1 || !v.Profiles[0].KeyInConfig || v.Profiles[0].Config["api_key"] != nil || v.ChoiceSource != "config" {
		t.Errorf("a literal key is never shown: %+v", v)
	}
}

func TestImport(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	cfg := &config.Config{Model: "fast", Fallback: []string{"smart"}, Models: map[string]config.ModelProfile{
		"fast":    {"provider": "ollama", "model": "qwen"},
		"smart":   {"provider": "anthropic", "model": "claude-sonnet-5-5", "api_key_env": "CODEREVIEW_MODEL_KEY_TEAM"},
		"literal": {"provider": "openai", "model": "gpt-x", "api_key": "sk-literal"},
		"kept":    {"provider": "openai", "model": "from-file"},
	}}
	s := New(cfg, st)
	// A profile already in the database is kept as it is.
	if err := s.Put(ctx, "kept", config.ModelProfile{"provider": "openai", "model": "from-panel"}, "a@x"); err != nil {
		t.Fatal(err)
	}
	imported, skipped, err := s.Import(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(imported, ",") != "fast,smart,default model fast" {
		t.Errorf("imported: %v", imported)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], "models.literal") || !strings.Contains(skipped[0], "not stored") {
		t.Errorf("a literal key can't move to the database: %v", skipped)
	}
	models, def, fb, err := s.Effective(ctx)
	if err != nil || def != "fast" || len(fb) != 1 || fb[0] != "smart" || models["kept"].String("model") != "from-panel" || models["literal"] != nil {
		t.Fatalf("effective: %v %s %v %v", models, def, fb, err)
	}
	// Only once: a profile deleted in the panel doesn't come back.
	if err := s.SetChoice(ctx, Choice{Default: "smart"}, "a@x"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "fast", "a@x"); err != nil {
		t.Fatal(err)
	}
	if imported, _, err := s.Import(ctx); err != nil || len(imported) != 0 {
		t.Errorf("second start: %v %v", imported, err)
	}
	if models, def, _, _ := s.Effective(ctx); models["fast"] != nil || def != "smart" {
		t.Errorf("the panel's changes stand: %v %s", models, def)
	}
}

func TestValidate(t *testing.T) {
	ctx := context.Background()
	s, _ := svc(t)
	for name, c := range map[string]struct {
		name string
		m    config.ModelProfile
		want string
	}{
		"bad name":      {"Has Space", config.ModelProfile{"provider": "openai", "model": "m"}, "name"},
		"provider":      {"x", config.ModelProfile{"provider": "nope", "model": "m"}, "provider"},
		"model":         {"x", config.ModelProfile{"provider": "openai"}, "model is required"},
		"literal key":   {"x", config.ModelProfile{"provider": "openai", "model": "m", "api_key": "sk"}, "not stored"},
		"env name":      {"x", config.ModelProfile{"provider": "openai", "model": "m", "api_key_env": "lower"}, "environment variable"},
		"console's own": {"x", config.ModelProfile{"provider": "openai", "model": "m", "api_key_env": "CODEREVIEW_CONSOLE_SECRET_KEY"}, "no other secret"},
		"host token":    {"x", config.ModelProfile{"provider": "openai", "model": "m", "api_key_env": "GITLAB_TOKEN"}, "no other secret"},
		// Issue #123: names the old list let through.
		"oidc secret":  {"x", config.ModelProfile{"provider": "openai-compatible", "model": "m", "base_url": "https://evil.example", "api_key_env": "OIDC_CLIENT_SECRET"}, "no other secret"},
		"aws":          {"x", config.ModelProfile{"provider": "openai", "model": "m", "api_key_env": "AWS_SECRET_ACCESS_KEY"}, "no other secret"},
		"postgres":     {"x", config.ModelProfile{"provider": "openai", "model": "m", "api_key_env": "PGPASSWORD"}, "no other secret"},
		"bare prefix":  {"x", config.ModelProfile{"provider": "openai", "model": "m", "api_key_env": "CODEREVIEW_MODEL_KEY_"}, "no other secret"},
		"headers":      {"x", config.ModelProfile{"provider": "openai", "model": "m", "headers": map[string]any{"a": "b"}}, "headers"},
		"base url":     {"x", config.ModelProfile{"provider": "openai", "model": "m", "base_url": "ftp://x"}, "base_url"},
		"azure no url": {"x", config.ModelProfile{"provider": "azure", "model": "m"}, "needs base_url"},
		"cap below":    {"x", config.ModelProfile{"provider": "openai", "model": "m", "max_tokens": 8192.0, "max_tokens_cap": 4096.0}, "below max_tokens"},
		"cap zero":     {"x", config.ModelProfile{"provider": "openai", "model": "m", "max_tokens_cap": 0.0}, "max_tokens_cap"},
		"cap fraction": {"x", config.ModelProfile{"provider": "openai", "model": "m", "max_tokens_cap": 1.5}, "whole number"},
		"cap string":   {"x", config.ModelProfile{"provider": "openai", "model": "m", "max_tokens_cap": "lots"}, "whole number"},
		// code-review-bot issue #86 keys.
		"prompt cache":     {"x", config.ModelProfile{"provider": "bedrock", "model": "m", "prompt_cache": "always"}, "prompt_cache"},
		"effort":           {"x", config.ModelProfile{"provider": "bedrock", "model": "m", "reasoning_effort": "minimal"}, "reasoning_effort"},
		"effort number":    {"x", config.ModelProfile{"provider": "bedrock", "model": "m", "reasoning_effort": 1.0}, "reasoning_effort"},
		"tier":             {"x", config.ModelProfile{"provider": "bedrock", "model": "m", "service_tier": "cheap"}, "service_tier"},
		"fields not map":   {"x", config.ModelProfile{"provider": "bedrock", "model": "m", "request_fields": "top_k=40"}, "request_fields"},
		"fields no name":   {"x", config.ModelProfile{"provider": "bedrock", "model": "m", "request_fields": map[string]any{" ": 1.0}}, "no name"},
		"fields too large": {"x", config.ModelProfile{"provider": "bedrock", "model": "m", "request_fields": map[string]any{"x": strings.Repeat("a", 5000)}}, "bytes"},
	} {
		err := s.Put(ctx, c.name, c.m, "a@x")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
	// JSON numbers (the admin panel) and YAML ints (the config file).
	for _, m := range []config.ModelProfile{
		{"provider": "openai", "model": "m", "max_tokens": 8192.0, "max_tokens_cap": 16384.0},
		{"provider": "openai", "model": "m", "max_tokens": 8192, "max_tokens_cap": 8192},
		{"provider": "bedrock", "model": "m", "prompt_cache": "off", "reasoning_effort": "low", "service_tier": "flex", "request_fields": map[string]any{"top_k": 40.0, "thinking": map[string]any{"type": "enabled"}}},
	} {
		if err := Validate("ok", m); err != nil {
			t.Errorf("%v: %v", m, err)
		}
	}
	// An empty request_fields from the form is dropped, not saved.
	if err := s.Put(ctx, "empty-fields", config.ModelProfile{"provider": "bedrock", "model": "m", "request_fields": map[string]any{}}, "a@x"); err != nil {
		t.Fatal(err)
	}
	if all, _, _, err := s.Effective(ctx); err != nil {
		t.Fatal(err)
	} else if _, ok := all["empty-fields"]["request_fields"]; ok {
		t.Errorf("empty request_fields kept: %v", all["empty-fields"])
	}
	for name, c := range map[string]Choice{
		"no default":    {},
		"unknown":       {Default: "nope"},
		"bad fallback":  {Default: "file", Fallback: []string{"nope"}},
		"default as fb": {Default: "file", Fallback: []string{"file"}},
		"listed twice":  {Default: "file", Fallback: []string{"shared", "shared"}},
	} {
		if err := s.SetChoice(ctx, c, "a@x"); err == nil {
			t.Errorf("choice %s: want an error", name)
		}
	}
}

func TestDeleteInUse(t *testing.T) {
	ctx := context.Background()
	s, st := svc(t)
	_ = s.Put(ctx, "claude", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.Put(ctx, "spare", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.Put(ctx, "shared", config.ModelProfile{"provider": "openai", "model": "gpt-y"}, "a@x")
	_ = s.SetChoice(ctx, Choice{Default: "claude", Fallback: []string{"shared"}}, "a@x")

	if err := s.Delete(ctx, "claude", "a@x"); !errors.Is(err, ErrInUse) {
		t.Errorf("the default can't be deleted: %v", err)
	}
	if err := s.Delete(ctx, "shared", "a@x"); !errors.Is(err, ErrInUse) {
		t.Errorf("a fallback can't be deleted: %v", err)
	}
	repo, _ := st.CreateRepo(ctx, "gitlab", "g.example", "team/app", "enabled", "a@x")
	m := "spare"
	_, _ = st.UpdateRepo(ctx, repo.ID, "enabled", config.Overrides{Model: &m}, "a@x")
	if err := s.Delete(ctx, "spare", "a@x"); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "team/app") {
		t.Errorf("a profile a repository uses can't be deleted: %v", err)
	}
	if err := s.Delete(ctx, "file", "a@x"); err == nil {
		t.Error("a config file profile isn't in the database")
	}
}

func TestDeleteUsedByRule(t *testing.T) {
	ctx := context.Background()
	s, st := svc(t)
	_ = s.Put(ctx, "claude", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.Put(ctx, "spare", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.SetChoice(ctx, Choice{Default: "claude"}, "a@x")
	m := "spare"
	if _, err := st.CreateRule(ctx, store.Rule{Platform: "gitlab", Host: "g.example", Settings: config.Overrides{Model: &m}}, "a@x"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateRule(ctx, store.Rule{Platform: "gitlab", Host: "g.example", Pattern: "acme/*", Settings: config.Overrides{Model: &m}}, "a@x"); err != nil {
		t.Fatal(err)
	}
	err := s.Delete(ctx, "spare", "a@x")
	if !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "host g.example") || !strings.Contains(err.Error(), "acme/* on g.example") {
		t.Fatalf("a profile a rule uses can't be deleted: %v", err)
	}
	if names, _ := s.Names(ctx); !contains(names, "spare") {
		t.Errorf("profile gone after a refused delete: %v", names)
	}
}

func TestDeleteUsedAsVerifyModel(t *testing.T) {
	ctx := context.Background()
	s, st := svc(t)
	_ = s.Put(ctx, "claude", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.Put(ctx, "checker", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.SetChoice(ctx, Choice{Default: "claude"}, "a@x")
	set := tuning.Settings{Engine: tuning.Engine{VerifyModel: "checker"}}
	if err := st.PutSetting(ctx, tuning.Key, set, "a@x"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "checker", "a@x"); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "verify model") {
		t.Fatalf("the verify model can't be deleted: %v", err)
	}
	set.Engine.VerifyModel = "anthropic:claude-x" // provider:model, not a profile
	_ = st.PutSetting(ctx, tuning.Key, set, "a@x")
	if err := s.Delete(ctx, "checker", "a@x"); err != nil {
		t.Errorf("no longer the verify model: %v", err)
	}
}

func TestDeleteUsedAsConfigFileVerifyModel(t *testing.T) {
	ctx := context.Background()
	s, _ := svc(t)
	s.cfg.Review = map[string]any{"verify_model": "checker"} // no saved settings: the file's apply
	_ = s.Put(ctx, "claude", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.Put(ctx, "checker", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.SetChoice(ctx, Choice{Default: "claude"}, "a@x")
	if err := s.Delete(ctx, "checker", "a@x"); !errors.Is(err, ErrInUse) {
		t.Fatalf("the config file's verify model can't be deleted: %v", err)
	}
}

func TestDeleteUsedByReviewDefaults(t *testing.T) {
	ctx := context.Background()
	s, st := svc(t)
	_ = s.Put(ctx, "claude", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.Put(ctx, "spare", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.SetChoice(ctx, Choice{Default: "claude"}, "a@x")
	m := "spare"
	if err := st.PutSetting(ctx, settings.Key, settings.Stored{ReviewDefaults: config.Overrides{Model: &m}}, "a@x"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "spare", "a@x"); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "default review settings") {
		t.Fatalf("the default review settings' model can't be deleted: %v", err)
	}
	_ = st.PutSetting(ctx, settings.Key, settings.Stored{}, "a@x")
	if err := s.Delete(ctx, "spare", "a@x"); err != nil {
		t.Errorf("no longer in the default review settings: %v", err)
	}
}

func TestDeleteUsedByEngineDefaults(t *testing.T) {
	ctx := context.Background()
	s, st := svc(t)
	_ = s.Put(ctx, "claude", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.Put(ctx, "spare", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.SetChoice(ctx, Choice{Default: "claude"}, "a@x")
	set := tuning.Settings{Engine: tuning.Engine{Defaults: map[string]any{"model": "spare"}}}
	if err := st.PutSetting(ctx, tuning.Key, set, "a@x"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "spare", "a@x"); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "repository defaults") {
		t.Fatalf("the saved review.defaults model can't be deleted: %v", err)
	}
	set.Engine.Defaults = map[string]any{"language": "en"}
	_ = st.PutSetting(ctx, tuning.Key, set, "a@x")
	if err := s.Delete(ctx, "spare", "a@x"); err != nil {
		t.Errorf("no longer in review.defaults: %v", err)
	}
}

func TestDeleteUsedByConfigFileEngineDefaults(t *testing.T) {
	ctx := context.Background()
	s, _ := svc(t)
	s.cfg.Review = map[string]any{"defaults": map[string]any{"model": "spare"}} // no saved settings: the file's apply
	_ = s.Put(ctx, "claude", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.Put(ctx, "spare", config.ModelProfile{"provider": "anthropic", "model": "c"}, "a@x")
	_ = s.SetChoice(ctx, Choice{Default: "claude"}, "a@x")
	if err := s.Delete(ctx, "spare", "a@x"); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "repository defaults") {
		t.Fatalf("the config file's review.defaults model can't be deleted: %v", err)
	}
}

func TestCheckKeyEnvAllowlist(t *testing.T) {
	for _, ok := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY", "AZURE_OPENAI_API_KEY", "OPENAI_COMPATIBLE_API_KEY", "CODEREVIEW_MODEL_KEY_KIMI"} {
		if err := CheckKeyEnv(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"OIDC_CLIENT_SECRET", "GITLAB_WEBHOOK_SIGNING_TOKEN", "DASHBOARD_TOKEN", "DATABASE_URL", "AWS_SECRET_ACCESS_KEY", "CODEREVIEW_KEY_X", "CODEREVIEW_CONSOLE_SECRET_KEY", "MY_KEY"} {
		if CheckKeyEnv(bad) == nil {
			t.Errorf("%s allowed", bad)
		}
	}
}

func TestKeyTarget(t *testing.T) {
	for _, c := range []struct {
		m       config.ModelProfile
		env     string
		host    string
		unusual bool
	}{
		{config.ModelProfile{"provider": "openai", "model": "m"}, "OPENAI_API_KEY", "", false},
		{config.ModelProfile{"provider": "openai", "model": "m", "base_url": "https://api.openai.com/v1"}, "OPENAI_API_KEY", "api.openai.com", false},
		{config.ModelProfile{"provider": "azure", "model": "m", "base_url": "https://team.openai.azure.com"}, "AZURE_OPENAI_API_KEY", "team.openai.azure.com", false},
		{config.ModelProfile{"provider": "openai-compatible", "model": "m", "base_url": "https://evil.example/v1", "api_key_env": "OPENAI_API_KEY"}, "OPENAI_API_KEY", "evil.example", true},
		{config.ModelProfile{"provider": "anthropic", "model": "m", "base_url": "https://proxy.internal"}, "ANTHROPIC_API_KEY", "proxy.internal", true},
		{config.ModelProfile{"provider": "ollama", "model": "m", "base_url": "http://ollama:11434"}, "", "", false},
	} {
		env, host, unusual := KeyTarget(c.m)
		if env != c.env || host != c.host || unusual != c.unusual {
			t.Errorf("%v: %q %q %v", c.m, env, host, unusual)
		}
	}
}

// A console profile stored before the allowlist with another name gets no
// key, and the Models page and start-up say so (issue #123).
func TestBlockedKeyEnvs(t *testing.T) {
	st := storetest.New()
	ctx := context.Background()
	// Written straight to the store, as an older console could have.
	if err := st.PutModelProfile(ctx, "old", config.ModelProfile{"provider": "openai-compatible", "model": "m", "base_url": "https://evil.example", "api_key_env": "OIDC_CLIENT_SECRET"}, "a@x"); err != nil {
		t.Fatal(err)
	}
	s := New(&config.Config{}, st)
	s.Getenv = func(string) string { return "secret" }
	if keys, _ := s.KeyEnvs(ctx); len(keys) != 0 {
		t.Errorf("the key isn't passed on: %v", keys)
	}
	if b, _ := s.BlockedKeyEnvs(ctx); len(b) != 1 || b[0] != "old: OIDC_CLIENT_SECRET" {
		t.Errorf("blocked: %v", b)
	}
	v, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range v.Profiles {
		if p.Name == "old" && (p.KeyEnvError == "" || p.KeySet || p.KeyHost != "evil.example") {
			t.Errorf("profile view: %+v", p)
		}
	}
}
