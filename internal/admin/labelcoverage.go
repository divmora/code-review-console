package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/ee/license"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/store"
)

// Label coverage (issue #221): the bot uses only labels a project already
// has, so an allowed pattern silently suggests nothing in a repository
// without them. The Labels card compares its patterns with the labels of
// the reviewed repositories they apply to.

const (
	coverageMaxRepos = 200
	coverageWorkers  = 8
	// coverageTimeout stays under the server's 30 second write timeout.
	coverageTimeout = 25 * time.Second
)

// labelCoverageReq selects the repositories: a rule's scope, or all of
// them without a platform and host (the Settings page).
type labelCoverageReq struct {
	Platform string `json:"platform"`
	Host     string `json:"host"`
	Pattern  string `json:"pattern"`
}

type labelCoverage struct {
	// Repos are the repositories read, as platform:host/path.
	Repos []string `json:"repos"`
	// Labels are the labels found, each with the indexes in Repos of the
	// repositories that have it. The panel matches the patterns itself, so
	// it stays right while they are edited.
	Labels []coverageLabel `json:"labels"`
	// Failed could not be read (they are not in Repos).
	Failed []coverageFailure `json:"failed"`
	// Total is how many repositories are in scope; more than
	// coverageMaxRepos are not read.
	Total int `json:"total"`
}

type coverageLabel struct {
	Name  string `json:"name"`
	Repos []int  `json:"repos"`
}

type coverageFailure struct {
	Repo  string `json:"repo"`
	Error string `json:"error"`
}

// apiLabelCoverage reads the labels of the reviewed repositories in a
// rule's scope. An operator action, like the label picker.
func (a *Admin) apiLabelCoverage(w http.ResponseWriter, r *http.Request, s *store.Session) {
	var req labelCoverageReq
	if !decode(w, r, &req) {
		return
	}
	if (req.Platform == "") != (req.Host == "") || req.Host == "" && req.Pattern != "" || req.Host != "" && !hostRe.MatchString(req.Host) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "give a platform and host, or neither for every repository"})
		return
	}
	pattern, err := store.NormalizePattern(req.Pattern)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if a.Labels == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the label picker is not available"})
		return
	}
	repos, err := a.reviewedRepos(r.Context(), func(repo store.Repo) bool {
		return req.Host == "" || store.Rule{Platform: req.Platform, Host: strings.ToLower(req.Host), Pattern: pattern}.Matches(repo.Platform, repo.Host, repo.Path)
	})
	if err != nil {
		a.serverError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), coverageTimeout)
	defer cancel()
	out := a.readCoverage(ctx, repos)
	if len(out.Failed) > 0 {
		a.logger.Info("could not read some repositories' labels", "by", s.Email, "failed", len(out.Failed), "first", out.Failed[0].Repo, "error", out.Failed[0].Error)
	}
	writeJSON(w, http.StatusOK, out)
}

// reviewedRepos are the known repositories that are reviewed now and that
// keep accepts. Bitbucket's are left out: its pull requests have no labels.
func (a *Admin) reviewedRepos(ctx context.Context, keep func(store.Repo) bool) ([]store.Repo, error) {
	all, err := a.store.ListRepos(ctx)
	if err != nil {
		return nil, err
	}
	rules, err := a.store.ListRules(ctx)
	if err != nil {
		return nil, err
	}
	if !a.Lic.Has(license.Rules) {
		rules = nil
	}
	base := a.settings().Runtime(ctx).Base()
	return slices.DeleteFunc(all, func(r store.Repo) bool {
		return r.Platform == hosts.Bitbucket || !keep(r) || !store.Resolve(r, rules, base).Enabled
	}), nil
}

func (a *Admin) readCoverage(ctx context.Context, repos []store.Repo) labelCoverage {
	out := labelCoverage{Repos: []string{}, Labels: []coverageLabel{}, Failed: []coverageFailure{}, Total: len(repos)}
	repos = repos[:min(len(repos), coverageMaxRepos)]
	type result struct {
		labels []vcs.Label
		err    error
	}
	results := make([]result, len(repos))
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(coverageWorkers, len(repos)) {
		wg.Go(func() {
			for i := range next {
				if err := ctx.Err(); err != nil {
					results[i].err = err
					continue
				}
				results[i].labels, results[i].err = a.Labels.RepoLabels(ctx, repos[i].Platform, repos[i].Host, repos[i].Path)
			}
		})
	}
	for i := range repos {
		next <- i
	}
	close(next)
	wg.Wait()
	at := map[string]int{}
	for i, res := range results {
		name := repos[i].Platform + ":" + repos[i].Host + "/" + repos[i].Path
		if res.err != nil {
			msg := res.err.Error()
			if errors.Is(res.err, context.DeadlineExceeded) {
				msg = "not read in time"
			}
			out.Failed = append(out.Failed, coverageFailure{Repo: name, Error: msg})
			continue
		}
		n := len(out.Repos)
		out.Repos = append(out.Repos, name)
		for _, l := range res.labels {
			if vcs.IsScoreLabel(l.Name) {
				continue
			}
			k, ok := at[l.Name]
			if !ok {
				k = len(out.Labels)
				at[l.Name] = k
				out.Labels = append(out.Labels, coverageLabel{Name: l.Name})
			}
			out.Labels[k].Repos = append(out.Labels[k].Repos, n)
		}
	}
	return out
}
