package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/store"
)

// TestLabels picks labels for a merge request with settings that aren't
// saved, for the admin panel's "Try on a merge request" (issue #221). The
// job posts nothing; the picks are only in its result.
func (s *Server) TestLabels(ctx context.Context, ref vcs.Ref, ov *config.Overrides, by string) error {
	tgt, err := s.targetFor(ref.Platform, ref.Host, 0, ref.Repo)
	if err != nil {
		return fmt.Errorf("no enabled %s host for %s: add it under Code hosts", ref.Platform, ref.Host)
	}
	return s.enqueueLabelTest(tgt, ref, ov, by, "")
}

func (s *Server) enqueueLabelTest(tgt target, ref vcs.Ref, ov *config.Overrides, by, id string) error {
	p := payloadFor(store.KindLabelTest, tgt, ref)
	p.Overrides, p.By, p.Trigger = ov, by, "ui"
	m := meta(ref, store.KindLabelTest, "ui")
	m.RequestedBy = by
	return s.submit(&Job{
		// Its own key: a test never merges with, nor waits for, a review.
		Key:   "label-test:" + uuid.NewString(),
		Label: "label test " + ref.String(),
		Meta:  m,
		Run: func(ctx context.Context, rep *Report) error {
			tgt := s.current(tgt, ref.Repo)
			t, err := s.newTask(ctx, tgt, ref, "labels", ov)
			if err != nil {
				return err
			}
			t.Post = false
			res, err := s.exec.Run(ctx, t)
			if err != nil {
				return err
			}
			// Not rep.Labels: those are what a review or issue job picked,
			// which the label filter on Reviews finds.
			rep.Model, rep.TokensIn, rep.TokensOut, rep.Result, rep.LabelsTokens = res.Model, res.TokensIn, res.TokensOut, res.Raw, res.LabelsTokens
			switch {
			case res.Skipped:
				rep.Skipped, rep.Note = true, res.SkipReason
			case len(res.Warnings) > 0:
				rep.Note = truncate(strings.Join(res.Warnings, "; "), 500)
			}
			return nil
		},
	}, p, id)
}
