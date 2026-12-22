package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/execsettings"
	"github.com/divmora/code-review-console/internal/store"
)

// TestIssueLabelSetting: "Also label issues" needs code-review-bot 0.15.0,
// and a label job's re-run labels the issue again.
func TestIssueLabelSetting(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}})
	e.idp.as(map[string]any{"sub": "u1", "email": "alice@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)
	ctx := context.Background()
	repo, _ := e.st.CreateRepo(ctx, "gitlab", "g.example", "team/app", "enabled", "a@x")
	put := func(version string, on bool) (int, []byte) {
		e.adm.Executor = execsettings.New(config.Executor{Type: "docker", Docker: config.DockerExecutor{Image: "ghcr.io/divmora/code-review-bot:" + version}}, e.st)
		return e.do(t, "PUT", "/admin/api/repos/"+strconv.FormatInt(repo.ID, 10), csrf, map[string]any{"mode": "enabled", "settings": map[string]any{"label_issues": on}})
	}
	if code, body := put("0.14.0", true); code != 400 || !bytes.Contains(body, []byte("issue labels need code-review-bot 0.15.0")) {
		t.Errorf("0.14.0: %d %s", code, body)
	}
	if code, body := put("0.14.0", false); code != 200 {
		t.Errorf("off on 0.14.0: %d %s", code, body)
	}
	if code, body := put("0.15.0", true); code != 200 || !bytes.Contains(body, []byte(`"label_issues":true`)) {
		t.Errorf("0.15.0: %d %s", code, body)
	}

	fr := &fakeReviewer{}
	e.adm.Reviewer = fr
	now := time.Now()
	id, err := e.st.InsertJob(ctx, store.Job{Kind: "labels", Platform: "gitlab", Host: "g.example", Repo: "team/app", Number: 4, State: "done", Enqueued: now, Started: now, Finished: now})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := e.do(t, "POST", "/admin/api/reviews/"+strconv.FormatInt(id, 10)+"/rerun", csrf, map[string]any{}); code != 202 {
		t.Fatalf("re-run: %d %s", code, body)
	}
	if len(fr.refs) != 0 || strings.Join(fr.labelled, ",") != "g.example:team/app#4 alice@example.com" {
		t.Errorf("reviewed %v, labelled %v", fr.refs, fr.labelled)
	}
}

type repoLabels map[string][]string // by path; missing: an error

func (f repoLabels) RepoLabels(_ context.Context, _, _, repo string) ([]vcs.Label, error) {
	names, ok := f[repo]
	if !ok {
		return nil, errors.New("HTTP 403")
	}
	var out []vcs.Label
	for _, n := range names {
		out = append(out, vcs.Label{Name: n})
	}
	return out, nil
}

func TestLabelCoverage(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}, ViewerEmails: []string{"view@example.com"}})
	as := func(email string) string {
		e.idp.as(map[string]any{"sub": email, "email": email, "email_verified": true})
		_ = e.login(t).Body.Close()
		return e.csrf(t)
	}
	csrf := as("alice@example.com")
	for _, r := range [][3]string{{"gitlab", "team/a", "enabled"}, {"gitlab", "team/b", "enabled"}, {"gitlab", "team/broken", "enabled"},
		{"gitlab", "team/off", "disabled"}, {"gitlab", "other/c", "enabled"}, {"bitbucket", "team/bb", "enabled"}} {
		if _, err := e.st.CreateRepo(context.Background(), r[0], "g.example", r[1], r[2], "a@x"); err != nil {
			t.Fatal(err)
		}
	}
	e.adm.Labels = repoLabels{"team/a": {"type::bug", "bug::ui", "Quality Score::85"}, "team/b": {"type::bug"}, "other/c": {}, "team/off": {"bug::x"}, "team/bb": {"bug::x"}}
	read := func(req map[string]any) (c labelCoverage) {
		t.Helper()
		code, body := e.do(t, "POST", "/admin/api/label-coverage", csrf, req)
		if err := json.Unmarshal(body, &c); code != 200 || err != nil {
			t.Fatalf("%v: %d %s", req, code, body)
		}
		return c
	}
	c := read(map[string]any{"platform": "gitlab", "host": "g.example", "pattern": "team"})
	if strings.Join(c.Repos, ",") != "gitlab:g.example/team/a,gitlab:g.example/team/b" || c.Total != 3 || len(c.Failed) != 1 || c.Failed[0].Repo != "gitlab:g.example/team/broken" {
		t.Errorf("rule: %+v", c)
	}
	got := map[string]int{}
	for _, l := range c.Labels {
		got[l.Name] = len(l.Repos)
	}
	if len(got) != 2 || got["type::bug"] != 2 || got["bug::ui"] != 1 {
		t.Errorf("labels: %+v", c.Labels)
	}
	if c := read(map[string]any{}); c.Total != 4 {
		t.Errorf("every repository: %+v", c)
	}
	if code, _ := e.do(t, "POST", "/admin/api/label-coverage", csrf, map[string]any{"pattern": "team"}); code != 400 {
		t.Errorf("a pattern needs a host: %d", code)
	}
	csrf = as("view@example.com")
	if code, _ := e.do(t, "POST", "/admin/api/label-coverage", csrf, map[string]any{}); code != 403 {
		t.Errorf("viewer: %d", code)
	}
}
