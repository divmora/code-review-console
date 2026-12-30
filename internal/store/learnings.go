package store

import (
	"context"
	"time"
)

// Why learnings are disabled, and what tells they may be outdated (issue
// #273). The flags themselves are worked out in internal/learnings.

// LearningBot is the actor of learnings the console saves or disables
// itself. A learning last saved by anyone else was looked at by an admin.
const LearningBot = "bot"

// Reasons a learning is disabled or rejected.
const (
	ReasonWrong     = "wrong"     // states something the code doesn't do
	ReasonOutdated  = "outdated"  // was true once
	ReasonDuplicate = "duplicate" // another learning says it
	ReasonHides     = "hides"     // tells the reviewer to ignore a real problem
	ReasonOther     = "other"
)

// ValidReason reports whether r is a reason ("" = none given).
func ValidReason(r string) bool {
	switch r {
	case "", ReasonWrong, ReasonOutdated, ReasonDuplicate, ReasonHides, ReasonOther:
		return true
	}
	return false
}

// MaxReasonNote is the longest note on a reason, in bytes.
const MaxReasonNote = 300

// MergedNote is the note on a learning disabled because it was limited to
// a merge request that was merged.
const MergedNote = "It was only for its merge request, which was merged."

// States of the merge request a learning came from ("" = not known yet).
const (
	SourceOpen   = "open"
	SourceMerged = "merged"
	SourceClosed = "closed"
)

// LearningFacts are what the console knows about where a learning came
// from and whether it still applies.
type LearningFacts struct {
	// PROnly limits the learning to the merge request it came from; it is
	// disabled when that is merged.
	PROnly bool `json:"pr_only"`
	// SourceRepo and SourceNumber are that merge request (0: none, as for
	// learnings added in the admin panel).
	SourceRepo     string     `json:"source_repo"`
	SourceNumber   int        `json:"source_number"`
	SourceState    string     `json:"source_state"`
	SourceClosedAt *time.Time `json:"source_closed_at"`
	// PathMissingAt is when its path was first seen to match no file.
	PathMissingAt *time.Time `json:"path_missing_at"`
}

// Rejected reports whether an admin disabled the learning because it must
// not be used, so a similar one shouldn't come back unnoticed.
func (l Learning) Rejected() bool {
	return l.Status == LearningDisabled && (l.Reason == ReasonWrong || l.Reason == ReasonHides)
}

// LearningUpdateAction is the audit action of an update: "learning.keep"
// when an admin saved the learning as it was.
func LearningUpdateAction(before, after *Learning) string {
	if before.Scope == after.Scope && before.Text == after.Text && before.Path == after.Path && before.Status == after.Status &&
		before.Reason == after.Reason && before.ReasonNote == after.ReasonNote && before.PROnly == after.PROnly {
		return "learning.keep"
	}
	return "learning.update"
}

// learningFactsSQL is migration 32. The merge requests of existing
// learnings are read back from their links (server.webURL).
const learningFactsSQL = `
	ALTER TABLE learnings
		ADD COLUMN reason text NOT NULL DEFAULT '' CHECK (reason IN ('', 'wrong', 'outdated', 'duplicate', 'hides', 'other')),
		ADD COLUMN reason_note text NOT NULL DEFAULT '',
		ADD COLUMN pr_only boolean NOT NULL DEFAULT false,
		ADD COLUMN source_repo text NOT NULL DEFAULT '',
		ADD COLUMN source_number integer NOT NULL DEFAULT 0,
		ADD COLUMN source_state text NOT NULL DEFAULT '' CHECK (source_state IN ('', 'open', 'merged', 'closed')),
		ADD COLUMN source_closed_at timestamptz,
		ADD COLUMN path_missing_at timestamptz,
		ADD COLUMN facts_checked_at timestamptz;
	UPDATE learnings l SET source_repo = lower(s.m[1]), source_number = s.m[3]::integer
	FROM (SELECT id, regexp_match(source_url, '^https?://[^/]+/(.+)/(-/merge_requests|pull|pull-requests)/([0-9]{1,9})$') AS m FROM learnings) s
	WHERE s.id = l.id AND s.m IS NOT NULL;
	CREATE INDEX learnings_source_idx ON learnings (platform, host, source_repo, source_number) WHERE source_number > 0;`

func (p *Postgres) SetLearningSource(ctx context.Context, platform, host, repo string, number int, state string, at time.Time) (int, error) {
	platform, host, repo = RepoKey(platform, host, repo)
	var closed *time.Time
	if state != SourceOpen {
		closed = &at
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// The first time a state is seen stands: a later check must not make a
	// learning an admin has kept since look unchecked again.
	if _, err := tx.Exec(ctx, `
		UPDATE learnings SET source_state = $5, source_closed_at = $6
		WHERE platform = $1 AND host = $2 AND source_repo = $3 AND source_number = $4 AND source_state NOT IN ($5, 'merged')`,
		platform, host, repo, number, state, closed); err != nil {
		return 0, err
	}
	n := 0
	if state == SourceMerged {
		rows, err := tx.Query(ctx, `SELECT `+learningCols+` FROM learnings
			WHERE platform = $1 AND host = $2 AND source_repo = $3 AND source_number = $4 AND pr_only AND status <> 'disabled' FOR UPDATE`, platform, host, repo, number)
		if err != nil {
			return 0, err
		}
		over, err := collectLearnings(rows)
		if err != nil {
			return 0, err
		}
		for i := range over {
			before := &over[i]
			after, err := scanLearning(tx.QueryRow(ctx, `
				UPDATE learnings SET status = 'disabled', reason = $2, reason_note = $3, updated_at = now(), updated_by = $4 WHERE id = $1
				RETURNING `+learningCols, before.ID, ReasonOutdated, MergedNote, LearningBot))
			if err != nil {
				return 0, err
			}
			detail := map[string]any{"before": learningAudit(before), "after": learningAudit(after)}
			if err := audit(ctx, tx, LearningBot, "learning.update", after.Platform+":"+after.Host+"/"+after.Scope, detail); err != nil {
				return 0, err
			}
			n++
		}
	}
	return n, tx.Commit(ctx)
}

func (p *Postgres) ClaimLearningChecks(ctx context.Context, before time.Time, limit int) ([]Learning, error) {
	rows, err := p.pool.Query(ctx, `
		UPDATE learnings SET facts_checked_at = now() WHERE id IN (
			SELECT id FROM learnings
			WHERE status <> 'disabled' AND (path <> '' OR (source_number > 0 AND source_state <> 'merged'))
				AND (facts_checked_at IS NULL OR facts_checked_at < $1)
			ORDER BY facts_checked_at NULLS FIRST, id LIMIT $2 FOR UPDATE SKIP LOCKED)
		RETURNING `+learningCols, before, limit)
	if err != nil {
		return nil, err
	}
	return collectLearnings(rows)
}

func (p *Postgres) SetLearningPath(ctx context.Context, id int64, path string, missing bool) error {
	_, err := p.pool.Exec(ctx, `
		UPDATE learnings SET path_missing_at = CASE WHEN $3 THEN coalesce(path_missing_at, now()) END WHERE id = $1 AND path = $2`, id, path, missing)
	return err
}
