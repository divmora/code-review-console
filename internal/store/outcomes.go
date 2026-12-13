package store

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// Finding outcomes (issue #179): what became of each finding the bot
// posted inline, read from the code host when its merge request closes.
//
//   - fixed: the commented lines changed after the comment
//   - resolved: the thread was resolved with the lines unchanged
//   - disputed: more 👎 than 👍 on the comment, lines unchanged
//   - ignored: merged with the thread open and the lines unchanged
//   - abandoned: closed without merging, nothing else happened
//   - unknown: whether the lines changed can't be told
//
// Acceptance is fixed / rated and dismissal (resolved + disputed) / rated,
// where rated leaves out abandoned and unknown. Replies make a finding
// "discussed"; they don't change its outcome.

// Outcomes, in display order.
const (
	OutcomeFixed     = "fixed"
	OutcomeResolved  = "resolved"
	OutcomeDisputed  = "disputed"
	OutcomeIgnored   = "ignored"
	OutcomeAbandoned = "abandoned"
	OutcomeUnknown   = "unknown"
)

// PostedFinding is a finding counted for a merge request (pr_findings),
// with what it was reported as.
type PostedFinding struct {
	Key      string
	Severity string
	Category string
	Model    string
	Profile  string
}

// FindingOutcome is what became of one finding of a closed merge request.
type FindingOutcome struct {
	Platform, Host, Repo string
	Number               int
	PostedFinding
	Outcome    string
	Replies    int
	ThumbsUp   int
	ThumbsDown int
	Closed     time.Time
}

// OutcomeCounts counts findings by outcome.
type OutcomeCounts struct {
	Fixed     int `json:"fixed"`
	Resolved  int `json:"resolved"`
	Disputed  int `json:"disputed"`
	Ignored   int `json:"ignored"`
	Abandoned int `json:"abandoned"`
	Unknown   int `json:"unknown"`
	// Discussed findings had at least one human reply.
	Discussed  int `json:"discussed"`
	ThumbsUp   int `json:"thumbs_up"`
	ThumbsDown int `json:"thumbs_down"`
}

// Rated is the findings whose outcome says something about their
// usefulness: fixed, resolved, disputed and ignored.
func (c OutcomeCounts) Rated() int { return c.Fixed + c.Resolved + c.Disputed + c.Ignored }

// Total is every finding with an outcome.
func (c OutcomeCounts) Total() int { return c.Rated() + c.Abandoned + c.Unknown }

// AcceptanceRate is fixed / rated (0 when nothing is rated).
func (c OutcomeCounts) AcceptanceRate() float64 { return ratio(c.Fixed, c.Rated()) }

// DismissalRate is (resolved + disputed) / rated.
func (c OutcomeCounts) DismissalRate() float64 { return ratio(c.Resolved+c.Disputed, c.Rated()) }

