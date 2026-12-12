package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/store"
)

// TestRemoveRepoEffects: the repository list says, for the Remove dialog,
// which dashboards a removal takes it off and whether it would still be
// reviewed; the repo.delete audit entry records what was lost (issue #180).
func TestRemoveRepoEffects(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"admin@example.com"}})
	e.idp.as(map[string]any{"sub": "admin@example.com", "email": "admin@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)
	ctx := context.Background()
	if _, err := e.adm.dashboards().EnsureDefault(ctx); err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	for _, r := range []store.Rule{
		{Platform: "gitlab", Host: "g.example", Pattern: "acme", Enabled: &on},
		{Platform: "gitlab", Host: "g.example", Pattern: "solo", Enabled: &off},
	} {
		if _, err := e.st.CreateRule(ctx, r, "a@x"); err != nil {
			t.Fatal(err)
		}
	}
	api, _ := e.st.CreateRepo(ctx, "gitlab", "g.example", "acme/api", "enabled", "a@x")
	other, _ := e.st.CreateRepo(ctx, "gitlab", "g.example", "solo/tool", "enabled", "a@x")
	if _, err := e.st.UpdateRepo(ctx, api.ID, "enabled", config.Overrides{Instructions: "be brief"}, "a@x"); err != nil {
		t.Fatal(err)
	}
	// "Team" lists acme/api itself; "Acme" covers it by pattern and keeps it.
	for _, d := range []map[string]any{
		{"slug": "team", "title": "Team", "access": "admins", "repos": []int64{api.ID, other.ID}},
		{"slug": "acme", "title": "Acme", "access": "admins", "repos": []int64{api.ID},
			"patterns": []map[string]string{{"platform": "gitlab", "host": "g.example", "pattern": "acme"}}},
	} {
		if code, body := e.do(t, "POST", "/admin/api/dashboards", csrf, d); code != 201 {
			t.Fatalf("dashboard: %d %s", code, body)
		}
	}

	_, body := e.do(t, "GET", "/admin/api/repos", "", nil)
	var repos []repoView
	if err := json.Unmarshal(body, &repos); err != nil {
		t.Fatal(err)
	}
	got := map[string]repoView{}
	for _, r := range repos {
		got[r.Path] = r
	}
	a := got["acme/api"]
	if !a.IfRemoved.Enabled || a.IfRemoved.Source != "rule acme" {
		t.Errorf("acme/api is still reviewed by the rule: %+v", a.IfRemoved)
	}
	attached := map[string]bool{}
	for _, d := range a.Dashboards {
		attached[d.Slug] = d.Attached
	}
	if len(attached) != 2 || !attached["team"] || attached["acme"] {
		t.Errorf("acme/api dashboards: %+v", a.Dashboards)
	}
	if s := got["solo/tool"]; !s.Effective.Enabled || s.IfRemoved.Enabled || s.IfRemoved.Source != "rule solo" {
		t.Errorf("solo/tool is reviewed only by its own mode: %+v", s.IfRemoved)
	}

	if code, _ := e.do(t, "DELETE", fmt.Sprintf("/admin/api/repos/%d", api.ID), csrf, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	entries, _ := e.st.ListAudit(ctx, 100)
	var detail string
	for _, en := range entries {
		if en.Action == "repo.delete" {
			detail = string(en.Detail)
		}
	}
	for _, want := range []string{`"mode":"enabled"`, `be brief`, `"slug":"team"`, `"slug":"acme"`} {
		if !strings.Contains(detail, want) {
			t.Errorf("repo.delete audit lacks %s: %s", want, detail)
		}
	}
}
