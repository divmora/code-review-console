package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license/licensetest"
	"github.com/divmora/code-review-console/internal/hosts"
)

// Review jobs fetch the PR head (cross-file context) from the PR's
// repository with the job's own token: GitHub and GitLab by the PR's head
// ref, which also holds fork PRs.
func TestReviewCheckout(t *testing.T) {
	ctx := context.Background()
	s := testServer(t)
	gh := s.hosts.Enabled(hosts.GitHub)[0]
	ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}
	tgt := s.githubTarget(gh, 0, ref.Repo)
	secrets, err := tgt.secrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.checkout(ctx, tgt, ref, secrets)
	if c == nil || c.URL != "https://github.com/o/r.git" || len(c.Refs) != 1 || c.Refs[0] != "refs/pull/7/head" ||
		c.Username != "x-access-token" || c.Password != "t" {
		t.Errorf("github checkout: %+v", c)
	}

	base := strings.Repeat("b", 40)
	gone := false // the API answers 404
	gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gone || !strings.HasSuffix(r.URL.Path, "/merge_requests/4") {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"iid":4,"sha":"h","diff_refs":{"base_sha":%q,"head_sha":"h","start_sha":"s"}}`, base)
	}))
	defer gl.Close()
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, _ := config.Load("")
	cfg.GitLab = []config.GitLab{{BaseURL: gl.URL + "/gitlab", Token: "glpat", WebhookSecret: "s"}}
	cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
	cfg.Model = "m"
	s2, err := newHooked(t, cfg, &fakeExec{}, quiet, Deps{License: licensetest.Full(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.queue.Shutdown(ctx)
	h := s2.hosts.Enabled(hosts.GitLab)[0]
	ref = vcs.Ref{Platform: vcs.GitLab, Host: h.Host, Repo: "g/app", Number: 4}
	tgt = s2.gitlabTarget(h, ref.Repo)
	secrets, _ = tgt.secrets(ctx)
	c, _ = s2.checkout(ctx, tgt, ref, secrets)
	// The instance URL keeps its scheme and path prefix.
	if c == nil || c.URL != gl.URL+"/gitlab/g/app.git" || c.Refs[0] != "refs/merge-requests/4/head" || c.Username != "oauth2" || c.Password != "glpat" || c.Base != base {
		t.Errorf("gitlab checkout: %+v", c)
	}
	// Without the base commit the head is still fetched.
	gone = true
	if c, _ = s2.checkout(ctx, tgt, ref, secrets); c == nil || c.Refs[0] != "refs/merge-requests/4/head" || c.Base != "" {
		t.Errorf("gitlab checkout without the API: %+v", c)
	}

	// Cross-file context turned off: no checkout.
	cfg.Review = map[string]any{"cross_file": map[string]any{"enabled": false}}
	s3, err := newHooked(t, cfg, &fakeExec{}, quiet, Deps{License: licensetest.Full(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s3.queue.Shutdown(ctx)
	h = s3.hosts.Enabled(hosts.GitLab)[0]
	if c, _ := s3.checkout(ctx, s3.gitlabTarget(h, ref.Repo), ref, secrets); c != nil {
		t.Errorf("cross_file off: %+v", c)
	}
}

// Review tasks carry the checkout to the executor.
func TestReviewTaskHasCheckout(t *testing.T) {
	gl := httptest.NewServer(http.NotFoundHandler())
	defer gl.Close()
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, _ := config.Load("")
	cfg.GitLab = []config.GitLab{{BaseURL: gl.URL, Token: "glpat", WebhookSecret: "s"}}
	cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
	cfg.Model = "m"
	fx := &fakeExec{}
	s, err := newHooked(t, cfg, fx, quiet, Deps{License: licensetest.Full(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.queue.Shutdown(context.Background())
	h := s.hosts.Enabled(hosts.GitLab)[0]
	ref := vcs.Ref{Platform: vcs.GitLab, Host: h.Host, Repo: "g/app", Number: 4}
	if err := s.enqueueReview(s.gitlabTarget(h, ref.Repo), ref, reviewOpts{By: "admin@x"}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { fx.mu.Lock(); defer fx.mu.Unlock(); return len(fx.tasks) == 1 })
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if c := fx.tasks[0].Checkout; c == nil || c.Refs[0] != "refs/merge-requests/4/head" {
		t.Errorf("task checkout: %+v", c)
	}
}
