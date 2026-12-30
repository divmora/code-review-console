package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/divmora/code-review-console/internal/dashboards"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/learnings"
	"github.com/divmora/code-review-console/internal/secrets"
	"github.com/divmora/code-review-console/internal/settings"
	"github.com/divmora/code-review-console/internal/store"
	"github.com/divmora/code-review-console/internal/version"
)

// ui is the admin single-page app, built from web/ by `make web` before
// `go build` (the Dockerfile, GoReleaser and CI do). It isn't committed:
// a fresh checkout has only ui/.keep, and the panel then says to build it.
//
//go:embed all:ui
var uiFS embed.FS

var (
	uiIndex  = mustRead("ui/index.html")
	uiAssets = func() http.Handler {
		sub, err := fs.Sub(uiFS, "ui")
		if err != nil {
			panic(err)
		}
		return http.StripPrefix("/admin/", http.FileServerFS(filesOnly{sub}))
	}()
)

// filesOnly serves files and never lists a directory: opening one fails,
// so the file server answers 404 instead of an index of the bundle.
type filesOnly struct{ fs.FS }

func (f filesOnly) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	if st, err := file.Stat(); err != nil || st.IsDir() {
		_ = file.Close()
		return nil, fs.ErrNotExist
	}
	return file, nil
}

func mustRead(name string) []byte {
	b, err := uiFS.ReadFile(name)
	if err != nil {
		return uiMissing
	}
	return b
}

