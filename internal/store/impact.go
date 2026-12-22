package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The Impact page (issue #102) shows what the console has done for an
// installation. Everything it reads is kept as rollups, like job_metrics,
// so it covers the whole history even after old jobs are pruned:
//
//   - finding_metrics: findings per day and month, by severity and category,
//     each counted once per merge request (pr_findings, issue #187)
//   - reviewed_prs: each reviewed merge request, with its first review
//   - pr_review_days: which merge requests were reviewed on which day
//   - job_metrics.reviews: review runs (done is every finished job)

// Severities are the finding severities, most severe first.
var Severities = []string{"critical", "major", "minor", "nitpick"}

// KindLabels is the job that picks labels for an issue (issue #221): its
// Number is an issue's, which GitLab numbers apart from merge requests.
const KindLabels = "labels"

// KindLabelTest is the job that shows which labels unsaved settings would
// pick for a merge request. It posts nothing and Impact doesn't count it.
// (Not "label preview": code looks for "review" in kinds.)
const KindLabelTest = "label test"

// KindMR as JobFilter.Kind selects every job about a merge request: all
// but KindLabels.
const KindMR = "mr"

// IsReview reports whether a finished job counts as a review run.
func IsReview(j Job) bool {
	return (j.Kind == "review" || j.Kind == "full review") && j.State == "done"
}

// FindingCount is a number of findings of one severity and category.
type FindingCount struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	Count    int    `json:"count"`
}

// CountFindings counts a review result's findings by severity and
// category. Questions are not findings. Unknown severities count as
// "other", and a missing category as "other".
func CountFindings(result json.RawMessage) []FindingCount {
	return countByKind(ReviewFindings(result))
}

// ReviewFinding is one finding of a review result, with the key that
// identifies it within its merge request across review runs.
type ReviewFinding struct {
	Key      string
	Severity string
	Category string
}

// ReviewFindings lists a review result's findings (not its questions),
// with severities and categories normalized as CountFindings does.
func ReviewFindings(result json.RawMessage) []ReviewFinding {
	if len(result) == 0 {
		return nil
	}
	var r struct {
		Findings []struct {
			Path        string `json:"path"`
			Severity    string `json:"severity"`
			Category    string `json:"category"`
			Title       string `json:"title"`
			Kind        string `json:"kind"`
			Fingerprint string `json:"fingerprint"`
		} `json:"findings"`
	}
	if json.Unmarshal(result, &r) != nil {
		return nil
	}
	out := make([]ReviewFinding, 0, len(r.Findings))
	for _, f := range r.Findings {
		if f.Kind == "question" {
			continue
		}
		out = append(out, ReviewFinding{Key: findingKey(f.Fingerprint, f.Path, f.Category, f.Title),
			Severity: normSeverity(f.Severity), Category: normCategory(f.Category)})
	}
	return out
}

// findingKey identifies a finding within a merge request (issue #187):
// the CLI's fingerprint, which it uses itself not to post a finding twice,
// or for results without one, a hash of the file, category and title.
// findingKeySQL computes the same from a stored result.
func findingKey(fingerprint, path, category, title string) string {
	if fp := strings.TrimSpace(fingerprint); fp != "" {
		return fp
	}
	sum := sha256.Sum256([]byte(strings.ToLower(path) + "|" + strings.ToLower(strings.Trim(category, " ")) + "|" + strings.ToLower(strings.Trim(title, " "))))
	return "t:" + hex.EncodeToString(sum[:16])
}

// findingKeySQL is findingKey for a finding f in SQL.
const findingKeySQL = `coalesce(nullif(trim(f->>'fingerprint'), ''), 't:' || left(encode(sha256(convert_to(lower(coalesce(f->>'path', '')) || '|' ||
	lower(trim(coalesce(f->>'category', ''))) || '|' || lower(trim(coalesce(f->>'title', ''))), 'UTF8')), 'hex'), 32))`

// countByKind counts findings by severity and category, in the order
// they first appear.
func countByKind(fs []ReviewFinding) []FindingCount {
	by := map[[2]string]int{}
	var order [][2]string
	for _, f := range fs {
		k := [2]string{f.Severity, f.Category}
		if by[k] == 0 {
			order = append(order, k)
		}
		by[k]++
	}
	out := make([]FindingCount, 0, len(order))
	for _, k := range order {
		out = append(out, FindingCount{Severity: k[0], Category: k[1], Count: by[k]})
	}
	return out
}

