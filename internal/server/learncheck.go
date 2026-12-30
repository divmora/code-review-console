package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/learnings"
	"github.com/divmora/code-review-console/internal/store"
)

// What tells that a learning may be outdated (issue #273): its merge
// request was merged or closed, or its path matches no file any more. The
// close webhook reports the first at once; a daily check of each learning
// covers missed webhooks, learnings from before, and paths. It reads from
// the code host only and never fails anything: what can't be read stays
// unknown.

const (
	learningCheckEvery = 24 * time.Hour // each learning
	learningCheckBatch = 50
	// maxTreePages bounds a GitLab folder listing (100 entries a page); a
	// path not found by then is left as it is.
	maxTreePages = 50
)

func (s *Server) learningsLoop() {
	select {
	case <-s.stopPrune:
		return
	case <-time.After(3 * time.Minute): // starting up (and tests) makes no calls to the code hosts
	}
	tk := time.NewTicker(time.Hour)
	defer tk.Stop()
	for {
		s.checkLearnings(context.Background())
		select {
		case <-s.stopPrune:
			return
		case <-tk.C:
		}
	}
}

// checkLearnings checks the learnings that weren't in the last day.
func (s *Server) checkLearnings(ctx context.Context) {
	if !s.settings.Runtime(ctx).LearningsEnabled {
		return
	}
	before := time.Now().Add(-learningCheckEvery)
	for {
		ls, err := s.store.ClaimLearningChecks(ctx, before, learningCheckBatch)
		if err != nil {
			s.logger.Warn("could not read the learnings to check", "error", err)
			return
		}
		for _, l := range ls {
			select {
			case <-s.stopPrune:
				return
			default:
			}
			cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			if err := s.checkLearning(cctx, l); err != nil {
				s.logger.Debug("could not check a learning", "learning", l.ID, "error", err)
			}
			cancel()
		}
		if len(ls) < learningCheckBatch {
			return
		}
	}
}

func (s *Server) checkLearning(ctx context.Context, l store.Learning) error {
	// Not reading one of the two doesn't keep the other from being checked.
	state, srcErr := s.checkSource(ctx, l)
	pathErr := s.checkPath(ctx, l, state)
	return errors.Join(srcErr, pathErr)
}

// checkSource updates and returns the state of l's merge request.
func (s *Server) checkSource(ctx context.Context, l store.Learning) (string, error) {
	if l.SourceNumber == 0 || l.SourceState == store.SourceMerged {
		return l.SourceState, nil
	}
	ref := vcs.Ref{Platform: l.Platform, Host: l.Host, Repo: l.SourceRepo, Number: l.SourceNumber}
	tgt, err := s.repoTarget(ctx, l.Platform, l.Host, l.SourceRepo)
	if err != nil {
		return l.SourceState, err
	}
	state, at, err := s.sourceState(ctx, tgt, ref)
	if err != nil {
		return l.SourceState, err
	}
	s.learningSource(ctx, ref, state, at)
	return state, nil
}

func (s *Server) checkPath(ctx context.Context, l store.Learning, state string) error {
	if l.Path == "" || state == store.SourceOpen {
		return nil // its files may only exist in the merge request so far
	}
	// Only a learning for one repository has files to look for.
	if _, err := s.store.FindRepo(ctx, l.Platform, l.Host, l.Scope); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	tgt, err := s.repoTarget(ctx, l.Platform, l.Host, l.Scope)
	if err != nil {
		return err
	}
	found, known, err := s.pathMatches(ctx, tgt, l.Scope, l.Path)
	if err != nil || !known {
		return err
	}
	return s.store.SetLearningPath(ctx, l.ID, l.Path, !found)
}

// learningSource records that a merge request was merged, closed or
// reopened, for the learnings that came from it.
func (s *Server) learningSource(ctx context.Context, ref vcs.Ref, state string, at time.Time) {
	if s.store == nil {
		return
	}
	n, err := s.store.SetLearningSource(ctx, ref.Platform, ref.Host, ref.Repo, ref.Number, state, at)
	if err != nil {
		s.logger.Warn("could not update the learnings of a merge request", "pr", ref.String(), "error", err)
	} else if n > 0 {
		s.logger.Info("disabled learnings limited to a merged merge request", "pr", ref.String(), "learnings", n)
	}
}

// closedState is the state of a merge request its close webhook is about.
func closedState(merged bool) string {
	if merged {
		return store.SourceMerged
	}
	return store.SourceClosed
}