// uiMissing is served for the panel when the binary was built without the
// admin UI (go build from a checkout, before make web).
var uiMissing = []byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Admin UI not built</title></head>
<body><h1>The admin UI isn't in this build</h1><p>This binary was built without the admin panel's web app.
Run <code>make web</code> (needs Node.js) and then <code>make build</code>, or use a release binary or the Docker image.
The API and webhooks work without it.</p></body></html>`)

// uiCSP allows only the app's own files: no inline scripts or styles.
const uiCSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// pageCSP is uiCSP for the app page, plus a per-request nonce for the one
// <style> tag Radix adds to lock page scroll under dialogs (the page reads
// it from <meta name="csp-nonce">). Inline scripts stay forbidden.
func pageCSP(nonce string) string {
	return strings.Replace(uiCSP, "style-src 'self'", "style-src 'self' 'nonce-"+nonce+"'", 1)
}

// nonceMarker is the placeholder in the built index.html.
var nonceMarker = []byte("__CSP_NONCE__")

// Register mounts the admin routes.
func (a *Admin) Register(mux *http.ServeMux) {
	a.mux = mux // approved changes run through the same routes
	mux.HandleFunc("GET /admin", a.handlePage)
	// /admin/ and /admin/<section>/ (bookmarks, proxies and SSO return URLs
	// add the slash) go to the URL without it.
	mux.HandleFunc("GET /admin/{$}", a.dropSlash)
	for sec := range adminSections {
		mux.HandleFunc("GET /admin/"+sec+"/{$}", a.dropSlash)
	}
	// Each section has its own URL, so a reload stays on it. The page
	// itself picks the section from the path; for an unknown one it shows
	// "page not found" with the sidebar (status 404).
	mux.HandleFunc("GET /admin/{section}", func(w http.ResponseWriter, r *http.Request) {
		if !adminSections[r.PathValue("section")] {
			a.handlePageStatus(w, r, http.StatusNotFound)
			return
		}
		a.handlePage(w, r)
	})
	// Sign-out is POST only (CSRF); a typed or bookmarked GET /admin/logout
	// shows a page with a Sign out button.
	mux.HandleFunc("GET /admin/logout", a.handlePage)
	// signed-in is where signing in from another tab lands, after a save
	// found the session had ended (the first tab keeps its edits).
	mux.HandleFunc("GET /admin/signed-in", a.handlePage)
	// Change requests were called Approvals before 0.14 (issue #115).
	mux.HandleFunc("GET /admin/approvals", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/change-requests", http.StatusPermanentRedirect)
	})
	mux.HandleFunc("GET /admin/assets/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", uiCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(r.URL.Path, "/admin/assets/index-") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // content-hashed names
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		uiAssets.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /admin/login", a.handleLogin)
	mux.HandleFunc("GET /admin/callback", a.handleCallback)
	mux.HandleFunc("POST /admin/logout", a.handleLogout)
	mux.HandleFunc("GET /admin/api/me", a.requireAPI(a.apiMe))
	mux.HandleFunc("GET /admin/api/repos", a.requireAPI(a.apiListRepos))
	mux.HandleFunc("POST /admin/api/repos", a.requireAPI(a.apiCreateRepo))
	mux.HandleFunc("PUT /admin/api/repos/{id}", a.requireAPI(a.apiUpdateRepo))
	mux.HandleFunc("DELETE /admin/api/repos/{id}", a.requireAPI(a.apiDeleteRepo))
	mux.HandleFunc("POST /admin/api/repo-labels", a.requireAPI(a.apiRepoLabels))
	mux.HandleFunc("POST /admin/api/label-coverage", a.requireAPI(a.apiLabelCoverage))
	mux.HandleFunc("POST /admin/api/label-test", a.requireAPI(a.apiLabelTest))
	mux.HandleFunc("GET /admin/api/label-test", a.requireAPI(a.apiLabelTestResult))
	mux.HandleFunc("GET /admin/api/rules", a.requireAPI(a.apiListRules))
	mux.HandleFunc("POST /admin/api/rules", a.requireAPI(a.apiCreateRule))
	mux.HandleFunc("PUT /admin/api/rules/{id}", a.requireAPI(a.apiUpdateRule))
	mux.HandleFunc("DELETE /admin/api/rules/{id}", a.requireAPI(a.apiDeleteRule))
	mux.HandleFunc("GET /admin/api/webhooks", a.requireAPI(a.apiWebhooks))
	mux.HandleFunc("GET /admin/api/reviews", a.requireAPI(a.apiListReviews))
	mux.HandleFunc("POST /admin/api/reviews", a.requireAPI(a.apiReviewNow))
	mux.HandleFunc("GET /admin/api/reviews/{id}", a.requireAPI(a.apiGetReview))
	mux.HandleFunc("POST /admin/api/reviews/{id}/rerun", a.requireAPI(a.apiRerun))
	mux.HandleFunc("GET /admin/api/metrics", a.requireAPI(a.apiMetrics))
	mux.HandleFunc("GET /admin/api/repos/scores", a.requireAPI(a.apiRepoScores))
	mux.HandleFunc("GET /admin/api/impact", a.requireAPI(a.apiImpact))
	mux.HandleFunc("GET /admin/api/impact/export", a.requireAPI(a.apiImpactExport))
	mux.HandleFunc("GET /admin/api/learnings", a.requireAPI(a.apiListLearnings))
	mux.HandleFunc("POST /admin/api/learnings", a.requireAPI(a.apiCreateLearning))
	mux.HandleFunc("PUT /admin/api/learnings/{id}", a.requireAPI(a.apiUpdateLearning))
	mux.HandleFunc("DELETE /admin/api/learnings/{id}", a.requireAPI(a.apiDeleteLearning))
	mux.HandleFunc("GET /admin/api/hosts", a.requireAPI(a.apiListHosts))
	mux.HandleFunc("POST /admin/api/hosts", a.requireAPI(a.apiCreateHost))
	mux.HandleFunc("PUT /admin/api/hosts/{id}", a.requireAPI(a.apiUpdateHost))
	mux.HandleFunc("DELETE /admin/api/hosts/{id}", a.requireAPI(a.apiDeleteHost))
	mux.HandleFunc("POST /admin/api/hosts/{id}/test", a.requireAPI(a.apiTestHost))
	mux.HandleFunc("POST /admin/api/hosts/{id}/renew", a.requireAPI(a.apiRenewHost))
	mux.HandleFunc("POST /admin/api/hosts/{id}/webhooks", a.requireAPI(a.apiCreateWebhook))
	mux.HandleFunc("PUT /admin/api/webhooks/{wid}", a.requireAPI(a.apiUpdateWebhook))
	mux.HandleFunc("DELETE /admin/api/webhooks/{wid}", a.requireAPI(a.apiDeleteWebhook))
	mux.HandleFunc("GET /admin/api/dashboards", a.requireAPI(a.apiListDashboards))
	mux.HandleFunc("GET /admin/api/dashboards/match", a.requireAPI(a.apiMatchDashboard))
	mux.HandleFunc("POST /admin/api/dashboards", a.requireAPI(a.apiCreateDashboard))
	mux.HandleFunc("PUT /admin/api/dashboards/{id}", a.requireAPI(a.apiUpdateDashboard))
	mux.HandleFunc("DELETE /admin/api/dashboards/{id}", a.requireAPI(a.apiDeleteDashboard))
	mux.HandleFunc("POST /admin/api/dashboards/{id}/token", a.requireAPI(a.apiRotateDashboardToken))
	mux.HandleFunc("POST /admin/api/hosts/{id}/credentials", a.requireAPI(a.apiCreateCredential))
	mux.HandleFunc("PUT /admin/api/credentials/{cid}", a.requireAPI(a.apiUpdateCredential))
	mux.HandleFunc("DELETE /admin/api/credentials/{cid}", a.requireAPI(a.apiDeleteCredential))
	mux.HandleFunc("POST /admin/api/credentials/{cid}/test", a.requireAPI(a.apiTestCredential))
	mux.HandleFunc("POST /admin/api/credentials/{cid}/renew", a.requireAPI(a.apiRenewCredential))
	mux.HandleFunc("GET /admin/api/settings", a.requireAPI(a.apiGetSettings))
	mux.HandleFunc("PUT /admin/api/settings", a.requireAPI(a.apiPutSettings))
	mux.HandleFunc("GET /admin/api/tuning", a.requireAPI(a.apiGetTuning))
	mux.HandleFunc("PUT /admin/api/tuning", a.requireAPI(a.apiPutTuning))
	mux.HandleFunc("GET /admin/api/audit", a.requireAPI(a.apiAudit))
	mux.HandleFunc("GET /admin/api/audit/export", a.requireAPI(a.apiAuditExport))
	mux.HandleFunc("GET /admin/api/setup", a.requireAPI(a.apiSetup))
	mux.HandleFunc("GET /admin/api/models", a.requireAPI(a.apiListModels))
	mux.HandleFunc("PUT /admin/api/models/{name}", a.requireAPI(a.apiPutModel))
	mux.HandleFunc("DELETE /admin/api/models/{name}", a.requireAPI(a.apiDeleteModel))
	mux.HandleFunc("PUT /admin/api/model-choice", a.requireAPI(a.apiPutModelChoice))
	mux.HandleFunc("GET /admin/api/sessions", a.requireAPI(a.apiListSessions))
	mux.HandleFunc("DELETE /admin/api/sessions/{id}", a.requireAPI(a.apiDeleteSession))
	mux.HandleFunc("POST /admin/api/sessions/end-others", a.requireAPI(a.apiEndOtherSessions))
	mux.HandleFunc("GET /admin/api/executor", a.requireAPI(a.apiGetExecutor))
	mux.HandleFunc("PUT /admin/api/executor", a.requireAPI(a.apiPutExecutor))
	mux.HandleFunc("GET /admin/api/license", a.requireAPI(a.apiGetLicense))
	mux.HandleFunc("PUT /admin/api/license", a.requireAPI(a.apiPutLicense))
	mux.HandleFunc("GET /admin/api/approvals", a.requireAPI(a.apiListApprovals))
	mux.HandleFunc("POST /admin/api/approvals/{id}/approve", a.requireAPI(a.apiApprove))
	mux.HandleFunc("POST /admin/api/approvals/{id}/reject", a.requireAPI(a.apiReject))
	mux.HandleFunc("POST /admin/api/approvals/{id}/cancel", a.requireAPI(a.apiCancel))
}

// adminSections are the admin UI's pages (see the routes in web/src/App.tsx).
var adminSections = map[string]bool{"setup": true, "repositories": true, "reviews": true, "impact": true, "dashboards": true, "learnings": true, "hosts": true, "rules": true, "webhooks": true, "settings": true, "audit": true, "license": true, "models": true, "executor": true, "change-requests": true}

// dropSlash redirects to the same URL without the trailing slash, keeping
// the query string.
func (a *Admin) dropSlash(w http.ResponseWriter, r *http.Request) {
	u := *r.URL
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path == "" {
		u.Path = "/admin"
	}
	http.Redirect(w, r, u.RequestURI(), http.StatusPermanentRedirect)
}

func (a *Admin) handlePage(w http.ResponseWriter, r *http.Request) {
	a.handlePageStatus(w, r, http.StatusOK)
}

func (a *Admin) handlePageStatus(w http.ResponseWriter, r *http.Request, status int) {
	if _, ok := a.session(r); !ok {
		http.Redirect(w, r, "/admin/login?next="+url.QueryEscape(r.URL.Path), http.StatusFound)
		return
	}
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "nonce", http.StatusInternalServerError)
		return
	}
	nonce := base64.RawURLEncoding.EncodeToString(b)
	noStore(w)
	w.Header().Set("Content-Security-Policy", pageCSP(nonce))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(bytes.Replace(uiIndex, nonceMarker, []byte(nonce), 1))
}

func (a *Admin) apiMe(w http.ResponseWriter, r *http.Request, s *store.Session) {
	eff := a.settings().Get(r.Context())
	// Setup progress drives the sidebar badge and the first-run redirect.
	setup := map[string]any{"complete": true}
	if st, err := a.setup(r.Context()); err == nil {
		setup = map[string]any{"complete": st.Complete, "done": st.Done, "total": st.Total}
	} else {
		a.logger.Warn("setup status unavailable", "error", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"email": s.Email, "name": firstNonEmpty(s.Name, s.Email), "expires": s.Expires, "csrf": s.CSRF, "version": version.Version, "license": a.Lic.Status(), "free_retention_days": license.FreeRetentionDays, "profiles": a.profileNames(r), "allowlist": eff.Allowlist, "require_reviewer": eff.RequireReviewer,
		"setup": setup, "reviews_paused": a.reviewsPaused(), "role": s.Role, "pending_approvals": a.pendingFor(r.Context(), s), "expiry_warnings": a.expiryWarnings(r.Context()),
	})
}

// repoView is a repository plus its effective state.
type repoView struct {
	store.Repo
	Effective store.Access `json:"effective"`
	// Credential is the host credential the repository uses (issue #136);
	// nil for the host's own.
	Credential *repoCredential `json:"credential,omitempty"`
	// Dashboards are the dashboards that pick this repository out, by
	// attachment or pattern (issue #155); those with every repository
	// aren't listed.
	Dashboards []repoDashboard `json:"dashboards,omitempty"`
	// HostError is the code host error the repository's reviews hit most
	// in the last week (issue #190); nil when none.
	HostError *repoFailure `json:"host_error,omitempty"`
	// IfRemoved is whether it would still be reviewed after Remove, when
	// it reappears as Inherit with no settings of its own (issue #180).
	IfRemoved removedView `json:"if_removed"`
}

type repoDashboard struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	Title string `json:"title"`
	// Attached: the dashboard lists the repository itself and none of its
	// patterns covers it, so removing the repository takes it off for good.
	Attached bool `json:"attached,omitempty"`
}

type removedView struct {
	Enabled bool   `json:"enabled"`
	Source  string `json:"source"`
}

func (a *Admin) view(ctx context.Context, repos []store.Repo) ([]repoView, error) {
	rules, err := a.store.ListRules(ctx)
	if err != nil {
		return nil, err
	}
	eff := a.settings().Runtime(ctx)
	if !a.Lic.Has(license.Rules) {
		rules = nil // group and pattern rules are a paid feature
	}
	type scoped struct {
		d        repoDashboard
		scope    dashboards.Scope
		patterns dashboards.Scope // the patterns alone: what survives a removal
		attached map[int64]bool
	}
	var ds []scoped
	if list, err := a.dashboards().List(ctx); err == nil {
		for _, d := range list {
			if !d.AllRepos && d.ID != 0 {
				x := scoped{repoDashboard{ID: d.ID, Slug: d.Slug, Title: d.Title}, dashboards.ScopeOf(d),
					dashboards.ScopeOf(dashboards.Dashboard{Patterns: d.Patterns}), map[int64]bool{}}
				for _, r := range d.Repos {
					x.attached[r.ID] = true
				}
				ds = append(ds, x)
			}
		}
	}
	fails := a.recentFailures(ctx)
	out := make([]repoView, 0, len(repos))
	for _, r := range repos {
		v := repoView{Repo: r, Effective: store.Resolve(r, rules, eff.Base()), Credential: a.credentialOf(r)}
		gone := store.Resolve(store.Repo{Platform: r.Platform, Host: r.Host, Path: r.Path, Mode: store.ModeInherit}, rules, eff.Base())
		v.IfRemoved = removedView{Enabled: gone.Enabled, Source: gone.Source}
		v.HostError = fails.repos[strings.ToLower(r.Platform+":"+r.Host+":"+r.Path)]
		for _, x := range ds {
			if x.scope.Covers(r.Platform, r.Host, r.Path) {
				d := x.d
				d.Attached = x.attached[r.ID] && !x.patterns.Covers(r.Platform, r.Host, r.Path)
				v.Dashboards = append(v.Dashboards, d)
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func (a *Admin) writeRepo(w http.ResponseWriter, r *http.Request, status int, repo *store.Repo) {
	v, err := a.view(r.Context(), []store.Repo{*repo})
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, status, v[0])
}

func (a *Admin) apiListRepos(w http.ResponseWriter, r *http.Request, s *store.Session) {
	repos, err := a.store.ListRepos(r.Context())
	if err != nil {
		a.serverError(w, err)
		return
	}
	v, err := a.view(r.Context(), repos)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

var (
	pathRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]+(/[A-Za-z0-9_.\-]+)+$`)
	hostRe = regexp.MustCompile(`^[A-Za-z0-9.\-]+(:[0-9]+)?$`)
)

