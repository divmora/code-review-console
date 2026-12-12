package admin

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/divmora/code-review-console/internal/hosterr"
	"github.com/divmora/code-review-console/internal/store"
)

// jobView is a job as the Reviews page shows it: with an explanation of a
// code host error in its error or note (issue #190). The raw text stays in
// error/note.
type jobView struct {
	store.Job
	Explanation *hosterr.Explanation `json:"explanation,omitempty"`
}

// explainJob explains the code host error a job failed with, or its failed
// approval.
func explainJob(j store.Job) *hosterr.Explanation {
	if e := hosterr.Explain(j.Platform, j.Repo, j.Error); e != nil {
		return e
	}
	return hosterr.Explain(j.Platform, j.Repo, j.Note)
}

func viewJobs(jobs []store.Job) []jobView {
	out := make([]jobView, len(jobs))
	for i, j := range jobs {
		out[i] = jobView{Job: j, Explanation: explainJob(j)}
	}
	return out
}

// failureWindow is how far back Code hosts and Repositories look for
// repeated code host errors.
const failureWindow = 7 * 24 * time.Hour

// repoFailure is a repository's code host errors of one kind in the
// window: how many, and the latest.
type repoFailure struct {
	Repo     string    `json:"repo"`
	Count    int       `json:"count"`
	Last     time.Time `json:"last"`
	LastJob  int64     `json:"last_job"`
	Raw      string    `json:"raw"`
	Kind     string    `json:"kind"`
	Title    string    `json:"title"`
	Summary  string    `json:"summary"`
	Fix      string    `json:"fix,omitempty"`
	platform string
	host     string
}

// failureGroup is one kind of code host error on a host, across its
// repositories ("Approvals not allowed in 3 projects").
type failureGroup struct {
	Kind  string        `json:"kind"`
	Title string        `json:"title"`
	Fix   string        `json:"fix,omitempty"`
	Count int           `json:"count"` // failed jobs, all repositories
	Repos []repoFailure `json:"repos"`
}

// hostFailures holds explained code host errors from recent jobs, by
// "platform:host" and by "platform:host:repo" (lower case).
type hostFailures struct {
	hosts map[string][]failureGroup
	repos map[string]*repoFailure // the repository's most frequent kind
}

// ignoredKinds aren't problems to fix: a newer push, or GitHub refusing
// to let the bot approve its own pull request.
var ignoredKinds = map[string]bool{hosterr.Superseded: true, hosterr.OwnPR: true}

// recentFailures groups the last week's failed jobs and failed approvals
// by host, kind and repository. Errors give empty results: it is a hint,
// not a reason to fail the page.
func (a *Admin) recentFailures(ctx context.Context) hostFailures {
	out := hostFailures{hosts: map[string][]failureGroup{}, repos: map[string]*repoFailure{}}
	since := time.Now().Add(-failureWindow)
	seen := map[int64]bool{}
	var jobs []store.Job
	for _, f := range []store.JobFilter{{State: "failed", From: since, Limit: 500}, {Approval: "failed", From: since, Limit: 500}} {
		list, err := a.store.ListJobs(ctx, f)
		if err != nil {
			a.logger.Warn("recent failures unavailable", "error", err)
			return out
		}
		for _, j := range list {
			if !seen[j.ID] {
				seen[j.ID] = true
				jobs = append(jobs, j)
			}
		}
	}
	sort.Slice(jobs, func(i, k int) bool { return jobs[i].ID > jobs[k].ID }) // newest first
	byKind := map[string]*repoFailure{}                                      // platform:host:repo:kind
	var order []string
	for _, j := range jobs {
		e := explainJob(j)
		if e == nil || ignoredKinds[e.Kind] {
			continue
		}
		raw := j.Error
		if hosterr.Explain(j.Platform, j.Repo, raw) == nil {
			raw = j.Note
		}
		k := strings.ToLower(j.Platform + ":" + j.Host + ":" + j.Repo + ":" + e.Kind)
		rf, ok := byKind[k]
		if !ok { // the newest job of this kind
			rf = &repoFailure{Repo: j.Repo, Last: j.Finished, LastJob: j.ID, Raw: raw, Kind: e.Kind, Title: e.Title,
				Summary: e.Summary, Fix: e.Fix, platform: j.Platform, host: strings.ToLower(j.Host)}
			byKind[k] = rf
			order = append(order, k)
		}
		rf.Count++
	}
	groups := map[string]*failureGroup{} // platform:host:kind
	var gorder []string
	for _, k := range order {
		rf := byKind[k]
		hk := rf.platform + ":" + rf.host
		gk := hk + ":" + rf.Kind
		g, ok := groups[gk]
		if !ok {
			g = &failureGroup{Kind: rf.Kind, Title: rf.Title, Fix: rf.Fix}
			groups[gk] = g
			gorder = append(gorder, gk)
		}
		g.Count += rf.Count
		g.Repos = append(g.Repos, *rf)
		rk := strings.ToLower(hk + ":" + rf.Repo)
		if cur := out.repos[rk]; cur == nil || rf.Count > cur.Count {
			out.repos[rk] = rf
		}
	}
	for _, gk := range gorder {
		g := groups[gk]
		hk := gk[:strings.LastIndex(gk, ":")]
		out.hosts[hk] = append(out.hosts[hk], *g)
	}
	for _, list := range out.hosts {
		sort.SliceStable(list, func(i, k int) bool { return len(list[i].Repos) > len(list[k].Repos) })
	}
	return out
}
