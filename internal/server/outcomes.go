package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/store"
)

// Finding outcomes (issue #179). When a merge request with counted
// findings closes, an "outcomes" job reads what became of the bot's inline
// comments (vcs.FeedbackReader: changed lines, resolved threads, replies,
// reactions) and records one outcome per finding for Impact. It talks to
// the code host only: no CLI run, no model call.

// outcomesDelay lets the close settle (a resolve right after merging, a
// GitHub merge commit) before the comments are read.
const outcomesDelay = 30 * time.Second

// settleOutcomes queues the outcomes job for a closed merge request that
// has findings. Errors are logged: the close webhook doesn't fail.
func (s *Server) settleOutcomes(ctx context.Context, tgt target, ref vcs.Ref) {
	if s.store == nil || tgt.client == nil {
		return
	}
	if _, ok := tgt.client.(vcs.FeedbackReader); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	posted, err := s.store.PRFindings(ctx, ref.Platform, ref.Host, ref.Repo, ref.Number)
	if err != nil {
		s.logger.Warn("could not read a closed merge request's findings", "pr", ref.String(), "error", err)
		return
	}
	if len(posted) == 0 {
		return
	}
	err = s.queue.Submit(&Job{
		Key: "outcomes:" + ref.String(), Label: "outcomes " + ref.String(), Meta: meta(ref, "outcomes", "close"), Delay: outcomesDelay,
		Hold: s.tokenHold(ref.Platform, ref.Host, tgt.host.ID, ref.Repo),
		Run: s.renewSafe(ref.Platform, ref.Host, tgt.host.ID, ref.Repo, func(ctx context.Context, rep *Report) error {
			return s.recordOutcomes(ctx, s.current(tgt, ref.Repo), ref, rep)
		}),
	})
	if err != nil {
		s.logger.Warn("could not queue a finding outcomes job", "pr", ref.String(), "error", err)
	}
}

func (s *Server) recordOutcomes(ctx context.Context, tgt target, ref vcs.Ref, rep *Report) error {
	posted, err := s.store.PRFindings(ctx, ref.Platform, ref.Host, ref.Repo, ref.Number)
	if err != nil {
		return err
	}
	pr, err := tgt.client.GetPR(ctx, ref)
	if err != nil {
		return fmt.Errorf("read the merge request: %w", err)
	}
	if pr.State == vcs.StateOpen {
		rep.Skipped, rep.Note = true, "reopened before its findings were read"
		return nil
	}
	fr, ok := tgt.client.(vcs.FeedbackReader)
	if !ok {
		return errors.New("this code host can't report comment feedback")
	}
	fbs, err := fr.Feedback(ctx, pr)
	if err != nil {
		return fmt.Errorf("read the bot's comments: %w", err)
	}
	byFP := map[string]vcs.Feedback{}
	for _, fb := range fbs {
		if _, dup := byFP[fb.Fingerprint]; !dup && fb.Fingerprint != "" && !fb.Question {
			byFP[fb.Fingerprint] = fb
		}
	}
	merged, now := pr.State == vcs.StateMerged, time.Now().UTC()
	var out []store.FindingOutcome
	var counts store.OutcomeCounts
	for _, f := range posted {
		fb, ok := byFP[f.Key]
		if !ok {
			continue // not posted inline (summary only, or no fingerprint)
		}
		o := store.FindingOutcome{Platform: ref.Platform, Host: ref.Host, Repo: ref.Repo, Number: ref.Number, PostedFinding: f,
			Outcome: Outcome(fb, merged), Replies: fb.Replies, ThumbsUp: fb.ThumbsUp, ThumbsDown: fb.ThumbsDown, Closed: now}
		out = append(out, o)
		switch o.Outcome {
		case store.OutcomeFixed:
			counts.Fixed++
		case store.OutcomeResolved:
			counts.Resolved++
		case store.OutcomeDisputed:
			counts.Disputed++
		case store.OutcomeIgnored:
			counts.Ignored++
		case store.OutcomeAbandoned:
			counts.Abandoned++
		default:
			counts.Unknown++
		}
	}
	if len(out) == 0 {
		rep.Skipped, rep.Note = true, "none of its findings were posted inline"
		return nil
	}
	if err := s.store.RecordOutcomes(ctx, out); err != nil {
		return err
	}
	rep.Note = outcomeNote(counts)
	return nil
}

// Outcome classifies a posted finding's feedback (see store/outcomes.go).
// A change wins: a fix after a 👎 still counts as fixed.
func Outcome(fb vcs.Feedback, merged bool) string {
	switch {
	case fb.Changed != nil && *fb.Changed:
		return store.OutcomeFixed
	case fb.ThumbsDown > fb.ThumbsUp:
		return store.OutcomeDisputed
	case fb.Resolved:
		return store.OutcomeResolved
	case !merged:
		return store.OutcomeAbandoned
	case fb.Changed == nil:
		return store.OutcomeUnknown
	}
	return store.OutcomeIgnored
}

func outcomeNote(c store.OutcomeCounts) string {
	var parts []string
	for _, x := range []struct {
		n    int
		name string
	}{{c.Fixed, "fixed"}, {c.Resolved, "resolved"}, {c.Disputed, "disputed"}, {c.Ignored, "ignored"}, {c.Abandoned, "abandoned"}, {c.Unknown, "unknown"}} {
		if x.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", x.n, x.name))
		}
	}
	return "finding outcomes: " + strings.Join(parts, ", ")
}