func ratio(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

func (c *OutcomeCounts) add(outcome string, n, discussed, up, down int) {
	switch outcome {
	case OutcomeFixed:
		c.Fixed += n
	case OutcomeResolved:
		c.Resolved += n
	case OutcomeDisputed:
		c.Disputed += n
	case OutcomeIgnored:
		c.Ignored += n
	case OutcomeAbandoned:
		c.Abandoned += n
	default:
		c.Unknown += n
	}
	c.Discussed += discussed
	c.ThumbsUp += up
	c.ThumbsDown += down
}

// OutcomeGroup is the outcomes of one model, profile, repository,
// severity or category.
type OutcomeGroup struct {
	Name string `json:"name"`
	OutcomeCounts
}

// OutcomePoint is one trend bucket, by when merge requests closed.
type OutcomePoint struct {
	Bucket time.Time `json:"bucket"`
	OutcomeCounts
}

// OutcomeSummary is the outcomes of findings whose merge requests closed
// in a period.
type OutcomeSummary struct {
	OutcomeCounts
	ByModel    []OutcomeGroup `json:"by_model"`
	ByProfile  []OutcomeGroup `json:"by_profile"`
	ByRepo     []OutcomeGroup `json:"by_repo"`
	BySeverity []OutcomeGroup `json:"by_severity"`
	ByCategory []OutcomeGroup `json:"by_category"`
	Trend      []OutcomePoint `json:"trend"`
}

// OutcomeRow is outcomes summed by bucket and breakdown keys, what
// SummarizeOutcomes reads.
type OutcomeRow struct {
	Bucket                                            time.Time
	Model, Profile, Repo, Severity, Category, Outcome string
	N, Discussed, ThumbsUp, ThumbsDown                int
}

// maxOutcomeGroups bounds each breakdown (most findings first).
const maxOutcomeGroups = 50

// SummarizeOutcomes adds rows up. Repo is "platform:host/repo".
func SummarizeOutcomes(rows []OutcomeRow) OutcomeSummary {
	var out OutcomeSummary
	groups := [5]map[string]*OutcomeCounts{{}, {}, {}, {}, {}}
	points := map[time.Time]*OutcomeCounts{}
	for _, r := range rows {
		out.add(r.Outcome, r.N, r.Discussed, r.ThumbsUp, r.ThumbsDown)
		for i, k := range [5]string{r.Model, r.Profile, r.Repo, r.Severity, r.Category} {
			if k == "" {
				k = "unknown"
			}
			if groups[i][k] == nil {
				groups[i][k] = &OutcomeCounts{}
			}
			groups[i][k].add(r.Outcome, r.N, r.Discussed, r.ThumbsUp, r.ThumbsDown)
		}
		b := r.Bucket.UTC()
		if points[b] == nil {
			points[b] = &OutcomeCounts{}
		}
		points[b].add(r.Outcome, r.N, r.Discussed, r.ThumbsUp, r.ThumbsDown)
	}
	list := func(m map[string]*OutcomeCounts) []OutcomeGroup {
		gs := make([]OutcomeGroup, 0, len(m))
		for k, c := range m {
			gs = append(gs, OutcomeGroup{Name: k, OutcomeCounts: *c})
		}
		sort.Slice(gs, func(i, k int) bool {
			if a, b := gs[i].Total(), gs[k].Total(); a != b {
				return a > b
			}
			return gs[i].Name < gs[k].Name
		})
		return gs[:min(len(gs), maxOutcomeGroups)]
	}
	out.ByModel, out.ByProfile, out.ByRepo, out.BySeverity, out.ByCategory = list(groups[0]), list(groups[1]), list(groups[2]), list(groups[3]), list(groups[4])
	out.Trend = make([]OutcomePoint, 0, len(points))
	for b, c := range points {
		out.Trend = append(out.Trend, OutcomePoint{Bucket: b, OutcomeCounts: *c})
	}
	sort.Slice(out.Trend, func(i, k int) bool { return out.Trend[i].Bucket.Before(out.Trend[k].Bucket) })
	return out
}

// EmptyOutcomes is a summary with empty lists (for JSON).
func EmptyOutcomes() OutcomeSummary {
	return OutcomeSummary{ByModel: []OutcomeGroup{}, ByProfile: []OutcomeGroup{}, ByRepo: []OutcomeGroup{}, BySeverity: []OutcomeGroup{},
		ByCategory: []OutcomeGroup{}, Trend: []OutcomePoint{}}
}

// resultProfile is the review profile a result reports (CLI 0.12+).
func resultProfile(result json.RawMessage) string {
	var r struct {
		Profile string `json:"profile"`
	}
	if len(result) == 0 || json.Unmarshal(result, &r) != nil {
		return ""
	}
	p := strings.ToLower(strings.TrimSpace(r.Profile))
	if len(p) > 40 {
		return ""
	}
	return p
}

// ResultProfile is resultProfile for the test fake.
func ResultProfile(result json.RawMessage) string { return resultProfile(result) }

// outcomesSQL adds what each counted finding was reported as to
// pr_findings, and the outcomes table (migration 28, issue #179).
const outcomesSQL = `
	ALTER TABLE pr_findings ADD COLUMN severity text NOT NULL DEFAULT 'other',
		ADD COLUMN category text NOT NULL DEFAULT 'other',
		ADD COLUMN model text NOT NULL DEFAULT '',
		ADD COLUMN profile text NOT NULL DEFAULT '';
	UPDATE pr_findings p SET severity = s.severity, category = s.category, model = s.model, profile = s.profile
	FROM (SELECT DISTINCT ON (j.platform, j.host, lower(j.repo), j.number, ` + findingKeySQL + `)
			j.platform, j.host, lower(j.repo) AS repo, j.number, ` + findingKeySQL + ` AS finding,
			CASE WHEN lower(f->>'severity') IN ('critical', 'major', 'minor', 'nitpick') THEN lower(f->>'severity') ELSE 'other' END AS severity,
			CASE WHEN coalesce(trim(f->>'category'), '') ~ '^[A-Za-z0-9_ -]{1,40}$' THEN lower(trim(f->>'category')) ELSE 'other' END AS category,
			j.model, left(lower(trim(coalesce(j.result->>'profile', ''))), 40) AS profile
		FROM jobs j, jsonb_array_elements(CASE WHEN jsonb_typeof(j.result->'findings') = 'array' THEN j.result->'findings' ELSE '[]'::jsonb END) WITH ORDINALITY AS x(f, n)
		WHERE j.kind IN ('review', 'full review') AND j.state = 'done' AND coalesce(f->>'kind', '') <> 'question'
		ORDER BY j.platform, j.host, lower(j.repo), j.number, ` + findingKeySQL + `, j.finished, j.id, n) s
	WHERE p.platform = s.platform AND p.host = s.host AND p.repo = s.repo AND p.number = s.number AND p.finding = s.finding;
	CREATE TABLE finding_outcomes (
		platform    text NOT NULL,
		host        text NOT NULL,
		repo        text NOT NULL,
		number      integer NOT NULL,
		finding     text NOT NULL,
		severity    text NOT NULL,
		category    text NOT NULL,
		model       text NOT NULL,
		profile     text NOT NULL,
		outcome     text NOT NULL,
		replies     integer NOT NULL DEFAULT 0,
		thumbs_up   integer NOT NULL DEFAULT 0,
		thumbs_down integer NOT NULL DEFAULT 0,
		closed      timestamptz NOT NULL,
		PRIMARY KEY (platform, host, repo, number, finding)
	);
	CREATE INDEX finding_outcomes_closed_idx ON finding_outcomes (closed);`

func (p *Postgres) PRFindings(ctx context.Context, platform, host, repo string, number int) ([]PostedFinding, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT finding, severity, category, model, profile FROM pr_findings
		WHERE platform = $1 AND host = $2 AND repo = lower($3) AND number = $4 ORDER BY first_at, finding`, platform, host, repo, number)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PostedFinding
	for rows.Next() {
		var f PostedFinding
		if err := rows.Scan(&f.Key, &f.Severity, &f.Category, &f.Model, &f.Profile); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// RecordOutcomes saves outcomes; a merge request closed again (reopened
// in between) replaces its earlier ones.
func (p *Postgres) RecordOutcomes(ctx context.Context, os []FindingOutcome) error {
	if len(os) == 0 {
		return nil
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, o := range os {
		if _, err := tx.Exec(ctx, `
			INSERT INTO finding_outcomes (platform, host, repo, number, finding, severity, category, model, profile, outcome, replies, thumbs_up, thumbs_down, closed)
			VALUES ($1, $2, lower($3), $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			ON CONFLICT (platform, host, repo, number, finding) DO UPDATE SET severity = EXCLUDED.severity, category = EXCLUDED.category,
				model = EXCLUDED.model, profile = EXCLUDED.profile, outcome = EXCLUDED.outcome, replies = EXCLUDED.replies,
				thumbs_up = EXCLUDED.thumbs_up, thumbs_down = EXCLUDED.thumbs_down, closed = EXCLUDED.closed`,
			o.Platform, o.Host, o.Repo, o.Number, o.Key, o.Severity, o.Category, o.Model, o.Profile, o.Outcome, o.Replies, o.ThumbsUp, o.ThumbsDown, o.Closed); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// outcomes sums the outcomes of merge requests closed in [From, To).
func (p *Postgres) outcomes(ctx context.Context, f ImpactFilter) (OutcomeSummary, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT date_trunc($1, closed AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', model, profile, platform || ':' || host || '/' || repo,
			severity, category, outcome, count(*), count(*) FILTER (WHERE replies > 0), sum(thumbs_up), sum(thumbs_down)
		FROM finding_outcomes WHERE closed >= $2 AND closed < $3
		GROUP BY 1, 2, 3, 4, 5, 6, 7`, f.Granularity, f.From, f.To)
	if err != nil {
		return OutcomeSummary{}, err
	}
	defer rows.Close()
	var rs []OutcomeRow
	for rows.Next() {
		var r OutcomeRow
		if err := rows.Scan(&r.Bucket, &r.Model, &r.Profile, &r.Repo, &r.Severity, &r.Category, &r.Outcome, &r.N, &r.Discussed, &r.ThumbsUp, &r.ThumbsDown); err != nil {
			return OutcomeSummary{}, err
		}
		rs = append(rs, r)
	}
	if err := rows.Err(); err != nil {
		return OutcomeSummary{}, err
	}
	return SummarizeOutcomes(rs), nil
}