// validPath accepts owner/repo or group/sub/project, without "." or ".."
// segments.
func validPath(p string) bool {
	if !pathRe.MatchString(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if strings.Trim(seg, ".") == "" {
			return false
		}
	}
	return true
}

type createReq struct {
	Platform string `json:"platform"`
	Host     string `json:"host"`
	Path     string `json:"path"`
	Mode     string `json:"mode"`
}

// platformNames are the platforms repositories, rules and learnings can
// be on, as the admin panel names them.
var platformNames = map[string]string{hosts.GitHub: "GitHub", hosts.GitLab: "GitLab", hosts.Bitbucket: "Bitbucket"}

// publicHosts are each platform's public web host.
var publicHosts = map[string]string{hosts.GitHub: "github.com", hosts.GitLab: "gitlab.com", hosts.Bitbucket: "bitbucket.org"}

// target validates platform and host against the configured code hosts
// (issue #182): a repository, rule or learning on a host the console has
// no code host for never gets a webhook, so it is refused instead of
// being saved to do nothing. An empty host is the platform's only
// configured host, or its public host when it has none (then refused
// unless that is configured). Disabled hosts count as configured: turning
// one back on makes them work. With no host registry only the syntax is
// checked.
func (a *Admin) target(platform, host string) (string, string, error) {
	name, ok := platformNames[platform]
	if !ok {
		return "", "", errors.New("platform must be github, gitlab or bitbucket")
	}
	host = strings.ToLower(strings.TrimSpace(host))
	var configured []string
	if a.Hosts != nil {
		for _, h := range a.Hosts.All() {
			if h.Platform == platform {
				configured = append(configured, strings.ToLower(h.Host))
			}
		}
	}
	if host == "" {
		switch len(configured) {
		case 0:
			host = publicHosts[platform]
		case 1:
			host = configured[0]
		default:
			return "", "", fmt.Errorf("pick a host: %s has %d code hosts (%s)", name, len(configured), strings.Join(configured, ", "))
		}
	}
	if !hostRe.MatchString(host) {
		return "", "", errors.New("host must be a host name, such as " + publicHosts[platform])
	}
	if a.Hosts == nil || slices.Contains(configured, host) {
		return platform, host, nil
	}
	if len(configured) == 0 {
		return "", "", fmt.Errorf("no %s code host is configured: add %s under Code hosts first, or it never sends a webhook", name, host)
	}
	return "", "", fmt.Errorf("%s is not a configured %s code host (%s): add it under Code hosts first, or it never sends a webhook", host, name, strings.Join(configured, ", "))
}

func (a *Admin) apiCreateRepo(w http.ResponseWriter, r *http.Request, s *store.Session) {
	var req createReq
	if !decode(w, r, &req) {
		return
	}
	req.Path = strings.Trim(strings.TrimSpace(req.Path), "/")
	platform, host, err := a.target(req.Platform, req.Host)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	req.Platform, req.Host = platform, host
	if !validPath(req.Path) || (req.Platform != hosts.GitLab && strings.Count(req.Path, "/") != 1) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": map[string]string{
			hosts.GitHub:    "use owner/repo for GitHub",
			hosts.GitLab:    "use group/[subgroup/]project for GitLab",
			hosts.Bitbucket: "use workspace/repo for Bitbucket",
		}[req.Platform]})
		return
	}
	if req.Mode == "" {
		req.Mode = store.ModeEnabled
	}
	if !store.ValidMode(req.Mode) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode must be inherit, enabled or disabled"})
		return
	}
	repo, err := a.store.CreateRepo(r.Context(), req.Platform, req.Host, req.Path, req.Mode, s.Email)
	if errors.Is(err, store.ErrDuplicate) && repo != nil {
		// Already listed: change nothing, and give the dialog the
		// repository so it can offer to open it (issue #181).
		v, err := a.view(r.Context(), []store.Repo{*repo})
		if err != nil {
			a.serverError(w, err)
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": repo.Path + " is already listed (" + modeLabel(repo.Mode) + ")",
			"repo":  v[0],
		})
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.writeRepo(w, r, http.StatusCreated, repo)
}

// modeLabel is a repository's reviews mode as the Repositories page shows it.
func modeLabel(mode string) string {
	switch mode {
	case store.ModeEnabled:
		return "Enabled"
	case store.ModeDisabled:
		return "Disabled"
	}
	return "Inherit from rules"
}

type updateReq struct {
	Mode     string           `json:"mode"`
	Settings config.Overrides `json:"settings"`
}

func (a *Admin) knownProfiles(ctx context.Context) map[string]bool {
	profiles := map[string]bool{}
	names, err := a.models().Names(ctx)
	if err != nil {
		a.logger.Warn("model profiles", "error", err)
	}
	for _, p := range names {
		profiles[p] = true
	}
	return profiles
}

func (a *Admin) apiUpdateRepo(w http.ResponseWriter, r *http.Request, s *store.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	var req updateReq
	if !decode(w, r, &req) {
		return
	}
	if !store.ValidMode(req.Mode) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode must be inherit, enabled or disabled"})
		return
	}
	if err := req.Settings.Validate(a.knownProfiles(r.Context())); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := a.checkCLIFeatures(r.Context(), &req.Settings); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	repo, err := a.store.UpdateRepo(r.Context(), id, req.Mode, req.Settings, s.Email)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.logger.Info("admin updated repository", "by", s.Email, "repo", repo.Platform+":"+repo.Host+"/"+repo.Path, "mode", repo.Mode)
	a.writeRepo(w, r, http.StatusOK, repo)
}

func (a *Admin) apiDeleteRepo(w http.ResponseWriter, r *http.Request, s *store.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	if err := a.store.DeleteRepo(r.Context(), id, s.Email); errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	} else if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (a *Admin) apiListRules(w http.ResponseWriter, r *http.Request, s *store.Session) {
	rules, err := a.store.ListRules(r.Context())
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rules)
}

type ruleReq struct {
	Platform        string           `json:"platform"`
	Host            string           `json:"host"`
	Pattern         string           `json:"pattern"`
	Enabled         *bool            `json:"enabled"`
	RequireReviewer *bool            `json:"require_reviewer"`
	SkipBranchSync  *bool            `json:"skip_branch_sync"`
	ScoreLabels     *bool            `json:"score_labels"`
	CommitStatus    *bool            `json:"commit_status"`
	Approve         *bool            `json:"approve"`
	Settings        config.Overrides `json:"settings"`
}