// NewFindings is the findings of a review run that weren't reported for
// the same merge request before: seen holds the keys already counted, and
// is updated. A finding a later run reports again counts once (issue #187).
func NewFindings(result json.RawMessage, seen map[string]bool) []FindingCount {
	var fresh []ReviewFinding
	for _, f := range ReviewFindings(result) {
		if !seen[f.Key] {
			seen[f.Key] = true
			fresh = append(fresh, f)
		}
	}
	return countByKind(fresh)
}

func normSeverity(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, v := range Severities {
		if s == v {
			return s
		}
	}
	return "other"
}

func normCategory(c string) string {
	c = strings.ToLower(strings.TrimSpace(c))
	if c == "" || len(c) > 40 {
		return "other"
	}
	for _, r := range c {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != ' ' {
			return "other"
		}
	}
	return c
}

// ImpactFilter selects the Impact summary's period. Granularity is the
// trend's bucket: Daily or Monthly.
type ImpactFilter struct {
	From, To    time.Time
	Granularity string
	// Top is how many repositories the top lists hold (0: none).
	Top int
}

// Impact is what the console did in a period.
type Impact struct {
	// PRsReviewed counts distinct merge requests with a review run in the
	// period; ReviewRuns every review run (a push can review again).
	PRsReviewed int `json:"prs_reviewed"`
	ReviewRuns  int `json:"review_runs"`
	// ActiveRepos have had a review run in the period.
	ActiveRepos int `json:"active_repos"`
	// PRsWithDiagram are merge requests with a flow diagram drawn or kept
	// in the period (issue #161).
	PRsWithDiagram int `json:"prs_with_diagram"`
	// ByLabel counts merge requests by the project labels reviews picked
	// (issue #162), most first; at most maxImpactLabels.
	ByLabel []LabelCount `json:"by_label"`
	// IssuesLabelled are issues a label was picked for (suggested or set)
	// in the period, and IssuesByLabel how many per label (issue #221).
	IssuesLabelled int               `json:"issues_labelled"`
	IssuesByLabel  []IssueLabelCount `json:"issues_by_label"`
	Findings       int               `json:"findings"`
	// BySeverity is critical, major, minor, nitpick and other.
	BySeverity map[string]int `json:"by_severity"`
	ByCategory []FindingCount `json:"by_category"`
	// SecurityFindings are findings in the security category.
	SecurityFindings int `json:"security_findings"`
	Comments         int `json:"comments"`
	// Approvals counts approvals the bot gave on the code host (a review
	// that approved; one already approved isn't counted again).
	Approvals int `json:"approvals"`
	// FirstReviews are merge requests first reviewed in the period, and
	// MedianFirstReviewMS the median time from the webhook to their first
	// review's comments (including the wait after a push).
	FirstReviews        int           `json:"first_reviews"`
	MedianFirstReviewMS int64         `json:"median_first_review_ms"`
	Scored              int           `json:"scored"`
	QualitySum          int64         `json:"quality_sum"`
	SecuritySum         int64         `json:"security_sum"`
	MaintainabilitySum  int64         `json:"maintainability_sum"`
	Trend               []ImpactPoint `json:"trend"`
	TopByReviews        []RepoCount   `json:"top_by_reviews"`
	TopByFindings       []RepoCount   `json:"top_by_findings"`
	// Outcomes is what became of posted findings whose merge requests
	// closed in the period (issue #179).
	Outcomes OutcomeSummary `json:"outcomes"`
	// LateMerges are merge requests merged while their review ran
	// (issue #218): nobody saw the findings before the merge.
	LateMerges LateMerges `json:"late_merges"`
}

// LateMerges counts merge requests merged before their review finished.
type LateMerges struct {
	// PRs merged before a review of them finished, and Serious those whose
	// late review had a critical or major finding.
	PRs     int `json:"prs"`
	Serious int `json:"serious"`
	// Repos are the repositories with the most, most first.
	Repos []LateMergeRepo `json:"repos"`
}

// LateMergeRepo is a repository's merge requests merged before their
// review finished.
type LateMergeRepo struct {
	Platform string `json:"platform"`
	Host     string `json:"host"`
	Repo     string `json:"repo"`
	PRs      int    `json:"prs"`
	Serious  int    `json:"serious"`
}

