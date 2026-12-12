package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/hosterr"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/store"
)

// TestHostErrors: Reviews explain code host errors and keep the raw
// text; Code hosts group them by kind across repositories, and
// Repositories flag each repository's (issue #190).
func TestHostErrors(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"alice@example.com"}})
	e.idp.as(map[string]any{"sub": "u1", "email": "alice@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	ctx := context.Background()
	h, err := e.adm.Hosts.Save(ctx, hosts.Host{Platform: hosts.GitLab, BaseURL: "https://gitlab.example.com", Enabled: true, Secrets: hosts.Secrets{Token: "t"}}, "a@x")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	approve := func(n int) string {
		return fmt.Sprintf(`could not approve: approve: gitlab POST /projects/%d/merge_requests/%d/approve: HTTP 401: {"message":"401 Unauthorized"}`, n, n)
	}
	job := func(j store.Job) int64 {
		j.Kind, j.Platform, j.Host = "review", "gitlab", h.Host
		if j.Finished.IsZero() {
			j.Finished = now
		}
		id, err := e.st.InsertJob(ctx, j)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := job(store.Job{Repo: "g/a", Number: 1, State: "done", Approval: "failed", Note: approve(1)})
	job(store.Job{Repo: "g/a", Number: 2, State: "done", Approval: "failed", Note: approve(2)})
	job(store.Job{Repo: "g/b", Number: 3, State: "done", Approval: "failed", Note: approve(3)})
	job(store.Job{Repo: "g/c", Number: 4, State: "failed", Error: `gitlab GET /projects/4/merge_requests/4: HTTP 404: {"message":"404 Project Not Found"}`})
	job(store.Job{Repo: "g/d", Number: 5, State: "done", Approval: "failed", Note: `could not approve: approve: gitlab POST /projects/5/merge_requests/5/approve: HTTP 409: {}`}) // superseded: not a problem
	job(store.Job{Repo: "g/e", Number: 6, State: "failed", Error: "boom"})                                                                                                        // not a code host error
	job(store.Job{Repo: "g/f", Number: 7, State: "failed", Error: "gitlab GET /x: HTTP 404: old", Finished: now.Add(-8 * 24 * time.Hour)})
	_, _ = e.st.TouchRepo(ctx, "gitlab", h.Host, "g/a")
	_, _ = e.st.TouchRepo(ctx, "gitlab", h.Host, "g/e")

	// Reviews: the explanation travels with the raw note.
	_, body := e.do(t, "GET", fmt.Sprintf("/admin/api/reviews/%d", first), "", nil)
	var d jobView
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatal(err)
	}
	if d.Explanation == nil || d.Explanation.Kind != hosterr.ApproveDenied || d.Note == "" {
		t.Fatalf("detail: %s", body)
	}
	_, body = e.do(t, "GET", "/admin/api/reviews?limit=50", "", nil)
	var list struct{ Reviews []jobView }
	_ = json.Unmarshal(body, &list)
	kinds := map[string]string{}
	for _, j := range list.Reviews {
		if j.Explanation != nil {
			kinds[j.Repo] = j.Explanation.Kind
		}
	}
	if kinds["g/b"] != hosterr.ApproveDenied || kinds["g/c"] != hosterr.NotVisible || kinds["g/d"] != hosterr.Superseded || kinds["g/e"] != "" {
		t.Errorf("list explanations: %v", kinds)
	}

	// Code hosts: approvals failing in 2 projects (3 jobs), then 404 in one.
	_, body = e.do(t, "GET", "/admin/api/hosts", "", nil)
	var hl struct {
		Hosts []struct {
			ID       int64
			Failures []failureGroup `json:"failures"`
		}
	}
	_ = json.Unmarshal(body, &hl)
	var groups []failureGroup
	for _, x := range hl.Hosts {
		if x.ID == h.ID {
			groups = x.Failures
		}
	}
	if len(groups) != 2 || groups[0].Kind != hosterr.ApproveDenied || len(groups[0].Repos) != 2 || groups[0].Count != 3 ||
		groups[1].Kind != hosterr.NotVisible || groups[1].Repos[0].Repo != "g/c" {
		t.Fatalf("host failures: %s", body)
	}
	if r := groups[0].Repos[0]; r.Repo != "g/b" && r.Repo != "g/a" || r.Raw == "" || r.LastJob == 0 {
		t.Errorf("repo failure: %+v", r)
	}

	// Repositories: g/a is flagged, g/e (a non-host error) isn't.
	_, body = e.do(t, "GET", "/admin/api/repos", "", nil)
	var repos []repoView
	_ = json.Unmarshal(body, &repos)
	got := map[string]*repoFailure{}
	for _, r := range repos {
		got[r.Path] = r.HostError
	}
	if f := got["g/a"]; f == nil || f.Kind != hosterr.ApproveDenied || f.Count != 2 {
		t.Errorf("g/a: %+v (%s)", f, body)
	}
	if got["g/e"] != nil {
		t.Errorf("g/e has no code host error: %+v", got["g/e"])
	}
}