func (a *Admin) apiCreateRule(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if !a.require(w, license.Rules) {
		return
	}
	var req ruleReq
	if !decode(w, r, &req) {
		return
	}
	platform, host, err := a.target(req.Platform, req.Host)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	pattern, err := store.NormalizePattern(req.Pattern)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := req.Settings.Validate(a.knownProfiles(r.Context())); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := a.checkCLIFeatures(r.Context(), &req.Settings); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	rule, err := a.store.CreateRule(r.Context(), store.Rule{Platform: platform, Host: host, Pattern: pattern, Enabled: req.Enabled,
		RequireReviewer: req.RequireReviewer, SkipBranchSync: req.SkipBranchSync, ScoreLabels: req.ScoreLabels,
		CommitStatus: req.CommitStatus, Approve: req.Approve, Settings: req.Settings}, s.Email)
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.logger.Info("admin saved rule", "by", s.Email, "rule", platform+":"+host+"/"+pattern)
	writeJSON(w, http.StatusCreated, rule)
}

type ruleUpdateReq struct {
	Enabled         *bool            `json:"enabled"`
	RequireReviewer *bool            `json:"require_reviewer"`
	SkipBranchSync  *bool            `json:"skip_branch_sync"`
	ScoreLabels     *bool            `json:"score_labels"`
	CommitStatus    *bool            `json:"commit_status"`
	Approve         *bool            `json:"approve"`
	Settings        config.Overrides `json:"settings"`
}

func (a *Admin) apiUpdateRule(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if !a.require(w, license.Rules) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	var req ruleUpdateReq
	if !decode(w, r, &req) {
		return
	}
	if err := req.Settings.Validate(a.knownProfiles(r.Context())); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := a.checkCLIFeatures(r.Context(), &req.Settings); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	rule, err := a.store.UpdateRule(r.Context(), id, store.Rule{Enabled: req.Enabled, RequireReviewer: req.RequireReviewer,
		SkipBranchSync: req.SkipBranchSync, ScoreLabels: req.ScoreLabels, CommitStatus: req.CommitStatus, Approve: req.Approve, Settings: req.Settings}, s.Email)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "rule not found"})
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.logger.Info("admin updated rule", "by", s.Email, "rule", rule.Platform+":"+rule.Host+"/"+rule.Pattern)
	writeJSON(w, http.StatusOK, rule)
}

func (a *Admin) apiDeleteRule(w http.ResponseWriter, r *http.Request, s *store.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	if err := a.store.DeleteRule(r.Context(), id, s.Email); errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "rule not found"})
		return
	} else if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (a *Admin) apiGetSettings(w http.ResponseWriter, r *http.Request, s *store.Session) {
	writeJSON(w, http.StatusOK, a.settings().Get(r.Context()))
}

// settingsReq is the full set of settings; every save writes all of them.
type settingsReq struct {
	Allowlist             bool             `json:"allowlist"`
	RequireReviewer       bool             `json:"require_reviewer"`
	ReviewDefaults        config.Overrides `json:"review_defaults"`
	SkipBranchSync        bool             `json:"skip_branch_sync"`
	SyncSourceBranches    []string         `json:"sync_source_branches"`
	ScoreLabels           bool             `json:"score_labels"`
	CommitStatus          bool             `json:"commit_status"`
	Approve               bool             `json:"approve"`
	ApproveBlock          string           `json:"approve_block"`
	ApproveMinScore       int              `json:"approve_min_score"`
	ApproveMinSecurity    *int             `json:"approve_min_security_score"` // nil: 50
	ApproveWithdraw       *bool            `json:"approve_withdraw"`           // nil: on
	ApproveUnused         bool             `json:"approve_unused_deletions"`
	ReviewRetentionDays   int              `json:"review_retention_days"`
	LearningsEnabled      bool             `json:"learnings_enabled"`
	DailyTokenBudget      int64            `json:"daily_token_budget"`
	RepoDailyTokenBudget  int64            `json:"repo_daily_token_budget"`
	LearningsAutoActivate bool             `json:"learnings_auto_activate"`
	WebhookRetentionDays  int              `json:"webhook_retention_days"`
	DashboardEnabled      bool             `json:"dashboard_enabled"`
	HideRepos             bool             `json:"hide_repos"`
	DashboardTitle        string           `json:"dashboard_title"`
	CommandAccess         string           `json:"command_access"`
	SessionIdleMinutes    *int             `json:"session_idle_minutes"`
}

func intOr(v, def int) *int {
	if v == 0 {
		v = def
	}
	return &v
}

func cleanList(in []string) []string {
	out := []string{}
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (a *Admin) apiPutSettings(w http.ResponseWriter, r *http.Request, s *store.Session) {
	var req settingsReq
	if !decode(w, r, &req) {
		return
	}
	st := settings.Stored{
		Allowlist: &req.Allowlist, RequireReviewer: &req.RequireReviewer, ReviewDefaults: req.ReviewDefaults,
		SkipBranchSync: &req.SkipBranchSync, SyncSourceBranches: cleanList(req.SyncSourceBranches),
		ScoreLabels: &req.ScoreLabels, CommitStatus: &req.CommitStatus,
		Approve: &req.Approve, ApproveBlock: strings.ToLower(strings.TrimSpace(req.ApproveBlock)), ApproveMinScore: &req.ApproveMinScore,
		ApproveMinSecurityScore: req.ApproveMinSecurity, ApproveWithdraw: req.ApproveWithdraw, ApproveUnusedDeletions: &req.ApproveUnused,
		LearningsEnabled: &req.LearningsEnabled, LearningsAutoActivate: &req.LearningsAutoActivate,
		DailyTokenBudget: &req.DailyTokenBudget, RepoDailyTokenBudget: &req.RepoDailyTokenBudget,
		ReviewRetentionDays: intOr(req.ReviewRetentionDays, 180), WebhookRetentionDays: intOr(req.WebhookRetentionDays, 14),
		DashboardEnabled: &req.DashboardEnabled, HideRepos: &req.HideRepos, DashboardTitle: strings.TrimSpace(req.DashboardTitle),
		CommandAccess: req.CommandAccess, SessionIdleMinutes: req.SessionIdleMinutes,
	}
	if st.ApproveMinSecurityScore == nil {
		sec := settings.DefaultApproveMinSecurityScore
		st.ApproveMinSecurityScore = &sec
	}
	if st.SessionIdleMinutes == nil {
		idle := settings.DefaultSessionIdleMinutes
		st.SessionIdleMinutes = &idle
	}
	if st.DashboardTitle == "" {
		st.DashboardTitle = "Code review"
	}
	if err := st.Validate(a.knownProfiles(r.Context()), true); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := a.checkCLIFeatures(r.Context(), &st.ReviewDefaults); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.ApproveUnused {
		if err := a.requireCLI(r.Context(), cliNeed{"approvals with unused deleted files", config.DeletionsCLIVersion}); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	before := a.legacyDashboard(r.Context())
	eff, err := a.settings().Put(r.Context(), st, s.Email)
	if err != nil {
		a.serverError(w, err)
		return
	}
	a.syncDefaultDashboard(r.Context(), before, s.Email)
	a.logger.Info("admin saved settings", "by", s.Email, "allowlist", eff.Allowlist, "require_reviewer", eff.RequireReviewer,
		"dashboard", eff.DashboardEnabled, "hide_repos", eff.HideRepos)
	writeJSON(w, http.StatusOK, eff)
}

// apiWebhooks lists webhook deliveries, newest first, with counts by
// outcome for the last 24 hours.
func (a *Admin) apiWebhooks(w http.ResponseWriter, r *http.Request, s *store.Session) {
	q := r.URL.Query()
	f := store.WebhookFilter{Platform: q.Get("platform"), Project: strings.TrimSpace(q.Get("project")), Outcome: q.Get("outcome"),
		Endpoint: strings.TrimSpace(q.Get("endpoint")), Limit: 100}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && n <= 500 {
		f.Limit = n
	}
	if id, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && id > 0 {
		f.BeforeID = id
	}
	events, err := a.store.ListWebhookEvents(r.Context(), f)
	if err != nil {
		a.serverError(w, err)
		return
	}
	counts, err := a.store.CountWebhookEvents(r.Context(), time.Now().Add(-24*time.Hour))
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "counts_24h": counts})
}