// maxLateMergeRepos bounds LateMerges.Repos.
const maxLateMergeRepos = 10

// Serious reports whether a review result has a critical or major
// finding (not a question).
func Serious(result json.RawMessage) bool {
	for _, f := range ReviewFindings(result) {
		if f.Severity == "critical" || f.Severity == "major" {
			return true
		}
	}
	return false
}

// ImpactPoint is one trend bucket.
type ImpactPoint struct {
	Bucket             time.Time      `json:"bucket"`
	Reviews            int            `json:"reviews"`
	Comments           int            `json:"comments,omitempty"` // dashboards only
	Findings           map[string]int `json:"findings"`           // by severity
	Scored             int            `json:"scored"`
	QualitySum         int64          `json:"quality_sum"`
	SecuritySum        int64          `json:"security_sum"`
	MaintainabilitySum int64          `json:"maintainability_sum"`
}

// RepoCount is a repository with a count (reviews or findings).
type RepoCount struct {
	Platform string `json:"platform"`
	Host     string `json:"host"`
	Repo     string `json:"repo"`
	Count    int    `json:"count"`
}

// impactSQL creates the Impact rollups and fills them from the jobs
// already stored (migration 19).
const impactSQL = `
	ALTER TABLE job_metrics ADD COLUMN reviews integer NOT NULL DEFAULT 0;
	CREATE TABLE finding_metrics (
		granularity text NOT NULL,
		bucket      timestamptz NOT NULL,
		platform    text NOT NULL,
		host        text NOT NULL,
		repo        text NOT NULL,
		severity    text NOT NULL,
		category    text NOT NULL,
		findings    integer NOT NULL DEFAULT 0,
		PRIMARY KEY (granularity, bucket, platform, host, repo, severity, category)
	);
	CREATE INDEX finding_metrics_bucket_idx ON finding_metrics (granularity, bucket);
	CREATE TABLE reviewed_prs (
		platform         text NOT NULL,
		host             text NOT NULL,
		repo             text NOT NULL,
		number           integer NOT NULL,
		first_at         timestamptz NOT NULL,
		first_latency_ms bigint NOT NULL,
		PRIMARY KEY (platform, host, repo, number)
	);
	CREATE INDEX reviewed_prs_first_idx ON reviewed_prs (first_at);
	CREATE TABLE pr_review_days (
		day      date NOT NULL,
		platform text NOT NULL,
		host     text NOT NULL,
		repo     text NOT NULL,
		number   integer NOT NULL,
		PRIMARY KEY (day, platform, host, repo, number)
	);` + impactBackfill

// impactBackfill fills the Impact rollups from stored jobs. Rows already
// there are kept, so it only adds what is missing.
const impactBackfill = `
	UPDATE job_metrics m SET reviews = s.n
	FROM (SELECT g, date_trunc(g, finished AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket, platform, host, lower(repo) AS repo, count(*) AS n
		FROM jobs, unnest(ARRAY['hour', 'day', 'month']) AS g
		WHERE kind IN ('review', 'full review') AND state = 'done' GROUP BY 1, 2, 3, 4, 5) s
	WHERE m.granularity = s.g AND m.bucket = s.bucket AND m.platform = s.platform AND m.host = s.host AND m.repo = s.repo AND m.reviews = 0;
	INSERT INTO finding_metrics (granularity, bucket, platform, host, repo, severity, category, findings)
	SELECT g, date_trunc(g, j.finished AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', j.platform, j.host, lower(j.repo),
		CASE WHEN lower(f->>'severity') IN ('critical', 'major', 'minor', 'nitpick') THEN lower(f->>'severity') ELSE 'other' END,
		CASE WHEN coalesce(trim(f->>'category'), '') ~ '^[A-Za-z0-9_ -]{1,40}$' THEN lower(trim(f->>'category')) ELSE 'other' END,
		count(*)
	FROM jobs j, unnest(ARRAY['day', 'month']) AS g, jsonb_array_elements(CASE WHEN jsonb_typeof(j.result->'findings') = 'array' THEN j.result->'findings' ELSE '[]'::jsonb END) AS f
	WHERE j.kind IN ('review', 'full review') AND j.state = 'done' AND coalesce(f->>'kind', '') <> 'question'
	GROUP BY 1, 2, 3, 4, 5, 6, 7
	ON CONFLICT DO NOTHING;
	INSERT INTO reviewed_prs (platform, host, repo, number, first_at, first_latency_ms)
	SELECT DISTINCT ON (platform, host, lower(repo), number) platform, host, lower(repo), number, finished,
		greatest(0, extract(epoch FROM (finished - enqueued)) * 1000)::bigint
	FROM jobs WHERE kind IN ('review', 'full review') AND state = 'done'
	ORDER BY platform, host, lower(repo), number, finished
	ON CONFLICT DO NOTHING;
	INSERT INTO pr_review_days (day, platform, host, repo, number)
	SELECT DISTINCT (finished AT TIME ZONE 'UTC')::date, platform, host, lower(repo), number
	FROM jobs WHERE kind IN ('review', 'full review') AND state = 'done'
	ON CONFLICT DO NOTHING;`

