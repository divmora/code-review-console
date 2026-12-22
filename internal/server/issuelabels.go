package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/executor"
	"github.com/divmora/code-review-console/internal/store"
)

// Issue labels (issue #221): with "Also label issues" on, an opened or
// reopened issue gets a job that picks the project's own labels for it,
// with the label settings its merge requests use. "@bot labels" in an
// issue comment runs it again.

// What an issue webhook means here ("" for anything else, such as an edit).
const (
	issueOpened = "opened"
	issueClosed = "closed"
)

// issueLabelsKey is the queue key of an issue's label job. It is apart
// from reviewKey: GitLab numbers issues and merge requests separately.
func issueLabelsKey(ref vcs.Ref) string { return "labels:" + ref.String() }

// issueURL is an issue's web URL ("" where issues have no labels).
func issueURL(ref vcs.Ref) string {
	switch ref.Platform {
	case vcs.GitHub:
		return fmt.Sprintf("https://%s/%s/issues/%d", ref.Host, ref.Repo, ref.Number)
	case vcs.GitLab:
		return fmt.Sprintf("https://%s/%s/-/issues/%d", ref.Host, ref.Repo, ref.Number)
	}
	return ""
}

// postIssueComment posts a plain comment on an issue. Client.PostComment
// would post on the GitLab merge request with the same number.
func postIssueComment(ctx context.Context, tgt target, ref vcs.Ref, body string) error {
	il, ok := tgt.client.(vcs.IssueLabeler)
	if !ok {
		return errors.New("this code host's issues can't be commented on")
	}
	return il.UpsertIssueComment(ctx, ref, nil, body)
}

// issueLabelSettings are the settings an issue is labelled with; why says
// why it isn't ("" when it is).
func (s *Server) issueLabelSettings(ctx context.Context, ref vcs.Ref) (ov *config.Overrides, why string) {
	acc := s.access(ctx, ref)
	switch {
	case !acc.Enabled:
		return nil, "repository is not enabled in the admin panel"
	case acc.Settings.LabelIssues == nil || !*acc.Settings.LabelIssues:
		return nil, "issue labels are off for this repository (Also label issues)"
	case acc.Settings.Labels != nil && acc.Settings.Labels.Mode == config.LabelsOff:
		return nil, "labels are off for this repository"
	}
	return s.overrides(acc), ""
}

// issueEvent handles an issue webhook: event is issueOpened, issueClosed
// or "" (ignored, with the host's name for the action), have the labels
// the issue has.
func (s *Server) issueEvent(w http.ResponseWriter, r *http.Request, tgt target, ref vcs.Ref, event, action string, have []string) {
	switch event {
	case issueClosed:
		if s.queue.Cancel(issueLabelsKey(ref), "issue closed before it was labelled") {
			ignored(w, "issue closed; cancelled its waiting label job")
			return
		}
		ignored(w, "issue is closed")
		return
	case issueOpened:
	default:
		ignored(w, "issue action "+action)
		return
	}
	ov, why := s.issueLabelSettings(r.Context(), ref)
	if why != "" {
		ignored(w, why)
		return
	}
	if ov != nil && ov.Labels.CoveredBy(have) {
		ignored(w, "the issue already has a label in every scope the allowed patterns cover")
		return
	}
	// The wait after a push also fits here: people often set labels right
	// after opening an issue, and the job reads them when it runs.
	delay := s.tuning.Get(r.Context()).DebounceDuration()
	if err := s.enqueueIssueLabels(tgt, ref, issueLabelOpts{Auto: true, Overrides: ov}, delay, ""); err != nil {
		submitErr(w, err)
		return
	}
	s.logger.Info("issue labels queued", "issue", ref.String())
	accepted(w, store.KindLabels)
}

// issueComment handles a person's comment on an issue: only "@bot labels"
// does something. react, when set, acknowledges the comment.
func (s *Server) issueComment(w http.ResponseWriter, r *http.Request, tgt target, ref vcs.Ref, body, author string, react func(context.Context) error) {
	cmd, ok, mentioned := parseIssueCommand(tgt.botName, body)
	if !ok {
		if mentioned {
			ignored(w, "on issues the bot only knows the labels command")
			return
		}
		ignored(w, "not a comment on a merge request")
		return
	}
	cmd.author = author
	ov, why := s.issueLabelSettings(r.Context(), ref)
	if why == "" {
		why = s.gateCommand(r.Context(), tgt, ref, cmd)
	}
	if why != "" {
		ignored(w, why)
		return
	}
	if react != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := react(ctx); err != nil {
				s.logger.Debug("reaction failed", "issue", ref.String(), "error", err)
			}
		}()
	}
	if err := s.enqueueIssueLabels(tgt, ref, issueLabelOpts{Overrides: ov}, 0, ""); err != nil {
		submitErr(w, err)
		return
	}
	s.logger.Info("command queued", "issue", ref.String(), "command", cmd.kind)
	accepted(w, cmd.kind)
}