// auditFilter reads the audit log filters from the query string: actor,
// action (host.* for a prefix), target, q (search), from and to (dates or
// RFC 3339 times; a date "to" includes that day), before (an entry ID, to
// page back) and limit.
func auditFilter(r *http.Request) store.AuditFilter {
	q := r.URL.Query()
	f := store.AuditFilter{Actor: strings.TrimSpace(q.Get("actor")), Action: strings.TrimSpace(q.Get("action")),
		Target: strings.TrimSpace(q.Get("target")), Query: strings.TrimSpace(q.Get("q")), From: parseDay(q.Get("from")), Limit: 100}
	if to := parseDay(q.Get("to")); !to.IsZero() {
		if len(q.Get("to")) == 10 {
			to = to.Add(24 * time.Hour)
		}
		f.To = to
	}
	if id, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && id > 0 {
		f.BeforeID = id
	}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && n <= 1000 {
		f.Limit = n
	}
	return f
}

// apiAudit is one page of the audit log, newest first; next is the
// "before" for the following page (0 at the end).
func (a *Admin) apiAudit(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if !a.require(w, license.Audit) {
		return
	}
	f := auditFilter(r)
	entries, err := a.store.SearchAudit(r.Context(), f)
	if err != nil {
		a.serverError(w, err)
		return
	}
	var next int64
	if len(entries) == f.Limit {
		next = entries[len(entries)-1].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "next": next})
}

// maxAuditExport bounds one export.
const maxAuditExport = 100000

// apiAuditExport downloads the filtered audit log as CSV or JSON Lines,
// newest first, up to maxAuditExport entries.
func (a *Admin) apiAuditExport(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if !a.require(w, license.Audit) {
		return
	}
	format := r.URL.Query().Get("format")
	if format != "csv" && format != "jsonl" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "format: want csv or jsonl"})
		return
	}
	f := auditFilter(r)
	f.Limit, f.BeforeID = 1000, 0
	name := "audit-" + time.Now().UTC().Format("20060102-150405") + "." + format
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "application/x-ndjson")
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	cw := csv.NewWriter(w)
	if format == "csv" {
		_ = cw.Write([]string{"id", "at", "actor", "action", "target", "ip", "user_agent", "detail"})
	}
	enc := json.NewEncoder(w)
	written := 0
	for written < maxAuditExport {
		page, err := a.store.SearchAudit(r.Context(), f)
		if err != nil {
			a.logger.Error("audit export failed", "error", err)
			return // headers are sent: the download ends short
		}
		for _, e := range page {
			if format == "csv" {
				_ = cw.Write([]string{strconv.FormatInt(e.ID, 10), e.At.UTC().Format(time.RFC3339), csvSafe(e.Actor), csvSafe(e.Action), csvSafe(e.Target), e.IP, csvSafe(e.UserAgent), csvSafe(string(e.Detail))})
			} else {
				_ = enc.Encode(e)
			}
		}
		written += len(page)
		if len(page) < f.Limit {
			break
		}
		f.BeforeID = page[len(page)-1].ID
	}
	cw.Flush()
	_ = a.store.Audit(r.Context(), s.Email, "audit.export", "admin", map[string]any{"format": format, "entries": written,
		"filter": map[string]any{"actor": f.Actor, "action": f.Action, "target": f.Target, "q": f.Query}})
}

// csvSafe keeps a spreadsheet from running a value as a formula.
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return false
	}
	return true
}

func (a *Admin) serverError(w http.ResponseWriter, err error) {
	a.logger.Error("admin request failed", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

// ---- code hosts ----

// hostView is a host as the admin UI sees it: settings, which secrets are
// set (never their values), and where to point the webhook.
type hostView struct {
	ID       int64          `json:"id"`
	Platform string         `json:"platform"`
	Host     string         `json:"host"`
	BaseURL  string         `json:"base_url"`
	Name     string         `json:"name"`
	Enabled  bool           `json:"enabled"`
	Settings hosts.Settings `json:"settings"`
	Secrets  hosts.Status   `json:"secrets"`
	// Webhooks have their own URL and secrets (added in the admin panel).
	Webhooks []webhookView `json:"webhooks"`
	Events   []string      `json:"events"`
	// IssueEvents is the optional event that labels issues ("" when the
	// platform's issues have no labels).
	IssueEvents string `json:"issue_events,omitempty"`
	// CommentWarning is set when verified deliveries arrive but no comment
	// events do, so @bot commands and learnings would fail silently.
	CommentWarning string `json:"comment_warning,omitempty"`
	// Licensed is false for a host the license does not cover (a second
	// host on a platform without the hosts feature): it is not used.
	Licensed bool `json:"licensed"`
	// TokenExpiry is what the code host says about the token's expiry
	// (nil until it has been checked).
	TokenExpiry *hosts.TokenExpiry `json:"token_expiry,omitempty"`
	// Check is the latest check of the credentials: the identity lookup at
	// start (and after host changes), or the Test button.
	Check *hosts.Check `json:"check,omitempty"`
	// Mention is the handle @bot commands use on this host ("" while the
	// token user is unknown and no bot name is set); MentionSource says
	// where it comes from: "host" (bot name), "settings" (Tuning) or
	// "token" (the token user).
	Mention       string `json:"mention,omitempty"`
	MentionSource string `json:"mention_source,omitempty"`
	// Change says what a save with a new token changed (issue #213).
	Change *tokenChange `json:"change,omitempty"`
	// Renewal is the token's automatic renewal (GitLab, issue #214).
	Renewal *renewalView `json:"renewal,omitempty"`
	// Credentials are used instead of the host's own token for the
	// repositories their patterns cover (issue #136).
	Credentials []credentialView `json:"credentials"`
	// Failures are the last week's code host errors in reviews, by kind,
	// with the repositories they hit (issue #190).
	Failures []failureGroup `json:"failures"`
}

var hookEvents = map[string][]string{
	hosts.GitHub:    {"Pull requests", "Issue comments", "Pull request review comments"},
	hosts.GitLab:    {"Merge request events", "Comments"},
	hosts.Bitbucket: {"Pull request: Created", "Updated", "Merged", "Declined", "Comment created"},
}

// issueEvents are the optional webhook events that let the console label
// issues (issue #221). Bitbucket issues have no labels.
var issueEvents = map[string]string{hosts.GitHub: "Issues", hosts.GitLab: "Issues events"}

// hostStats is what the delivery history says about hosts and webhooks.
type hostStats struct {
	hosts     map[string]store.HostHookStats     // by "platform:host"
	endpoints map[string]store.EndpointHookStats // by webhook ID
	// renewals are the token renewals by token key (issue #214).
	renewals map[string]store.TokenRenewal
}

func (a *Admin) viewHost(ctx context.Context, h hosts.Host, stats hostStats) hostView {
	v := hostView{ID: h.ID, Platform: h.Platform, Host: h.Host, BaseURL: h.BaseURL, Name: h.Name, Enabled: h.Enabled,
		Settings: h.Settings, Secrets: h.SecretStatus(), Webhooks: []webhookView{},
		Events: hookEvents[h.Platform], IssueEvents: issueEvents[h.Platform], Licensed: !h.Enabled || a.Hosts.Active(h)}
	v.Credentials, v.Failures = []credentialView{}, []failureGroup{}
	for _, c := range a.Hosts.Credentials(h.ID) {
		v.Credentials = append(v.Credentials, a.viewCredential(ctx, h, c, stats.renewals))
	}
	for _, e := range a.Hosts.Endpoints(h.ID) {
		wv := a.viewWebhook(h.Platform, e)
		if st, ok := stats.endpoints[e.ID]; ok {
			wv.Deliveries = &st
		}
		v.Webhooks = append(v.Webhooks, wv)
	}
	if h.Enabled {
		v.CommentWarning = commentWarning(h, stats.hosts[h.Platform+":"+h.Host])
	}
	if e, ok := a.Hosts.TokenExpiryOf(h.ID); ok {
		v.TokenExpiry = &e
	}
	v.Renewal = a.viewRenewal(h, stats.renewals)
	if c, ok := a.Hosts.CheckOf(h.ID); ok {
		v.Check = &c
	}
	switch {
	case h.BotName != "":
		v.Mention, v.MentionSource = h.BotName, "host"
	case a.tuning().Get(ctx).BotName != "":
		v.Mention, v.MentionSource = a.tuning().Get(ctx).BotName, "settings"
	case v.Check != nil && v.Check.User != "":
		v.Mention, v.MentionSource = v.Check.User, "token"
	}
	return v
}

// hookStats returns delivery stats by host and by webhook, the counts for
// the last 24 hours (empty on error: they are a hint, not a reason to fail
// the page).
func (a *Admin) hookStats(ctx context.Context) hostStats {
	out := hostStats{hosts: map[string]store.HostHookStats{}, endpoints: map[string]store.EndpointHookStats{}, renewals: a.renewals(ctx)}
	list, err := a.store.HookStats(ctx)
	if err != nil {
		a.logger.Warn("webhook stats unavailable", "error", err)
		return out
	}
	for _, s := range list {
		out.hosts[s.Platform+":"+s.Host] = s
	}
	eps, err := a.store.EndpointHookStats(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		a.logger.Warn("webhook stats unavailable", "error", err)
		return out
	}
	for _, s := range eps {
		out.endpoints[s.Endpoint] = s
	}
	return out
}

// commentWarning explains why comment events are missing for a host that
// does receive webhooks: a GitLab system hook never sends them, and other
// hooks need the comment events switched on.
func commentWarning(h hosts.Host, s store.HostHookStats) string {
	if s.Verified == 0 || s.Comments > 0 {
		return ""
	}
	bot := "@" + h.BotName
	if h.BotName == "" {
		bot = "@bot"
	}
	effect := bot + " commands and learnings from replies won't work"
	switch h.Platform {
	case hosts.GitLab:
		if s.SystemHook == s.Verified {
			return "Only system hook deliveries so far. GitLab system hooks don't send comments, so " + effect +
				". Add a group or project webhook with Comments (Manage webhooks gives it its own URL)."
		}
		return "No comment events received yet, so " + effect + ". Turn on Comments on the group or project webhook."
	case hosts.GitHub:
		return "No comment events received yet, so " + effect + ". Subscribe the webhook or GitHub App to Issue comment and Pull request review comment."
	case hosts.Bitbucket:
		return "No comment events received yet, so " + effect + ". Turn on the Comment created trigger on the webhook."
	}
	return ""
}

// webhookView is a webhook endpoint as the admin UI sees it: its URL and
// which secrets are set, never their values.
type webhookView struct {
	ID        string               `json:"id"`
	HostID    int64                `json:"host_id"`
	Name      string               `json:"name"`
	Enabled   bool                 `json:"enabled"`
	URL       string               `json:"url"`
	Secrets   hosts.EndpointStatus `json:"secrets"`
	CreatedAt time.Time            `json:"created_at"`
	CreatedBy string               `json:"created_by"`
	// AcceptSecretToken and Accepts: what this webhook takes ("signature",
	// "signature or secret token", "secret token").
	AcceptSecretToken bool   `json:"accept_secret_token"`
	Accepts           string `json:"accepts"`
	// Deliveries: the latest delivery on this URL and the last 24 hours'
	// counts (nil when none is in the history).
	Deliveries *store.EndpointHookStats `json:"deliveries,omitempty"`
}

func (a *Admin) viewWebhook(platform string, e hosts.Endpoint) webhookView {
	v := webhookView{ID: e.ID, HostID: e.HostID, Name: e.Name, Enabled: e.Enabled, URL: a.cfg.BaseURL + e.Path(platform),
		Secrets: e.SecretStatus(), CreatedAt: e.CreatedAt, CreatedBy: e.CreatedBy, AcceptSecretToken: e.AcceptSecretToken, Accepts: "secret token"}
	switch {
	case platform != hosts.GitLab:
		v.Accepts = "signature" // GitHub and Bitbucket sign with the secret
	case e.SignedOnly():
		v.Accepts = "signature"
	case len(e.SigningTokens) > 0:
		v.Accepts = "signature or secret token"
	}
	if h, ok := a.Hosts.Get(e.HostID); ok && h.Platform == hosts.GitLab && h.RequireSignature {
		v.Accepts = "signature" // the host rejects unsigned deliveries
	}
	return v
}

// apiCreateWebhook adds a webhook to a host: a new UUID URL and a generated
// secret, returned once.
func (a *Admin) apiCreateWebhook(w http.ResponseWriter, r *http.Request, s *store.Session) {
	h, ok := a.hostByID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &req) {
		return
	}
	e, secret, err := a.Hosts.AddEndpoint(r.Context(), h.ID, req.Name, s.Email)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.logger.Info("admin added webhook", "by", s.Email, "host", h.Host, "webhook", e.ID, "name", e.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"webhook": a.viewWebhook(h.Platform, e), "secret": secret})
}