// diagramSQL adds flow diagrams to jobs and a table of the merge requests
// that got one, by day, for Impact (migration 25, issue #161).
const diagramSQL = `
	ALTER TABLE jobs ADD COLUMN diagram boolean NOT NULL DEFAULT false, ADD COLUMN diagram_tokens integer NOT NULL DEFAULT 0;
	CREATE TABLE pr_diagram_days (
		day      date NOT NULL,
		platform text NOT NULL,
		host     text NOT NULL,
		repo     text NOT NULL,
		number   integer NOT NULL,
		PRIMARY KEY (day, platform, host, repo, number)
	);`

// labelsSQL adds the labels reviews pick to jobs, and a table of the merge
// requests that got each, by day, for Impact (migration 26, issue #162).
// jobs.labels is NULL when labels were off.
const labelsSQL = `
	ALTER TABLE jobs ADD COLUMN labels text[], ADD COLUMN labels_applied text[] NOT NULL DEFAULT '{}',
		ADD COLUMN labels_tokens integer NOT NULL DEFAULT 0;
	CREATE TABLE pr_label_days (
		day      date NOT NULL,
		platform text NOT NULL,
		host     text NOT NULL,
		repo     text NOT NULL,
		number   integer NOT NULL,
		label    text NOT NULL,
		PRIMARY KEY (day, platform, host, repo, number, label)
	);`

// uniqueFindingsSQL counts findings once per merge request (migration 27,
// issue #187). pr_findings holds the findings counted for each merge
// request. It is filled from the stored jobs, and finding_metrics loses
// the findings that a stored job reported again for the same merge
// request (rollups of jobs already pruned stay as they were).
const uniqueFindingsSQL = `
	CREATE TABLE pr_findings (
		platform text NOT NULL,
		host     text NOT NULL,
		repo     text NOT NULL,
		number   integer NOT NULL,
		finding  text NOT NULL,
		first_at timestamptz NOT NULL,
		PRIMARY KEY (platform, host, repo, number, finding)
	);
	CREATE TEMP TABLE stored_findings ON COMMIT DROP AS
	SELECT j.finished, j.platform, j.host, lower(j.repo) AS repo,
		CASE WHEN lower(f->>'severity') IN ('critical', 'major', 'minor', 'nitpick') THEN lower(f->>'severity') ELSE 'other' END AS severity,
		CASE WHEN coalesce(trim(f->>'category'), '') ~ '^[A-Za-z0-9_ -]{1,40}$' THEN lower(trim(f->>'category')) ELSE 'other' END AS category,
		row_number() OVER (PARTITION BY j.platform, j.host, lower(j.repo), j.number, ` + findingKeySQL + ` ORDER BY j.finished, j.id, n) AS seq,
		j.number, ` + findingKeySQL + ` AS finding
	FROM jobs j, jsonb_array_elements(CASE WHEN jsonb_typeof(j.result->'findings') = 'array' THEN j.result->'findings' ELSE '[]'::jsonb END) WITH ORDINALITY AS x(f, n)
	WHERE j.kind IN ('review', 'full review') AND j.state = 'done' AND coalesce(f->>'kind', '') <> 'question';
	INSERT INTO pr_findings (platform, host, repo, number, finding, first_at)
	SELECT platform, host, repo, number, finding, finished FROM stored_findings WHERE seq = 1;
	UPDATE finding_metrics m SET findings = greatest(0, m.findings - s.n)
	FROM (SELECT g, date_trunc(g, finished AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket, platform, host, repo, severity, category, count(*) AS n
		FROM stored_findings, unnest(ARRAY['day', 'month']) AS g WHERE seq > 1 GROUP BY 1, 2, 3, 4, 5, 6, 7) s
	WHERE m.granularity = s.g AND m.bucket = s.bucket AND m.platform = s.platform AND m.host = s.host AND m.repo = s.repo
		AND m.severity = s.severity AND m.category = s.category;
	DELETE FROM finding_metrics WHERE findings = 0;`

