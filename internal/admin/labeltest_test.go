package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/execsettings"
	"github.com/divmora/code-review-console/internal/store"
)

// TestLabelTest: "Try on a merge request" uses the unsaved label settings
// of one level under the saved ones of the others, and saves nothing.
func TestLabelTest(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}, ViewerEmails: []string{"view@example.com"}})
	as := func(email string) string {
		e.idp.as(map[string]any{"sub": email, "email": email, "email_verified": true})
		_ = e.login(t).Body.Close()
		return e.csrf(t)
	}
	csrf := as("alice@example.com")
	ctx := context.Background()
	fr := &fakeReviewer{}
	e.adm.Reviewer = fr
	cli := func(v string) {
		e.adm.Executor = execsettings.New(config.Executor{Type: "docker", Docker: config.DockerExecutor{Image: "ghcr.io/divmora/code-review-bot:" + v}}, e.st)
	}
	if _, err := e.st.CreateRule(ctx, store.Rule{Platform: "gitlab", Host: "g.example", Pattern: "team",
		Settings: config.Overrides{Instructions: "be kind", Labels: &config.Labels{Mode: "off", Allow: []string{"old::*"}, Deny: []string{"old::x"}}}}, "a@x"); err != nil {
		t.Fatal(err)
	}
	_, err := e.st.CreateRepo(ctx, "gitlab", "g.example", "team/app", "enabled", "a@x")
	if err != nil {
		t.Fatal(err)
	}
	const mr = "https://g.example/team/app/-/merge_requests/4"
	try := func(req map[string]any) (int, []byte) { return e.do(t, "POST", "/admin/api/label-test", csrf, req) }
	labels := map[string]any{"allow": []string{"type::*"}}
	rule := map[string]any{"url": mr, "platform": "gitlab", "host": "g.example", "pattern": "team", "labels": labels}

	cli("0.15.0")
	if code, body := try(rule); code != 400 || !bytes.Contains(body, []byte("code-review-bot 0.16.0")) {
		t.Errorf("0.15.0: %d %s", code, body)
	}
	cli("0.16.0")
	code, body := try(rule)
	if code != 202 || len(fr.tested) != 1 {
		t.Fatalf("rule: %d %s", code, body)
	}
	// The form's cleared fields are cleared, and it can be tried while off.
	l := fr.tested[0].Labels
	if l.Mode != "suggest" || strings.Join(l.Allow, ",") != "type::*" || l.Deny != nil || fr.tested[0].Instructions != "be kind" {
		t.Errorf("rule settings: %+v %+v", fr.tested[0], l)
	}
	// The repository's settings go on top of its rule's.
	if code, body := try(map[string]any{"url": mr, "platform": "gitlab", "host": "g.example", "path": "team/app", "labels": labels}); code != 202 {
		t.Fatalf("repository: %d %s", code, body)
	}
	if l := fr.tested[1].Labels; strings.Join(l.Allow, ",") != "type::*" || strings.Join(l.Deny, ",") != "old::x" {
		t.Errorf("repository settings: %+v", l)
	}
	// Defaults lose to the rule that covers the merge request.
	if code, body := try(map[string]any{"url": mr, "labels": labels}); code != 202 {
		t.Fatalf("defaults: %d %s", code, body)
	}
	if l := fr.tested[2].Labels; strings.Join(l.Allow, ",") != "old::*" {
		t.Errorf("default settings: %+v", l)
	}
	if rules, _ := e.st.ListRules(ctx); strings.Join(rules[0].Settings.Labels.Allow, ",") != "old::*" || rules[0].Settings.Labels.Mode != "off" {
		t.Errorf("the rule was changed: %+v", rules[0].Settings.Labels)
	}

	for name, req := range map[string]map[string]any{
		"not a merge request": {"url": "https://g.example/team/app/-/issues/4"},
		"outside the rule":    {"url": "https://g.example/other/app/-/merge_requests/4", "platform": "gitlab", "host": "g.example", "pattern": "team"},
		"another repository":  {"url": "https://g.example/team/b/-/merge_requests/4", "platform": "gitlab", "host": "g.example", "path": "team/app"},
		"unknown rule":        {"url": mr, "platform": "gitlab", "host": "g.example", "pattern": "team/*"},
		"bad labels":          {"url": mr, "labels": map[string]any{"allow": []string{""}}, "platform": "gitlab", "host": "g.example", "path": "team/app"},
	} {
		if code, body := try(req); code != 400 {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if len(fr.tested) != 3 {
		t.Errorf("%d tests queued", len(fr.tested))
	}

	// The answer: waiting, then the caller's own finished job.
	var queued struct{ Since time.Time }
	if err := json.Unmarshal(body, &queued); err != nil {
		t.Fatal(err)
	}
	poll := func() map[string]any {
		t.Helper()
		code, body := e.do(t, "GET", "/admin/api/label-test?"+url.Values{"url": {mr}, "since": {queued.Since.Format(time.RFC3339Nano)}}.Encode(), "", nil)
		var out map[string]any
		if err := json.Unmarshal(body, &out); code != 200 || err != nil {
			t.Fatalf("result: %d %s", code, body)
		}
		return out
	}
	var id int64
	for _, j := range []store.Job{
		{RequestedBy: "bob@example.com", Enqueued: time.Now()},
		{RequestedBy: "alice@example.com", Enqueued: queued.Since.Add(-time.Minute)},
		{RequestedBy: "alice@example.com", Enqueued: time.Now(), Result: json.RawMessage(`{"labels":{"suggested":[{"name":"type::bug"}]}}`)},
	} {
		if got := poll(); got["state"] != "waiting" {
			t.Errorf("before its job finished: %v", got)
		}
		j.Kind, j.Platform, j.Host, j.Repo, j.Number, j.State = store.KindLabelTest, "gitlab", "g.example", "team/app", 4, "done"
		j.Started, j.Finished = time.Now(), time.Now()
		if id, err = e.st.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	if got := poll(); got["state"] != "done" || got["result"] == nil {
		t.Errorf("result: %v", got)
	}
	if code, _ := e.do(t, "POST", "/admin/api/reviews/"+strconv.FormatInt(id, 10)+"/rerun", csrf, map[string]any{}); code != 400 || len(fr.refs) != 0 {
		t.Errorf("re-running a label test: %d, reviewed %v", code, fr.refs)
	}

	csrf = as("view@example.com")
	if code, _ := try(rule); code != 403 {
		t.Errorf("viewer: %d", code)
	}
}