func (a *Admin) webhookByID(w http.ResponseWriter, r *http.Request) (hosts.Endpoint, hosts.Host, bool) {
	if a.Hosts == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "webhook not found"})
		return hosts.Endpoint{}, hosts.Host{}, false
	}
	e, ok := a.Hosts.Endpoint(r.PathValue("wid"))
	var h hosts.Host
	if ok {
		h, ok = a.Hosts.Get(e.HostID)
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "webhook not found"})
	}
	return e, h, ok
}

// apiUpdateWebhook renames, enables or disables a webhook, sets its GitLab
// signing tokens (absent keeps them, [] clears them), or replaces its
// secret with a new one (returned once).
func (a *Admin) apiUpdateWebhook(w http.ResponseWriter, r *http.Request, s *store.Session) {
	e, h, ok := a.webhookByID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name    *string `json:"name"`
		Enabled *bool   `json:"enabled"`
		// AcceptSecretToken: with a signing token, also accept unsigned
		// deliveries with the secret token (for migrating hooks).
		AcceptSecretToken *bool     `json:"accept_secret_token"`
		SigningTokens     *[]string `json:"signing_tokens"`
		RegenerateSecret  bool      `json:"regenerate_secret"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Name != nil {
		e.Name = *req.Name
	}
	if req.Enabled != nil {
		e.Enabled = *req.Enabled
	}
	if req.AcceptSecretToken != nil {
		e.AcceptSecretToken = *req.AcceptSecretToken
	}
	if req.SigningTokens != nil {
		e.SigningTokens = *req.SigningTokens
	}
	secret := ""
	if req.RegenerateSecret {
		var err error
		if secret, err = hosts.GenerateSecret(); err != nil {
			a.serverError(w, err)
			return
		}
		e.WebhookSecrets = []string{secret}
	}
	saved, err := a.Hosts.SaveEndpoint(r.Context(), e, s.Email)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.logger.Info("admin updated webhook", "by", s.Email, "host", h.Host, "webhook", e.ID, "new_secret", secret != "")
	out := map[string]any{"webhook": a.viewWebhook(h.Platform, saved)}
	if secret != "" {
		out["secret"] = secret
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *Admin) apiDeleteWebhook(w http.ResponseWriter, r *http.Request, s *store.Session) {
	e, h, ok := a.webhookByID(w, r)
	if !ok {
		return
	}
	if err := a.Hosts.DeleteEndpoint(r.Context(), e.ID, s.Email); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.logger.Info("admin deleted webhook", "by", s.Email, "host", h.Host, "webhook", e.ID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (a *Admin) apiListHosts(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if a.Hosts == nil {
		writeJSON(w, http.StatusOK, map[string]any{"mode": "none", "hosts": []hostView{}})
		return
	}
	out := []hostView{}
	stats := a.hookStats(r.Context())
	fails := a.recentFailures(r.Context())
	for _, h := range a.Hosts.All() {
		v := a.viewHost(r.Context(), h, stats)
		if f := fails.hosts[h.Platform+":"+strings.ToLower(h.Host)]; f != nil {
			v.Failures = f
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"mode": a.Hosts.Mode(), "hosts": out, "key_env": secrets.EnvKey})
}

// hostReq creates or updates a host. Secret fields: absent (null) keeps
// the current value, "" or [] clears it, anything else replaces it.
type hostReq struct {
	Platform      string         `json:"platform"`
	BaseURL       string         `json:"base_url"`
	Name          string         `json:"name"`
	Enabled       *bool          `json:"enabled"`
	Settings      hosts.Settings `json:"settings"`
	Token         *string        `json:"token"`
	AppPrivateKey *string        `json:"app_private_key"`
	APIToken      *string        `json:"api_token"`
	tokenOpts
}

func (req hostReq) apply(h *hosts.Host) {
	if req.BaseURL != "" {
		h.BaseURL = req.BaseURL
	}
	h.Name = strings.TrimSpace(req.Name)
	if req.Enabled != nil {
		h.Enabled = *req.Enabled
	}
	h.Settings = req.Settings
	if req.Token != nil {
		h.Token = strings.TrimSpace(*req.Token)
	}
	if req.AppPrivateKey != nil {
		h.AppPrivateKey = strings.TrimSpace(*req.AppPrivateKey)
	}
	if req.APIToken != nil {
		h.APIToken = strings.TrimSpace(*req.APIToken)
	}
}

// saveHost stores h. old is the host as it was (nil for a new one): a
// new token is checked with the code host before it replaces the old one
// (issue #213).
func (a *Admin) saveHost(w http.ResponseWriter, r *http.Request, s *store.Session, old *hosts.Host, h hosts.Host, opts tokenOpts, status int) {
	var tc *tokenCheck
	if newHostSecret(old, h) {
		if err := h.Validate(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		var prevCheck *hosts.Check
		var prevExpiry *hosts.TokenExpiry
		if old != nil {
			if c, ok := a.Hosts.CheckOf(old.ID); ok {
				prevCheck = &c
			}
			if e, ok := a.Hosts.TokenExpiryOf(old.ID); ok {
				prevExpiry = &e
			}
		}
		var ok bool
		if tc, ok = a.precheckToken(w, r, h, prevCheck, prevExpiry, opts); !ok {
			return
		}
	}
	saved, err := a.Hosts.Save(r.Context(), h, s.Email)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.logger.Info("admin saved host", "by", s.Email, "platform", saved.Platform, "host", saved.Host, "enabled", saved.Enabled)
	if fresh, ok := a.Hosts.Get(saved.ID); ok {
		saved = fresh
	}
	switch {
	case tc != nil && !tc.change.Unchecked:
		tc.record(a, saved)
	case saved.Enabled:
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		a.Hosts.CheckTokenExpiry(ctx, saved)
		cancel()
	}
	v := a.viewHost(r.Context(), saved, a.hookStats(r.Context()))
	if tc != nil {
		v.Change = &tc.change
	}
	writeJSON(w, status, v)
}

func (a *Admin) apiCreateHost(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if a.Hosts == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "hosts are not available"})
		return
	}
	var req hostReq
	if !decode(w, r, &req) {
		return
	}
	h := hosts.Host{Platform: req.Platform, Enabled: true}
	req.apply(&h)
	if err := h.Normalize(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	for _, x := range a.Hosts.All() {
		if x.Platform == h.Platform && x.Host == h.Host {
			writeJSON(w, http.StatusConflict, map[string]string{"error": h.Platform + " host " + h.Host + " already exists; edit it instead"})
			return
		}
	}
	if err := a.Hosts.CheckLicense(h); err != nil {
		writeLicenseError(w, err)
		return
	}
	a.saveHost(w, r, s, nil, h, req.tokenOpts, http.StatusCreated)
}

func (a *Admin) hostByID(w http.ResponseWriter, r *http.Request) (hosts.Host, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || a.Hosts == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return hosts.Host{}, false
	}
	h, ok := a.Hosts.Get(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "host not found"})
	}
	return h, ok
}

func (a *Admin) apiUpdateHost(w http.ResponseWriter, r *http.Request, s *store.Session) {
	h, ok := a.hostByID(w, r)
	if !ok {
		return
	}
	var req hostReq
	if !decode(w, r, &req) {
		return
	}
	if req.Platform != "" && req.Platform != h.Platform {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the platform of a host cannot change; add a new host"})
		return
	}
	old := h
	oldHost, oldBot, oldReviewer := h.Host, h.BotName, h.Reviewer
	req.apply(&h)
	if (h.BotName != oldBot || h.Reviewer != oldReviewer) && (h.BotName != "" || h.Reviewer != "") && !a.require(w, license.Hosts) {
		return
	}
	if err := h.Normalize(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if h.Host != oldHost {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the URL points at another host (" + h.Host + "); add it as a new host"})
		return
	}
	a.saveHost(w, r, s, &old, h, req.tokenOpts, http.StatusOK)
}

func (a *Admin) apiDeleteHost(w http.ResponseWriter, r *http.Request, s *store.Session) {
	h, ok := a.hostByID(w, r)
	if !ok {
		return
	}
	if err := a.Hosts.Delete(r.Context(), h.ID, s.Email); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// apiTestHost checks a host's credentials by asking who the token belongs to.
func (a *Admin) apiTestHost(w http.ResponseWriter, r *http.Request, s *store.Session) {
	h, ok := a.hostByID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var res hosts.Check
	var user string
	var e *hosts.TokenExpiry
	switch {
	case h.Platform == hosts.GitHub && h.Token == "" && h.AppID != 0:
		res = hosts.Check{OK: true, Summary: "GitHub App", Message: "GitHub App: credentials are checked when a webhook arrives (an App has no user)", At: time.Now(), Source: "test"}
	case h.Token == "" && h.APIToken == "":
		// No token of its own: its credentials cover its repositories (issue #136).
		n := len(a.Hosts.ActiveCredentials(h))
		res = hosts.Check{OK: n > 0, Summary: "Credentials only", At: time.Now(), Source: "test",
			Message: "the host has no token of its own: only repositories a credential covers are reviewed (test each credential)"}
		if n == 0 {
			res.Summary, res.Message = "No token", "the host has no token and no credentials: add a token or a credential"
		}
	default:
		res, user, e = a.checkToken(ctx, h)
	}
	a.Hosts.RecordCheck(h.ID, res)
	if !res.OK || user == "" {
		writeJSON(w, http.StatusOK, res)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": user, "summary": res.Summary, "message": res.Message, "at": res.At, "token_expiry": e})
}

// ---- reviews and metrics ----

func parseDay(v string) time.Time {
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t
	}
	return time.Time{}
}

// apiListReviews is the full review history with filters.
func (a *Admin) apiListReviews(w http.ResponseWriter, r *http.Request, s *store.Session) {
	q := r.URL.Query()
	f := store.JobFilter{Platform: q.Get("platform"), Host: q.Get("host"), RepoLike: strings.TrimSpace(q.Get("repo")),
		State: q.Get("state"), Kind: q.Get("kind"), Trigger: q.Get("trigger"), From: parseDay(q.Get("from")), Limit: 100}
	if to := parseDay(q.Get("to")); !to.IsZero() {
		if len(q.Get("to")) == 10 {
			to = to.Add(24 * time.Hour) // a date means "through that day"
		}
		f.To = to
	}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && n <= 500 {
		f.Limit = n
	}
	if id, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && id > 0 {
		f.BeforeID = id
	}
	// score_below=60&score_kind=security: reviews scoring below 60 on
	// security (score_kind empty or "any": on any of the three).
	if n, err := strconv.Atoi(q.Get("score_below")); err == nil && n > 0 && n <= 101 {
		f.ScoreBelow, f.ScoreKind = n, q.Get("score_kind")
	}
	// severity=critical, category=security: reviews with such a finding
	// (severity=any: with any finding), as counted on the Impact page.
	f.Severity, f.Category = strings.TrimSpace(q.Get("severity")), strings.TrimSpace(q.Get("category"))
	f.Approval = q.Get("approval") // approved, withdrawn, ...
	f.Label = strings.TrimSpace(q.Get("label"))
	switch e := q.Get("ended"); e { // merged before the review finished (issue #218)
	case store.EndedMerged, store.EndedClosed, "any":
		f.Ended = e
	}
	jobs, err := a.store.ListJobs(r.Context(), f)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reviews": viewJobs(jobs), "can_review": a.Reviewer != nil})
}

func (a *Admin) apiGetReview(w http.ResponseWriter, r *http.Request, s *store.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	j, err := a.store.GetJob(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "review not found"})
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, jobView{Job: *j, Explanation: explainJob(*j)})
}

type reviewNowReq struct {
	URL  string `json:"url"`
	Full bool   `json:"full"`
}

func (a *Admin) queueReview(w http.ResponseWriter, r *http.Request, s *store.Session, ref vcs.Ref, full bool) {
	if a.Reviewer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "reviews cannot be started from this panel"})
		return
	}
	if err := a.Reviewer.ReviewNow(r.Context(), ref, full, s.Email); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	_ = a.store.Audit(r.Context(), s.Email, "review.request", ref.String(), map[string]any{"full": full})
	a.logger.Info("admin requested a review", "by", s.Email, "pr", ref.String(), "full", full)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "queued", "pr": ref.String()})
}

func (a *Admin) queueIssueLabels(w http.ResponseWriter, r *http.Request, s *store.Session, ref vcs.Ref) {
	if a.Reviewer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "issues cannot be labelled from this panel"})
		return
	}
	if err := a.Reviewer.LabelIssueNow(r.Context(), ref, s.Email); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	_ = a.store.Audit(r.Context(), s.Email, "issue_labels.request", ref.String(), nil)
	a.logger.Info("admin requested an issue's labels", "by", s.Email, "issue", ref.String())
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "queued", "pr": ref.String()})
}

// apiReviewNow reviews a pull/merge request by URL.
func (a *Admin) apiReviewNow(w http.ResponseWriter, r *http.Request, s *store.Session) {
	var req reviewNowReq
	if !decode(w, r, &req) {
		return
	}
	ref, err := vcs.ParseURL(req.URL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "paste a pull request or merge request URL: " + err.Error()})
		return
	}
	a.queueReview(w, r, s, ref, req.Full)
}

// apiRerun reviews the pull/merge request of a past review again.
func (a *Admin) apiRerun(w http.ResponseWriter, r *http.Request, s *store.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	var req reviewNowReq
	if r.ContentLength > 0 && !decode(w, r, &req) {
		return
	}
	j, err := a.store.GetJob(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "review not found"})
		return
	}
	ref := vcs.Ref{Platform: j.Platform, Host: j.Host, Repo: j.Repo, Number: j.Number}
	if j.Kind == store.KindLabelTest { // its settings weren't saved
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "try the labels again from the label settings"})
		return
	}
	if j.Kind == store.KindLabels { // about an issue, not a merge request
		a.queueIssueLabels(w, r, s, ref)
		return
	}
	a.queueReview(w, r, s, ref, req.Full)
}

// apiMetrics returns rollup buckets for charts. Defaults: daily, last 30 days.
func (a *Admin) apiMetrics(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if !a.require(w, license.Metrics) {
		return
	}
	q := r.URL.Query()
	g := q.Get("granularity")
	span := map[string]time.Duration{store.Hourly: 48 * time.Hour, store.Daily: 30 * 24 * time.Hour, store.Monthly: 365 * 24 * time.Hour}
	if _, ok := span[g]; !ok {
		g = store.Daily
	}
	to := time.Now().UTC()
	from := to.Add(-span[g])
	if t := parseDay(q.Get("from")); !t.IsZero() {
		from = t
	}
	if t := parseDay(q.Get("to")); !t.IsZero() {
		to = t.Add(24 * time.Hour)
	}
	points, err := a.store.Metrics(r.Context(), store.MetricsFilter{Granularity: g, From: from, To: to,
		Platform: q.Get("platform"), Host: q.Get("host"), Repo: q.Get("repo")})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	today, _ := a.store.TokensUsed(r.Context(), time.Now(), "", "", "")
	writeJSON(w, http.StatusOK, map[string]any{"granularity": g, "from": from, "to": to, "points": points,
		"today_tokens": today, "daily_token_budget": a.settings().Get(r.Context()).DailyTokenBudget})
}

// apiRepoScores is each repository's latest review scores and a daily
// trend (30 days by default, ?days= up to 3650).
func (a *Admin) apiRepoScores(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if !a.require(w, license.Metrics) {
		return
	}
	days := 30
	if n, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && n > 0 && n <= 3650 {
		days = n
	}
	now := time.Now().UTC()
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(days - 1))
	scores, err := a.store.RepoScores(r.Context(), since)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"since": since, "days": days, "repos": scores})
}

// ---- learnings ----

func (a *Admin) apiListLearnings(w http.ResponseWriter, r *http.Request, s *store.Session) {
	ls, err := a.store.ListLearnings(r.Context())
	if err != nil {
		a.serverError(w, err)
		return
	}
	similar := learnings.Similar(ls)
	out := make([]learningView, 0, len(ls))
	for _, l := range ls {
		out = append(out, learningView{Learning: l, Flags: learnings.Flags(l), Similar: similar[l.ID]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"learnings": out})
}

// learningView is a learning with what an admin should look at (issue #273).
type learningView struct {
	store.Learning
	Flags   []string `json:"flags"`             // why it may be outdated
	Similar []int64  `json:"similar,omitempty"` // learnings close to it
}

type learningReq struct {
	Platform string `json:"platform"`
	Host     string `json:"host"`
	Scope    string `json:"scope"`
	Text     string `json:"text"`
	Path     string `json:"path"`
	Status   string `json:"status"`
	// Updates only; left out, they stay as they are.
	Reason     *string `json:"reason"`
	ReasonNote *string `json:"reason_note"`
	PROnly     *bool   `json:"pr_only"`
}

func (req *learningReq) check() error {
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" || len(req.Text) > 600 {
		return errors.New("a learning needs text of at most 600 characters")
	}
	scope, err := store.NormalizePattern(req.Scope)
	if err != nil {
		return err
	}
	req.Scope = scope
	req.Path = strings.TrimSpace(req.Path)
	if req.Path != "" {
		if _, err := path.Match(req.Path, ""); err != nil {
			return fmt.Errorf("path: %w", err)
		}
	}
	switch req.Status {
	case "":
		req.Status = store.LearningActive
	case store.LearningActive, store.LearningPending, store.LearningDisabled:
	default:
		return errors.New("status must be active, pending or disabled")
	}
	if req.Reason != nil && !store.ValidReason(*req.Reason) {
		return errors.New("reason must be wrong, outdated, duplicate, hides or other")
	}
	if req.ReasonNote != nil {
		if *req.ReasonNote = strings.TrimSpace(*req.ReasonNote); len(*req.ReasonNote) > store.MaxReasonNote {
			return fmt.Errorf("the note can have at most %d characters", store.MaxReasonNote)
		}
	}
	return nil
}

func (a *Admin) apiCreateLearning(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if !a.require(w, license.Learnings) {
		return
	}
	var req learningReq
	if !decode(w, r, &req) {
		return
	}
	platform, host, err := a.target(req.Platform, req.Host)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := req.check(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	l, err := a.store.CreateLearning(r.Context(), store.Learning{Platform: platform, Host: host, Scope: req.Scope, Text: req.Text,
		Path: req.Path, Status: req.Status, Source: "manual", SourceAuthor: s.Email}, s.Email)
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, l)
}

func (a *Admin) apiUpdateLearning(w http.ResponseWriter, r *http.Request, s *store.Session) {
	if !a.require(w, license.Learnings) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	var req learningReq
	if !decode(w, r, &req) {
		return
	}
	if err := req.check(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	in := store.Learning{ID: id}
	if req.Reason == nil || req.ReasonNote == nil || req.PROnly == nil {
		all, err := a.store.ListLearnings(r.Context())
		if err != nil {
			a.serverError(w, err)
			return
		}
		for _, l := range all {
			if l.ID == id {
				in = l
			}
		}
	}
	in.Scope, in.Text, in.Path, in.Status = req.Scope, req.Text, req.Path, req.Status
	if req.Reason != nil {
		in.Reason = *req.Reason
	}
	if req.ReasonNote != nil {
		in.ReasonNote = *req.ReasonNote
	}
	if req.PROnly != nil {
		in.PROnly = *req.PROnly
	}
	l, err := a.store.UpdateLearning(r.Context(), in, s.Email)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "learning not found"})
		return
	}
	if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (a *Admin) apiDeleteLearning(w http.ResponseWriter, r *http.Request, s *store.Session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	if err := a.store.DeleteLearning(r.Context(), id, s.Email); errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "learning not found"})
		return
	} else if err != nil {
		a.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