// LabelCount is how many merge requests got a label.
type LabelCount struct {
	Label string `json:"label"`
	PRs   int    `json:"prs"`
}

// IssueLabelCount is how many issues got a label.
type IssueLabelCount struct {
	Label  string `json:"label"`
	Issues int    `json:"issues"`
}

// issueLabelsSQL adds a table of the issues that got each label, by day,
// for Impact (migration 31, issue #221).
const issueLabelsSQL = `
	CREATE TABLE issue_label_days (
		day      date NOT NULL,
		platform text NOT NULL,
		host     text NOT NULL,
		repo     text NOT NULL,
		number   integer NOT NULL,
		label    text NOT NULL,
		PRIMARY KEY (day, platform, host, repo, number, label)
	);`

// maxImpactLabels bounds Impact's labels.
const maxImpactLabels = 200

// lateMergesSQL adds jobs.ended and late_merges, the merge requests merged
// while a review of them ran, kept for Impact like the other rollups
// (migration 30, issue #218). serious: a late review had a critical or
// major finding. Only merges count; closed merge requests are in jobs.ended.
const lateMergesSQL = `
	ALTER TABLE jobs ADD COLUMN ended text NOT NULL DEFAULT '';
	CREATE INDEX jobs_ended_idx ON jobs (ended, id DESC) WHERE ended <> '';
	CREATE TABLE late_merges (
		platform text NOT NULL,
		host     text NOT NULL,
		repo     text NOT NULL,
		number   integer NOT NULL,
		at       timestamptz NOT NULL,
		serious  boolean NOT NULL DEFAULT false,
		PRIMARY KEY (platform, host, repo, number)
	);
	CREATE INDEX late_merges_at_idx ON late_merges (at);`