// sourceState reads whether a merge request is open, merged or closed, and
// since when.
func (s *Server) sourceState(ctx context.Context, tgt target, ref vcs.Ref) (string, time.Time, error) {
	var pr struct {
		State     string     `json:"state"`
		MergedAt  *time.Time `json:"merged_at"`
		ClosedAt  *time.Time `json:"closed_at"`
		UpdatedOn *time.Time `json:"updated_on"` // Bitbucket has no time of its own for a merge
	}
	var u string
	switch ref.Platform {
	case hosts.GitLab:
		u = fmt.Sprintf("%s/api/v4/projects/%s/merge_requests/%d", tgt.host.BaseURL, url.PathEscape(ref.Repo), ref.Number)
	case hosts.GitHub:
		u = fmt.Sprintf("%s/repos/%s/pulls/%d", tgt.host.BaseURL, ref.Repo, ref.Number)
	case hosts.Bitbucket:
		u = fmt.Sprintf("%s/repositories/%s/pullrequests/%d", tgt.host.BaseURL, ref.Repo, ref.Number)
	default:
		return "", time.Time{}, fmt.Errorf("unsupported platform %q", ref.Platform)
	}
	if err := s.hostGET(ctx, tgt.host, tgt, u, &pr); err != nil {
		return "", time.Time{}, err
	}
	at := time.Now()
	for _, t := range []*time.Time{pr.MergedAt, pr.ClosedAt, pr.UpdatedOn} {
		if t != nil {
			at = *t
			break
		}
	}
	switch st := strings.ToLower(pr.State); {
	case st == "merged" || pr.MergedAt != nil:
		return store.SourceMerged, at, nil
	case st == "closed" || st == "declined" || st == "superseded":
		return store.SourceClosed, at, nil
	case st == "open" || st == "opened" || st == "locked":
		return store.SourceOpen, at, nil
	}
	return "", time.Time{}, fmt.Errorf("unknown merge request state %q", pr.State)
}

// pathMatches looks on the default branch for a file a learning's path
// matches. known is false when it can't tell: a pattern it can't read, a
// listing that is cut short, or a code host without one (Bitbucket).
func (s *Server) pathMatches(ctx context.Context, tgt target, repo, pattern string) (found, known bool, err error) {
	match, ok := learnings.PathMatcher(pattern)
	if !ok {
		return false, false, nil
	}
	dir := strings.TrimSuffix(learnings.PathDir(pattern), "/")
	var status *vcs.HTTPError
	missing := func(err error) bool { return errors.As(err, &status) && status.Status == http.StatusNotFound }
	switch tgt.host.Platform {
	case hosts.GitLab:
		tree := func(dir string, page, size int) (entries []struct {
			Path string `json:"path"`
		}, err error) {
			u := fmt.Sprintf("%s/api/v4/projects/%s/repository/tree?recursive=true&per_page=%d&page=%d&path=%s",
				tgt.host.BaseURL, url.PathEscape(repo), size, page, url.QueryEscape(dir))
			return entries, s.hostGET(ctx, tgt.host, tgt, u, &entries)
		}
		for page := 1; page <= maxTreePages; page++ {
			entries, err := tree(dir, page, 100)
			if missing(err) || (err == nil && page == 1 && len(entries) == 0) {
				// No such folder, or a project the token can't read (or an
				// empty one): only the first says something about the path.
				root, rerr := tree("", 1, 1)
				return false, rerr == nil && len(root) > 0, rerr
			}
			if err != nil {
				return false, false, err
			}
			for _, e := range entries {
				if match(e.Path) {
					return true, true, nil
				}
			}
			if len(entries) < 100 {
				return false, true, nil
			}
		}
	case hosts.GitHub:
		var t struct {
			Tree []struct {
				Path string `json:"path"`
			} `json:"tree"`
			Truncated bool `json:"truncated"`
		}
		base := fmt.Sprintf("%s/repos/%s/git/trees/", tgt.host.BaseURL, repo)
		at := "HEAD"
		if dir != "" {
			at += ":" + dir
		}
		if err := s.hostGET(ctx, tgt.host, tgt, base+url.PathEscape(at)+"?recursive=1", &t); missing(err) && dir != "" {
			rerr := s.hostGET(ctx, tgt.host, tgt, base+"HEAD", &t)
			return false, rerr == nil, rerr
		} else if err != nil {
			return false, false, err
		}
		for _, e := range t.Tree {
			p := e.Path // relative to the folder
			if dir != "" {
				p = dir + "/" + p
			}
			if match(p) {
				return true, true, nil
			}
		}
		return false, !t.Truncated, nil
	}
	return false, false, nil
}