type issueLabelOpts struct {
	Auto      bool   // from an issue event, not asked for
	By        string // admin who requested it from the UI
	Overrides *config.Overrides
}

// enqueueIssueLabels schedules an issue's label job, merging with a
// waiting one; id is a saved job to reuse or "".
func (s *Server) enqueueIssueLabels(tgt target, ref vcs.Ref, opts issueLabelOpts, delay time.Duration, id string) error {
	cur := opts
	job := &Job{Key: issueLabelsKey(ref), Label: "labels " + ref.String(), State: &cur, Delay: delay}
	reMeta := func() {
		trigger := "issue"
		if !cur.Auto {
			trigger = "command"
		}
		if cur.By != "" {
			trigger = "ui"
		}
		job.Meta = meta(ref, store.KindLabels, trigger)
		job.Meta.RequestedBy = cur.By
	}
	job.Merge = func(older *Job) {
		if o, ok := older.State.(*issueLabelOpts); ok {
			cur.Auto = cur.Auto && o.Auto
			cur.By = firstNonEmpty(cur.By, o.By)
		}
		if !cur.Auto {
			job.Delay = 0
		}
		reMeta()
	}
	reMeta()
	job.Run = func(ctx context.Context, rep *Report) error {
		tgt := s.current(tgt, ref.Repo)
		// say answers a command; an automatic job stays quiet.
		say := func(text string) {
			if cur.Auto || cur.By != "" {
				return
			}
			if err := postIssueComment(context.WithoutCancel(ctx), tgt, ref, text); err != nil {
				s.logger.Warn("could not comment on an issue", "issue", ref.String(), "error", err)
			}
		}
		if cur.By == "" { // requests from the admin panel are not budgeted
			if why := s.overBudget(ctx, ref); why != "" {
				rep.Skipped, rep.Note = true, why
				say("⏸️ Not labelled: " + why + ".")
				return nil
			}
		}
		t, err := s.newTask(ctx, tgt, ref, store.KindLabels, cur.Overrides)
		if err != nil {
			return err
		}
		t.URL = issueURL(ref)
		res, err := s.exec.Run(ctx, t)
		if err != nil {
			var re *executor.RunError
			if errors.As(err, &re) && re.Logs != "" {
				s.logger.Warn("issue label job failed", "issue", ref.String(), "executor", s.exec.Name(), "logs", tail(re.Logs, 2000))
			}
			if !WillRetry(ctx, err) {
				say("⚠️ Picking labels failed: " + truncate(err.Error(), 500))
			}
			return err
		}
		rep.Model, rep.TokensIn, rep.TokensOut, rep.Result = res.Model, res.TokensIn, res.TokensOut, res.Raw
		rep.Labels, rep.LabelsApplied, rep.LabelsTokens = res.Labels, res.LabelsApplied, res.LabelsTokens
		switch {
		case res.Skipped:
			rep.Skipped, rep.Note = true, res.SkipReason
			say("ℹ️ Not labelled: " + res.SkipReason + ".")
		case res.LabelsCovered:
			rep.Skipped, rep.Note = true, "already has a label in every scope the patterns cover"
			say("ℹ️ This issue already has a label in every scope the bot may pick from.")
		case len(res.Warnings) > 0:
			rep.Note = truncate(strings.Join(res.Warnings, "; "), 500)
		}
		s.logger.Info("issue labelled", "issue", ref.String(), "executor", s.exec.Name(), "labels", res.Labels, "applied", res.LabelsApplied,
			"tokens_in", res.TokensIn, "tokens_out", res.TokensOut, "note", rep.Note)
		return nil
	}
	saved := func() queuedPayload {
		p := payloadFor(store.KindLabels, tgt, ref)
		p.Auto, p.By, p.Overrides, p.Trigger = cur.Auto, cur.By, cur.Overrides, job.Meta.Trigger
		return p
	}
	if err := s.submit(job, saved(), id); err != nil {
		return err
	}
	s.updateSaved(job, saved())
	return nil
}

// LabelIssueNow picks an issue's labels again, requested from the admin
// panel. Like ReviewNow, the allowlist and the on/off setting don't apply,
// the repository's label settings do.
func (s *Server) LabelIssueNow(ctx context.Context, ref vcs.Ref, by string) error {
	if issueURL(ref) == "" {
		return fmt.Errorf("%s issues have no labels", ref.Platform)
	}
	if _, ok := s.hosts.Find(ref.Platform, ref.Host); !ok {
		return fmt.Errorf("no enabled %s host for %s: add it under Code hosts", ref.Platform, ref.Host)
	}
	tgt, err := s.targetFor(ref.Platform, ref.Host, 0, ref.Repo)
	if err != nil {
		return err
	}
	return s.enqueueIssueLabels(tgt, ref, issueLabelOpts{By: by, Overrides: s.overrides(s.access(ctx, ref))}, 0, "")
}