// recordImpact adds a finished review run to the Impact rollups, in the
// job's insert transaction.
func recordImpact(ctx context.Context, tx pgx.Tx, j Job) error {
	if j.Ended == EndedMerged && j.State == "done" {
		// A merge request merges once: the first late review dates it,
		// and any late review with a serious finding marks it.
		if _, err := tx.Exec(ctx, `
			INSERT INTO late_merges (platform, host, repo, number, at, serious) VALUES ($1, $2, lower($3), $4, $5, $6)
			ON CONFLICT (platform, host, repo, number) DO UPDATE SET serious = late_merges.serious OR EXCLUDED.serious`,
			j.Platform, j.Host, j.Repo, j.Number, j.Finished, Serious(j.Result)); err != nil {
			return err
		}
	}
	if j.Diagram && j.State == "done" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO pr_diagram_days (day, platform, host, repo, number) VALUES (($1::timestamptz AT TIME ZONE 'UTC')::date, $2, $3, lower($4), $5)
			ON CONFLICT DO NOTHING`, j.Finished, j.Platform, j.Host, j.Repo, j.Number); err != nil {
			return err
		}
	}
	if j.State == "done" {
		table := "pr_label_days"
		if j.Kind == KindLabels {
			table = "issue_label_days"
		}
		for _, l := range j.Labels {
			if _, err := tx.Exec(ctx, `
				INSERT INTO `+table+` (day, platform, host, repo, number, label) VALUES (($1::timestamptz AT TIME ZONE 'UTC')::date, $2, $3, lower($4), $5, $6)
				ON CONFLICT DO NOTHING`, j.Finished, j.Platform, j.Host, j.Repo, j.Number, l); err != nil {
				return err
			}
		}
	}
	if !IsReview(j) {
		return nil
	}
	// Only findings not counted for this merge request before: a run
	// after a push reports the ones still there again.
	var fresh []ReviewFinding
	seen := map[string]bool{}
	profile := resultProfile(j.Result)
	for _, f := range ReviewFindings(j.Result) {
		if seen[f.Key] {
			continue
		}
		seen[f.Key] = true
		tag, err := tx.Exec(ctx, `
			INSERT INTO pr_findings (platform, host, repo, number, finding, first_at, severity, category, model, profile)
			VALUES ($1, $2, lower($3), $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT DO NOTHING`, j.Platform, j.Host, j.Repo, j.Number, f.Key, j.Finished, f.Severity, f.Category, j.Model, profile)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			fresh = append(fresh, f)
		}
	}
	for _, f := range countByKind(fresh) {
		if _, err := tx.Exec(ctx, `
			INSERT INTO finding_metrics (granularity, bucket, platform, host, repo, severity, category, findings)
			SELECT g, date_trunc(g, $1::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', $2, $3, lower($4), $5, $6, $7
			FROM unnest(ARRAY['day', 'month']) AS g
			ON CONFLICT (granularity, bucket, platform, host, repo, severity, category) DO UPDATE SET
				findings = finding_metrics.findings + EXCLUDED.findings`,
			j.Finished, j.Platform, j.Host, j.Repo, f.Severity, f.Category, f.Count); err != nil {
			return err
		}
	}
	latency := max(0, j.Finished.Sub(j.Enqueued).Milliseconds())
	if _, err := tx.Exec(ctx, `
		INSERT INTO reviewed_prs (platform, host, repo, number, first_at, first_latency_ms) VALUES ($1, $2, lower($3), $4, $5, $6)
		ON CONFLICT DO NOTHING`, j.Platform, j.Host, j.Repo, j.Number, j.Finished, latency); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO pr_review_days (day, platform, host, repo, number) VALUES (($1::timestamptz AT TIME ZONE 'UTC')::date, $2, $3, lower($4), $5)
		ON CONFLICT DO NOTHING`, j.Finished, j.Platform, j.Host, j.Repo, j.Number)
	return err
}

func (p *Postgres) Impact(ctx context.Context, f ImpactFilter) (*Impact, error) {
	if f.Granularity != Monthly {
		f.Granularity = Daily
	}
	out := &Impact{BySeverity: map[string]int{}, ByCategory: []FindingCount{}, Trend: []ImpactPoint{}, TopByReviews: []RepoCount{}, TopByFindings: []RepoCount{}}
	// Rollup buckets are UTC days or months: a bucket counts when it
	// starts inside [From, To).
	if err := p.pool.QueryRow(ctx, `
		SELECT coalesce(sum(reviews), 0), coalesce(sum(comments), 0), coalesce(sum(scored), 0), coalesce(sum(quality_sum), 0),
			coalesce(sum(security_sum), 0), coalesce(sum(maintainability_sum), 0), coalesce(sum(approvals), 0)
		FROM job_metrics WHERE granularity = $1 AND bucket >= $2 AND bucket < $3`, f.Granularity, f.From, f.To).
		Scan(&out.ReviewRuns, &out.Comments, &out.Scored, &out.QualitySum, &out.SecuritySum, &out.MaintainabilitySum, &out.Approvals); err != nil {
		return nil, err
	}
	if err := p.pool.QueryRow(ctx, `
		SELECT count(DISTINCT (platform, host, repo, number)), count(DISTINCT (platform, host, repo))
		FROM pr_review_days WHERE day >= ($1::timestamptz AT TIME ZONE 'UTC')::date AND day < ($2::timestamptz AT TIME ZONE 'UTC')::date`, f.From, f.To).
		Scan(&out.PRsReviewed, &out.ActiveRepos); err != nil {
		return nil, err
	}
	if err := p.pool.QueryRow(ctx, `
		SELECT count(DISTINCT (platform, host, repo, number))
		FROM pr_diagram_days WHERE day >= ($1::timestamptz AT TIME ZONE 'UTC')::date AND day < ($2::timestamptz AT TIME ZONE 'UTC')::date`, f.From, f.To).
		Scan(&out.PRsWithDiagram); err != nil {
		return nil, err
	}
	lrows, err := p.pool.Query(ctx, `
		SELECT label, count(DISTINCT (platform, host, repo, number)) AS prs
		FROM pr_label_days WHERE day >= ($1::timestamptz AT TIME ZONE 'UTC')::date AND day < ($2::timestamptz AT TIME ZONE 'UTC')::date
		GROUP BY label ORDER BY prs DESC, label LIMIT $3`, f.From, f.To, maxImpactLabels)
	if err != nil {
		return nil, err
	}
	out.ByLabel = []LabelCount{}
	for lrows.Next() {
		var lc LabelCount
		if err := lrows.Scan(&lc.Label, &lc.PRs); err != nil {
			lrows.Close()
			return nil, err
		}
		out.ByLabel = append(out.ByLabel, lc)
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}
	if err := p.pool.QueryRow(ctx, `
		SELECT count(DISTINCT (platform, host, repo, number))
		FROM issue_label_days WHERE day >= ($1::timestamptz AT TIME ZONE 'UTC')::date AND day < ($2::timestamptz AT TIME ZONE 'UTC')::date`, f.From, f.To).
		Scan(&out.IssuesLabelled); err != nil {
		return nil, err
	}
	irows, err := p.pool.Query(ctx, `
		SELECT label, count(DISTINCT (platform, host, repo, number)) AS issues
		FROM issue_label_days WHERE day >= ($1::timestamptz AT TIME ZONE 'UTC')::date AND day < ($2::timestamptz AT TIME ZONE 'UTC')::date
		GROUP BY label ORDER BY issues DESC, label LIMIT $3`, f.From, f.To, maxImpactLabels)
	if err != nil {
		return nil, err
	}
	if out.IssuesByLabel, err = pgx.AppendRows([]IssueLabelCount{}, irows, pgx.RowToStructByPos[IssueLabelCount]); err != nil {
		return nil, err
	}
	var median *float64
	if err := p.pool.QueryRow(ctx, `
		SELECT count(*), percentile_cont(0.5) WITHIN GROUP (ORDER BY first_latency_ms)
		FROM reviewed_prs WHERE first_at >= $1 AND first_at < $2`, f.From, f.To).Scan(&out.FirstReviews, &median); err != nil {
		return nil, err
	}
	if median != nil {
		out.MedianFirstReviewMS = int64(*median)
	}
	rows, err := p.pool.Query(ctx, `
		SELECT severity, category, sum(findings) FROM finding_metrics
		WHERE granularity = $1 AND bucket >= $2 AND bucket < $3 GROUP BY 1, 2 ORDER BY 3 DESC, 1, 2`, f.Granularity, f.From, f.To)
	if err != nil {
		return nil, err
	}
	cats := map[string]int{}
	var catOrder []string
	for rows.Next() {
		var fc FindingCount
		if err := rows.Scan(&fc.Severity, &fc.Category, &fc.Count); err != nil {
			rows.Close()
			return nil, err
		}
		out.Findings += fc.Count
		out.BySeverity[fc.Severity] += fc.Count
		if fc.Category == "security" {
			out.SecurityFindings += fc.Count
		}
		if _, ok := cats[fc.Category]; !ok {
			catOrder = append(catOrder, fc.Category)
		}
		cats[fc.Category] += fc.Count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, c := range catOrder {
		out.ByCategory = append(out.ByCategory, FindingCount{Category: c, Count: cats[c]})
	}
	sortCounts(out.ByCategory)

	// The trend: review runs and scores from job_metrics, findings from
	// finding_metrics, by bucket.
	points := map[time.Time]*ImpactPoint{}
	point := func(b time.Time) *ImpactPoint {
		b = b.UTC()
		if points[b] == nil {
			points[b] = &ImpactPoint{Bucket: b, Findings: map[string]int{}}
		}
		return points[b]
	}
	rows, err = p.pool.Query(ctx, `
		SELECT bucket, sum(reviews), sum(scored), sum(quality_sum), sum(security_sum), sum(maintainability_sum)
		FROM job_metrics WHERE granularity = $1 AND bucket >= $2 AND bucket < $3 GROUP BY 1`, f.Granularity, f.From, f.To)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var b time.Time
		var ip ImpactPoint
		if err := rows.Scan(&b, &ip.Reviews, &ip.Scored, &ip.QualitySum, &ip.SecuritySum, &ip.MaintainabilitySum); err != nil {
			rows.Close()
			return nil, err
		}
		pt := point(b)
		pt.Reviews, pt.Scored, pt.QualitySum, pt.SecuritySum, pt.MaintainabilitySum = ip.Reviews, ip.Scored, ip.QualitySum, ip.SecuritySum, ip.MaintainabilitySum
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = p.pool.Query(ctx, `
		SELECT bucket, severity, sum(findings) FROM finding_metrics
		WHERE granularity = $1 AND bucket >= $2 AND bucket < $3 GROUP BY 1, 2`, f.Granularity, f.From, f.To)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var b time.Time
		var sev string
		var n int
		if err := rows.Scan(&b, &sev, &n); err != nil {
			rows.Close()
			return nil, err
		}
		point(b).Findings[sev] += n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out.Trend = SortedPoints(points)
	if out.Outcomes, err = p.outcomes(ctx, f); err != nil {
		return nil, err
	}
	if out.LateMerges, err = p.lateMerges(ctx, f); err != nil {
		return nil, err
	}

	if f.Top > 0 {
		if out.TopByReviews, err = p.topRepos(ctx, `SELECT platform, host, repo, sum(reviews) FROM job_metrics
			WHERE granularity = $1 AND bucket >= $2 AND bucket < $3 GROUP BY 1, 2, 3 HAVING sum(reviews) > 0 ORDER BY 4 DESC, 3 LIMIT $4`, f); err != nil {
			return nil, err
		}
		if out.TopByFindings, err = p.topRepos(ctx, `SELECT platform, host, repo, sum(findings) FROM finding_metrics
			WHERE granularity = $1 AND bucket >= $2 AND bucket < $3 GROUP BY 1, 2, 3 ORDER BY 4 DESC, 3 LIMIT $4`, f); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (p *Postgres) topRepos(ctx context.Context, q string, f ImpactFilter) ([]RepoCount, error) {
	rows, err := p.pool.Query(ctx, q, f.Granularity, f.From, f.To, f.Top)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RepoCount{}
	for rows.Next() {
		var r RepoCount
		if err := rows.Scan(&r.Platform, &r.Host, &r.Repo, &r.Count); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// sortCounts orders by count, most first, then by category.
func sortCounts(cs []FindingCount) {
	sort.SliceStable(cs, func(i, k int) bool {
		if cs[i].Count != cs[k].Count {
			return cs[i].Count > cs[k].Count
		}
		return cs[i].Category < cs[k].Category
	})
}

// SortedPoints returns the trend points oldest first.
func SortedPoints(m map[time.Time]*ImpactPoint) []ImpactPoint {
	out := make([]ImpactPoint, 0, len(m))
	for _, p := range m {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Bucket.Before(out[k].Bucket) })
	return out
}

// SortCounts is sortCounts for the test fake.
func SortCounts(cs []FindingCount) { sortCounts(cs) }

// lateMerges counts the merge requests merged before their review
// finished, in the period.
func (p *Postgres) lateMerges(ctx context.Context, f ImpactFilter) (LateMerges, error) {
	out := LateMerges{Repos: []LateMergeRepo{}}
	rows, err := p.pool.Query(ctx, `
		SELECT platform, host, repo, count(*), count(*) FILTER (WHERE serious) FROM late_merges
		WHERE at >= $1 AND at < $2 GROUP BY 1, 2, 3 ORDER BY 4 DESC, 5 DESC, 3`, f.From, f.To)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var r LateMergeRepo
		if err := rows.Scan(&r.Platform, &r.Host, &r.Repo, &r.PRs, &r.Serious); err != nil {
			return out, err
		}
		out.PRs += r.PRs
		out.Serious += r.Serious
		if len(out.Repos) < maxLateMergeRepos {
			out.Repos = append(out.Repos, r)
		}
	}
	return out, rows.Err()
}

// SortLateMergeRepos orders repositories as Impact lists them and keeps
// the first maxLateMergeRepos (for the test fake).
func SortLateMergeRepos(rs []LateMergeRepo) []LateMergeRepo {
	sort.SliceStable(rs, func(i, k int) bool {
		if rs[i].PRs != rs[k].PRs {
			return rs[i].PRs > rs[k].PRs
		}
		if rs[i].Serious != rs[k].Serious {
			return rs[i].Serious > rs[k].Serious
		}
		return rs[i].Repo < rs[k].Repo
	})
	if len(rs) > maxLateMergeRepos {
		rs = rs[:maxLateMergeRepos]
	}
	return rs
}
