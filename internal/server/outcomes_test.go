package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/store"
	"github.com/divmora/code-review-console/internal/store/storetest"
)

func TestOutcomeClassification(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		name   string
		fb     vcs.Feedback
		merged bool
		want   string
	}{
		{"lines changed", vcs.Feedback{Changed: &yes, ThumbsDown: 3, Resolved: true}, true, store.OutcomeFixed},
		{"thumbs down", vcs.Feedback{Changed: &no, ThumbsDown: 1, Resolved: true}, true, store.OutcomeDisputed},
		{"thumbs tie", vcs.Feedback{Changed: &no, ThumbsDown: 1, ThumbsUp: 1}, true, store.OutcomeIgnored},
		{"resolved", vcs.Feedback{Changed: &no, Resolved: true}, true, store.OutcomeResolved},
		{"resolved, change unknown", vcs.Feedback{Resolved: true}, true, store.OutcomeResolved},
		{"merged, open", vcs.Feedback{Changed: &no, Replies: 2}, true, store.OutcomeIgnored},
		{"closed unmerged", vcs.Feedback{Changed: &no}, false, store.OutcomeAbandoned},
		{"unknown", vcs.Feedback{}, true, store.OutcomeUnknown},
	} {
		if got := Outcome(c.fb, c.merged); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// feedbackClient is a code host that reports canned feedback.
type feedbackClient struct {
	vcs.Client
	state string
	fbs   []vcs.Feedback
}

func (f *feedbackClient) GetPR(_ context.Context, ref vcs.Ref) (*vcs.PR, error) {
	return &vcs.PR{Ref: ref, State: f.state, HeadSHA: "head"}, nil
}

func (f *feedbackClient) Feedback(context.Context, *vcs.PR) ([]vcs.Feedback, error) {
	return f.fbs, nil
}

func TestRecordOutcomes(t *testing.T) {
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, _ := config.Load("")
	cfg.GitLab = []config.GitLab{{BaseURL: "http://127.0.0.1:1", Token: "t", WebhookSecret: "s"}}
	cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
	cfg.Model = "m"
	st := storetest.New()
	s, err := newHooked(t, cfg, &fakeExec{}, quiet, Deps{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	defer s.queue.Shutdown(context.Background())
	ctx := context.Background()
	ref := vcs.Ref{Platform: "gitlab", Host: "127.0.0.1:1", Repo: "acme/api", Number: 4}
	result, _ := json.Marshal(map[string]any{"profile": "assertive", "findings": []map[string]any{
		{"path": "a.go", "severity": "major", "category": "bug", "title": "A", "fingerprint": "fa"},
		{"path": "a.go", "severity": "minor", "category": "style", "title": "B", "fingerprint": "fb"},
		{"path": "a.go", "severity": "minor", "category": "bug", "title": "C", "fingerprint": "fc"}, // summary only
	}})
	now := time.Now()
	if _, err := st.InsertJob(ctx, store.Job{Kind: "review", Platform: ref.Platform, Host: ref.Host, Repo: ref.Repo, Number: ref.Number,
		State: "done", Enqueued: now, Started: now, Finished: now, Model: "openai:gpt", Result: result}); err != nil {
		t.Fatal(err)
	}
	yes := true
	fc := &feedbackClient{state: vcs.StateMerged, fbs: []vcs.Feedback{
		{Fingerprint: "fa", Changed: &yes, Replies: 1},
		{Fingerprint: "fb", ThumbsDown: 1},
		{Fingerprint: "zz", Changed: &yes}, // not a counted finding
	}}
	var rep Report
	if err := s.recordOutcomes(ctx, target{client: fc}, ref, &rep); err != nil {
		t.Fatal(err)
	}
	got := st.Outcomes()
	if len(got) != 2 || got[0].Outcome != store.OutcomeFixed || got[1].Outcome != store.OutcomeDisputed {
		t.Fatalf("outcomes = %+v", got)
	}
	if got[0].Model != "openai:gpt" || got[0].Profile != "assertive" || got[0].Severity != "major" || got[0].Replies != 1 {
		t.Errorf("outcome details = %+v", got[0])
	}
	if rep.Note != "finding outcomes: 1 fixed, 1 disputed" {
		t.Errorf("note = %q", rep.Note)
	}
	im, err := st.Impact(ctx, store.ImpactFilter{From: now.Add(-time.Hour), To: now.Add(24 * time.Hour), Granularity: store.Daily})
	if err != nil {
		t.Fatal(err)
	}
	o := im.Outcomes
	if o.Fixed != 1 || o.Disputed != 1 || o.Discussed != 1 || o.AcceptanceRate() != 0.5 || o.DismissalRate() != 0.5 {
		t.Errorf("summary = %+v", o.OutcomeCounts)
	}
	if len(o.ByModel) != 1 || o.ByModel[0].Name != "openai:gpt" || len(o.ByProfile) != 1 || o.ByProfile[0].Name != "assertive" ||
		len(o.ByRepo) != 1 || o.ByRepo[0].Name != "gitlab:127.0.0.1:1/acme/api" || len(o.Trend) != 1 {
		t.Errorf("breakdowns = %+v", o)
	}

	// Reopened before the job ran: nothing is recorded.
	fc.state = vcs.StateOpen
	rep = Report{}
	if err := s.recordOutcomes(ctx, target{client: fc}, vcs.Ref{Platform: "gitlab", Host: ref.Host, Repo: ref.Repo, Number: 5}, &rep); err != nil || !rep.Skipped {
		t.Errorf("reopened: %v %+v", err, rep)
	}
}
