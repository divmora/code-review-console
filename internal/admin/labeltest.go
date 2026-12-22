package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license"
	"github.com/divmora/code-review-console/internal/store"
)

// "Try on a merge request" (issue #221): the Labels card asks which labels
// its unsaved settings would pick for a merge request. It takes a job (the
// Executor may need to start a pod), so the panel polls for the answer.

type labelTestReq struct {
	URL string `json:"url"`
	// Platform and Host with Path are a repository's settings, without it
	// the rule with Pattern; none of them the default review settings.
	Platform string `json:"platform"`
	Host     string `json:"host"`
	Path     string `json:"path"`
	Pattern  string `json:"pattern"`
	// Labels are that level's label settings as the form has them.
	Labels *config.Labels `json:"labels"`
}

// labelTestOverrides are the settings the merge request in repository ref
// would be reviewed with if req were saved. problem says why it can't be
// tried.
func (a *Admin) labelTestOverrides(r *http.Request, req labelTestReq, ref vcs.Ref) (ov *config.Overrides, problem string, err error) {
	ctx := r.Context()
	platform, host, path := store.RepoKey(ref.Platform, ref.Host, ref.Repo)
	repo := store.Repo{Platform: platform, Host: host, Path: path, Mode: store.ModeInherit}
	repos, err := a.store.ListRepos(ctx)
	if err != nil {
		return nil, "", err
	}
	for _, x := range repos {
		if p, h, n := store.RepoKey(x.Platform, x.Host, x.Path); p == platform && h == host && n == path {
			repo = x
		}
	}
	rules, err := a.store.ListRules(ctx)
	if err != nil {
		return nil, "", err
	}
	if !a.Lic.Has(license.Rules) {
		rules = nil
	}
	base := a.settings().Runtime(ctx).Base()
	switch {
	case req.Host == "":
		base.ReviewDefaults.Labels = req.Labels
	case req.Path != "":
		if p, h, n := store.RepoKey(req.Platform, req.Host, req.Path); p != platform || h != host || n != path {
			return nil, "these settings are for " + req.Path + ": paste one of its merge requests", nil
		}
		repo.Settings.Labels = req.Labels
	default:
		pattern, err := store.NormalizePattern(req.Pattern)
		if err != nil {
			return nil, err.Error(), nil
		}
		rule := store.Rule{Platform: req.Platform, Host: strings.ToLower(req.Host), Pattern: pattern}
		if !rule.Matches(platform, host, path) {
			return nil, "this rule doesn't cover " + ref.Repo + ": paste a merge request from a repository it covers", nil
		}
		found := false
		for i := range rules {
			if x := &rules[i]; x.Platform == rule.Platform && x.Host == rule.Host && x.Pattern == rule.Pattern {
				x.Settings.Labels, found = req.Labels, true
			}
		}
		if !found {
			return nil, "this rule isn't in use: save it first (rules need a license)", nil
		}
	}
	o := store.Resolve(repo, rules, base).Settings
	l := config.Labels{}
	if o.Labels != nil {
		l = *o.Labels
	}
	if l.Mode != config.LabelsApply {
		// Also when labels are off, so settings can be tried before they
		// are turned on. Nothing is set or posted either way.
		l.Mode = config.LabelsSuggest
	}
	o.Labels = &l
	if err := o.Validate(a.knownProfiles(ctx)); err != nil {
		return nil, err.Error(), nil
	}
	if err := a.checkCLIFeatures(ctx, &o); err != nil {
		return nil, err.Error(), nil
	}
	return &o, "", nil
}

// apiLabelTest queues a label test. An operator action, like a review.
func (a *Admin) apiLabelTest(w http.ResponseWriter, r *http.Request, s *store.Session) {
	bad := func(msg string) { writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg}) }
	var req labelTestReq
	if !decode(w, r, &req) {
		return
	}
	if a.Reviewer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "labels cannot be tried from this panel"})
		return
	}
	ref, err := vcs.ParseURL(req.URL)
	if err != nil {
		bad("paste a pull request or merge request URL: " + err.Error())
		return
	}
	if (req.Platform == "") != (req.Host == "") || req.Host == "" && req.Path+req.Pattern != "" {
		bad("give a platform and host, or neither for the default settings")
		return
	}
	if err := a.requireCLI(r.Context(), cliNeed{"label tests", config.LabelTestCLIVersion}); err != nil {
		bad(err.Error())
		return
	}
	ov, problem, err := a.labelTestOverrides(r, req, ref)
	if err != nil {
		a.serverError(w, err)
		return
	}
	if problem != "" {
		bad(problem)
		return
	}
	since := time.Now().UTC().Truncate(time.Millisecond)
	if err := a.Reviewer.TestLabels(r.Context(), ref, ov, s.Email); err != nil {
		bad(err.Error())
		return
	}
	_ = a.store.Audit(r.Context(), s.Email, "label_test.request", ref.String(), nil)
	a.logger.Info("admin tried label settings", "by", s.Email, "pr", ref.String())
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "since": since})
}

// apiLabelTestResult is the caller's label test of url queued at since:
// {"state": "waiting"} until its job has finished.
func (a *Admin) apiLabelTestResult(w http.ResponseWriter, r *http.Request, s *store.Session) {
	q := r.URL.Query()
	ref, err := vcs.ParseURL(q.Get("url"))
	since, terr := time.Parse(time.RFC3339Nano, q.Get("since"))
	if err != nil || terr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "give the url and since of a label test"})
		return
	}
	jobs, err := a.store.ListJobs(r.Context(), store.JobFilter{Platform: ref.Platform, Host: ref.Host, Repo: ref.Repo, Kind: store.KindLabelTest, From: since})
	if err != nil {
		a.serverError(w, err)
		return
	}
	for _, j := range jobs { // newest first
		if j.Number != ref.Number || j.RequestedBy != s.Email || j.Enqueued.Before(since) {
			continue
		}
		full, err := a.store.GetJob(r.Context(), j.ID)
		if err != nil {
			a.serverError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, jobView{Job: *full, Explanation: explainJob(*full)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": "waiting"})
}
