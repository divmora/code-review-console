import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { get } from "../api";
import JobsChart, { fillBuckets, Point, Series } from "../Chart";
import { fmtDayUTC, fmtDur, fmtMonthUTC, fmtNum } from "../format";
import { avg, ScoreChart, ScoreLegend, ScoreSums, scoreKinds } from "../scores";
import { Empty, errMsg, Locked, NativeSelect, Note, Panel, Sub, Toolbar, useFeature, useToast } from "../ui";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";

// Impact: what the console has done for this installation, read from its
// own database (nothing leaves it).

type Count = { severity?: string; category?: string; platform?: string; host?: string; repo?: string; count: number };
type ImpactPoint = { bucket: string; reviews: number; findings: Record<string, number>; scored: number; quality_sum: number; security_sum: number; maintainability_sum: number };
type Impact = {
  range: string; from: string; to: string; through: string; granularity: string; licensed: boolean;
  prs_reviewed: number; review_runs: number; active_repos: number; prs_with_diagram?: number; findings: number; by_severity: Record<string, number>;
  by_category: Count[]; security_findings: number; comments: number; approvals: number; first_reviews: number; median_first_review_ms: number;
  scored: number; quality_sum: number; security_sum: number; maintainability_sum: number;
  trend: ImpactPoint[]; top_by_reviews: Count[]; top_by_findings: Count[];
  by_label?: { label: string; prs: number }[];
  issues_labelled?: number;
  issues_by_label?: { label: string; issues: number }[];
  outcomes?: Outcomes;
  // Merge requests merged before their review finished (issue #218).
  late_merges?: LateMerges;
};

type LateMergeRepo = { platform: string; host: string; repo: string; prs: number; serious: number };
type LateMerges = { prs: number; serious: number; repos: LateMergeRepo[] };

// Finding outcomes (issue #179): what became of posted findings whose
// merge requests closed in the period.
type OutcomeCounts = {
  fixed: number; resolved: number; disputed: number; ignored: number; abandoned: number; unknown: number;
  discussed: number; thumbs_up: number; thumbs_down: number;
};
type OutcomeGroup = OutcomeCounts & { name: string };
type Outcomes = OutcomeCounts & {
  by_model: OutcomeGroup[]; by_profile: OutcomeGroup[]; by_repo: OutcomeGroup[]; by_severity: OutcomeGroup[]; by_category: OutcomeGroup[];
  trend: (OutcomeCounts & { bucket: string })[];
};

const outcomeKinds: [keyof OutcomeCounts, string, string][] = [
  ["fixed", "Fixed", "--st-done"],
  ["resolved", "Resolved", "--st-skip"],
  ["disputed", "Disputed", "--st-fail"],
  ["ignored", "Ignored", "--warning"],
];
const outcomeGroupings: [string, string][] = [
  ["by_model", "Model"],
  ["by_profile", "Profile"],
  ["by_repo", "Repository"],
  ["by_severity", "Severity"],
  ["by_category", "Category"],
];

const rated = (c: OutcomeCounts) => c.fixed + c.resolved + c.disputed + c.ignored;
const pct = (n: number, of: number) => (of ? Math.round((100 * n) / of) + "%" : "–");

function OutcomeSection({ d, o }: { d: Impact; o: Outcomes }) {
  const [by, setBy] = useState("by_model");
  const groups = ((o as any)[by] as OutcomeGroup[]) ?? [];
  const pts = fillBuckets({ granularity: d.granularity, from: d.from, to: d.to, today_tokens: 0, daily_token_budget: 0,
    points: o.trend.map((p) => ({ ...p, reviews: 0 } as unknown as Point)) }) as Point[];
  const shown = d.range === "all" ? pts.slice(Math.max(0, pts.findIndex((p: any) => rated(p) > 0))) : pts;
  return (
    <Section title="What happened to findings" description="Findings posted inline, by what became of them when their merge request closed: fixed (the commented lines changed), resolved without a change, disputed with a 👎, or merged with the thread open.">
      <div className="grid gap-4 lg:grid-cols-2">
        <div className="grid content-start gap-3">
          <Bars rows={outcomeKinds.map(([k, label, c]) => [label, o[k], c] as [string, number, string])} />
          <Sub>
            {fmtNum(o.discussed)} discussed (a human replied) · {fmtNum(o.thumbs_up)} 👍 · {fmtNum(o.thumbs_down)} 👎
            {o.abandoned + o.unknown > 0 && <> · not rated: {fmtNum(o.abandoned)} on merge requests closed unmerged, {fmtNum(o.unknown)} where a change can't be told</>}
          </Sub>
        </div>
        <div className="grid content-start gap-3">
          <Legend items={outcomeKinds} />
          <JobsChart points={shown} granularity={d.granularity} series={outcomeKinds as Series} label={`Finding outcomes per ${d.granularity}, by when merge requests closed`} />
        </div>
      </div>
      <div className="flex items-center gap-2">
        <span className="text-sm text-muted-foreground">Acceptance by</span>
        <NativeSelect className="w-auto" aria-label="Group outcomes by" value={by} onChange={(e) => setBy(e.target.value)}>
          {outcomeGroupings.map(([v, label]) => (
            <option key={v} value={v}>
              {label}
            </option>
          ))}
        </NativeSelect>
      </div>
      {!groups.length ? (
        <Sub>Nothing in this period.</Sub>
      ) : (
        <Panel>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="pl-4">{outcomeGroupings.find(([v]) => v === by)?.[1]}</TableHead>
                <TableHead className="text-right">Rated</TableHead>
                <TableHead className="text-right">Accepted</TableHead>
                <TableHead className="text-right">Dismissed</TableHead>
                <TableHead className="pr-4 text-right">Discussed</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {groups.map((g) => (
                <TableRow key={g.name}>
                  <TableCell className="pl-4 font-medium">{g.name}</TableCell>
                  <TableCell className="text-right tabular-nums">{fmtNum(rated(g))}</TableCell>
                  <TableCell className="text-right tabular-nums">{pct(g.fixed, rated(g))}</TableCell>
                  <TableCell className="text-right tabular-nums">{pct(g.resolved + g.disputed, rated(g))}</TableCell>
                  <TableCell className="pr-4 text-right tabular-nums">{fmtNum(g.discussed)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </Panel>
      )}
    </Section>
  );
}

const severities: [string, string, string][] = [
  ["critical", "Critical", "--st-fail"],
  ["major", "Major", "--warning"],
  ["minor", "Minor", "--sc-quality"],
  ["nitpick", "Nitpick", "--st-skip"],
  ["other", "Other", "--muted-foreground"],
];
const ranges: [string, string][] = [
  ["30d", "Last 30 days"],
  ["90d", "Last 90 days"],
  ["365d", "Last 12 months"],
  ["all", "All history"],
];

// reviewsLink opens Reviews filtered to what a number on this page
// counts, over the same period (the Reviews "to" date is inclusive).
function reviewsLink(d: Impact, filters: Record<string, string>): string {
  const q = new URLSearchParams(filters);
  if (d.range !== "all") {
    q.set("from", d.from.slice(0, 10));
    q.set("to", new Date(new Date(d.to).getTime() - 864e5).toISOString().slice(0, 10));
  }
  return "/reviews?" + q.toString();
}

function Tile({ value, label, sub, to }: { value: string; label: string; sub?: string; to?: string }) {
  const body = (
    <CardContent className="px-4">
      <div className="text-xl font-semibold tabular-nums">{value}</div>
      <div className="text-xs text-muted-foreground">{label}</div>
      {sub && <div className="mt-1 text-xs text-muted-foreground">{sub}</div>}
    </CardContent>
  );
  return (
    <Card className={"tile gap-1 py-4" + (to ? " transition-colors hover:border-primary/50 hover:bg-accent/40" : "")}>
      {to ? (
        <Link to={to} className="rounded-xl focus-visible:outline-2 focus-visible:outline-ring" aria-label={`${label}: ${value} (open in Reviews)`}>
          {body}
        </Link>
      ) : (
        body
      )}
    </Card>
  );
}

// LabelSection counts merge requests or issues by the labels picked, for one
// scope at a time ("type" for type::bug, type::feature …), as "MRs by type"
// or "database changes" (a component:: scope).
function LabelSection({ d, title, description, rows, kind }: { d: Impact; title: string; description: string; rows: { label: string; n: number }[]; kind: string }) {
  const scopes = Array.from(new Set(rows.map((r) => (r.label.lastIndexOf("::") > 0 ? r.label.slice(0, r.label.lastIndexOf("::")) : ""))))
    .sort((a, b) => (a === "" ? 1 : b === "" ? -1 : a.localeCompare(b)));
  const [scope, setScope] = useState<string | null>(null);
  const cur = scope !== null && scopes.includes(scope) ? scope : (scopes.includes("type") ? "type" : scopes[0] ?? "");
  if (!rows.length) return null;
  const shown = rows.filter((r) => (cur === "" ? r.label.lastIndexOf("::") <= 0 : r.label.startsWith(cur + "::")));
  return (
    <Section title={title} description={description}>
      {scopes.length > 1 && (
        <NativeSelect className="w-auto" aria-label="Label scope" value={cur} onChange={(e) => setScope(e.target.value)}>
          {scopes.map((sc) => (
            <option key={sc || "-"} value={sc}>
              {sc ? sc + "::" : "Unscoped labels"}
            </option>
          ))}
        </NativeSelect>
      )}
      <Bars rows={shown.map((r) => [cur ? r.label.slice(cur.length + 2) : r.label, r.n, undefined, reviewsLink(d, { label: r.label, kind })] as [string, number, string?, string?])} />
    </Section>
  );
}

// LateMergeSection: merge requests merged while their review ran, so
// nobody saw the findings before the merge (issue #218).
function LateMergeSection({ d, m }: { d: Impact; m: LateMerges }) {
  return (
    <Section title="Merged before the review finished"
      description="Merge requests merged while the bot was still reviewing them: the findings were posted after the merge, and the bot didn't approve. Requiring the bot's commit status before merging prevents it.">
      {!m.prs ? (
        <Sub>Nothing in this period.</Sub>
      ) : (
        <>
          <p className="text-sm">
            <Link to={reviewsLink(d, { ended: "merged" })} className="font-medium underline-offset-2 hover:underline">
              {fmtNum(m.prs)} merge request{m.prs === 1 ? "" : "s"}
            </Link>
            {m.serious > 0 && " · " + fmtNum(m.serious) + " with a major or critical finding nobody saw before the merge"}
          </p>
          <Panel>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="pl-4">Repository</TableHead>
                  <TableHead className="text-right">Merged early</TableHead>
                  <TableHead className="pr-4 text-right">Major or critical</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {m.repos.map((r) => (
                  <TableRow key={`${r.platform}|${r.host}|${r.repo}`}>
                    <TableCell className="pl-4">
                      <Link to={reviewsLink(d, { host: r.host, repo: r.repo, ended: "merged" })} className="font-medium underline-offset-2 hover:underline">
                        {r.repo}
                      </Link>
                      <Sub>{r.host}</Sub>
                    </TableCell>
                    <TableCell className="text-right tabular-nums">{fmtNum(r.prs)}</TableCell>
                    <TableCell className="pr-4 text-right tabular-nums">{fmtNum(r.serious)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </Panel>
        </>
      )}
    </Section>
  );
}

function Section({ title, description, children }: { title: string; description?: string; children: React.ReactNode }) {
  return (
    <Card className="py-4">
      <CardHeader className="px-4">
        <CardTitle className="h2">{title}</CardTitle>
        {description && <CardDescription>{description}</CardDescription>}
      </CardHeader>
      <CardContent className="grid gap-3 px-4">{children}</CardContent>
    </Card>
  );
}

function Legend({ items }: { items: [string, string, string][] }) {
  return (
    <div className="flex flex-wrap gap-4 text-xs text-muted-foreground">
      {items.map(([k, label, c]) => (
        <span key={k} className="flex items-center gap-1.5">
          <span className="size-2.5 rounded-sm" ref={(el) => el?.style.setProperty("background", `var(${c})`)} />
          {label}
        </span>
      ))}
    </div>
  );
}

function RepoTable({ rows, unit, link }: { rows: Count[]; unit: string; link: (r: Count) => string }) {
  if (!rows.length) return <Sub>Nothing in this period.</Sub>;
  return (
    <Panel>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className="pl-4">Repository</TableHead>
            <TableHead className="pr-4 text-right">{unit}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((r) => (
            <TableRow key={`${r.platform}|${r.host}|${r.repo}`}>
              <TableCell className="pl-4">
                <Link to={link(r)} className="font-medium underline-offset-2 hover:underline">
                  {r.repo}
                </Link>
                <Sub>
                  {r.platform} · {r.host}
                </Sub>
              </TableCell>
              <TableCell className="pr-4 text-right tabular-nums">{fmtNum(r.count)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </Panel>
  );
}

// Bars shows counts as horizontal bars, largest first; a row with a link
// opens the reviews behind it.
function Bars({ rows }: { rows: [string, number, string?, string?][] }) {
  const max = Math.max(1, ...rows.map(([, n]) => n));
  if (!rows.some(([, n]) => n > 0)) return <Sub>No findings in this period.</Sub>;
  return (
    <div className="grid gap-1.5">
      {rows.map(([label, v, c, to]) => (
        <div key={label} className="grid grid-cols-[8rem_1fr_3.5rem] items-center gap-2 text-sm">
          {to && v > 0 ? (
            <Link to={to} className="truncate capitalize underline-offset-2 hover:underline">
              {label}
            </Link>
          ) : (
            <span className="truncate capitalize">{label}</span>
          )}
          <span className="h-2 rounded-sm bg-muted">
            <span className="block h-2 rounded-sm" ref={(el) => el && (el.style.width = (100 * v) / max + "%", el.style.background = `var(${c || "--primary"})`)} />
          </span>
          <span className="text-right text-muted-foreground tabular-nums">{fmtNum(v)}</span>
        </div>
      ))}
    </div>
  );
}

export default function ImpactPage() {
  const toast = useToast();
  const licensed = useFeature("metrics");
  const [range, setRange] = useState("30d");
  const [d, setD] = useState<Impact | null>(null);
  useEffect(() => {
    setD(null);
    get<Impact>("/admin/api/impact?range=" + range).then(setD).catch((e) => toast(errMsg(e), true));
  }, [range]);

  const pts: (Point & ScoreSums & Record<string, unknown>)[] = d
    ? (fillBuckets({ granularity: d.granularity, from: d.from, to: d.to, today_tokens: 0, daily_token_budget: 0,
        points: d.trend.map((p) => ({ bucket: p.bucket, reviews: p.reviews, ...p.findings, scored: p.scored, quality_sum: p.quality_sum, security_sum: p.security_sum, maintainability_sum: p.maintainability_sum } as Point)) }) as any[])
    : [];
  const shown = d?.range === "all" ? pts.slice(Math.max(0, pts.findIndex((p) => (p as any).reviews))) : pts;
  const scoreAvg = d ? Object.fromEntries(scoreKinds.map(([k]) => [k, avg({ bucket: "", ...d }, k)])) : {};
  // The export link uses the range from the fixed list above, never text
  // read back from the page.
  const knownRange = ranges.find(([v]) => v === range)?.[0] ?? "30d";
  const exportURL = (format: "csv" | "json") => "/admin/api/impact/export?" + new URLSearchParams({ range: knownRange, format }).toString();
  const sevSplit = d ? severities.filter(([k]) => d.by_severity[k]).map(([k, label]) => `${fmtNum(d.by_severity[k])} ${label.toLowerCase()}`).join(" · ") : "";

  return (
    <section className="grid gap-4">
      <Toolbar>
        <NativeSelect className="w-auto" aria-label="Period" value={range} onChange={(e) => setRange(e.target.value)}>
          {ranges.map(([v, label]) => (
            <option key={v} value={v} disabled={!licensed && v !== "30d"}>
              {label}
              {!licensed && v !== "30d" ? " (licensed)" : ""}
            </option>
          ))}
        </NativeSelect>
        {d && (
          <span className="text-sm text-muted-foreground">
            {periodLabel(d)}
          </span>
        )}
        <span className="flex-1" />
        {licensed && (
          <>
            <Button asChild variant="outline" size="sm">
              <a href={exportURL("csv")}>Export CSV</a>
            </Button>
            <Button asChild variant="outline" size="sm">
              <a href={exportURL("json")}>Export JSON</a>
            </Button>
          </>
        )}
      </Toolbar>

      {!d ? (
        <Empty>Loading…</Empty>
      ) : (
        <>
          <div className="tiles grid grid-cols-2 gap-3 md:grid-cols-4">
            <Tile value={fmtNum(d.prs_reviewed)} label="Merge requests reviewed" sub={fmtNum(d.review_runs) + " review runs" + (d.prs_with_diagram ? " · " + fmtNum(d.prs_with_diagram) + " with a flow diagram" : "")} to={reviewsLink(d, { state: "done" })} />
            <Tile value={fmtNum(d.findings)} label="Findings raised" sub={sevSplit || "once per merge request"} to={d.findings ? reviewsLink(d, { severity: "any" }) : undefined} />
            <Tile value={fmtNum(d.security_findings)} label="Security findings raised" sub="in review, once per merge request" to={d.security_findings ? reviewsLink(d, { category: "security" }) : undefined} />
            <Tile value={d.first_reviews ? fmtDur(d.median_first_review_ms) : "–"} label="Median time to first review" sub={d.first_reviews ? "from the webhook, " + fmtNum(d.first_reviews) + " merge requests" : undefined} />
            <Tile value={fmtNum(d.active_repos)} label="Active repositories" sub={fmtNum(d.comments) + " comments posted"} />
            <Tile value={d.outcomes && rated(d.outcomes) ? pct(d.outcomes.fixed, rated(d.outcomes)) : "–"} label="Acceptance rate"
              sub={d.outcomes && rated(d.outcomes) ? `${fmtNum(d.outcomes.fixed)} of ${fmtNum(rated(d.outcomes))} findings fixed · ${pct(d.outcomes.resolved + d.outcomes.disputed, rated(d.outcomes))} dismissed` : "of findings on merge requests closed in this period"} />
            <Tile value={d.scored ? scoreKinds.map(([k]) => Math.round((scoreAvg as any)[k] || 0)).join(" / ") : "–"} label="Avg scores (Q / S / M)" sub={d.scored ? fmtNum(d.scored) + " scored reviews" : undefined} />
            {!!d.issues_labelled && <Tile value={fmtNum(d.issues_labelled)} label="Issues labelled" sub="labels suggested or set" to={reviewsLink(d, { kind: "labels", state: "done" })} />}
            <Tile value={fmtNum(d.approvals || 0)} label="Approvals by the bot" sub="merge requests approved on the code host" to={d.approvals ? reviewsLink(d, { approval: "approved" }) : undefined} />
          </div>

          {!licensed ? (
            <Locked feature="metrics">Longer periods, trends, breakdowns by repository and category, acceptance by model and profile, and the CSV/JSON export are part of the licensed console. The numbers above cover the last 30 days.</Locked>
          ) : (
            <>
              <Section title="Reviews and findings" description={`Review runs, and findings per ${d.granularity} when first raised on their merge request.`}>
                <Legend items={[["reviews", "Review runs", "--st-done"]]} />
                <JobsChart points={shown} granularity={d.granularity} series={[["reviews", "Review runs", "--st-done"]]} label={`Review runs per ${d.granularity}`} />
                <Legend items={severities} />
                <JobsChart points={shown} granularity={d.granularity} series={severities as Series} label={`Findings per ${d.granularity}, by severity`} />
              </Section>
              {d.scored > 0 && (
                <Section title="Average scores" description="Dashed lines at 80 and 50 are the bands of the score labels.">
                  <ScoreLegend values={scoreAvg} />
                  <ScoreChart points={shown} granularity={d.granularity} />
                </Section>
              )}
              <div className="grid gap-4 lg:grid-cols-2">
                <Section title="Findings by severity">
                  <Bars rows={severities.map(([k, label, c]) => [label, d.by_severity[k] || 0, c, k === "other" ? undefined : reviewsLink(d, { severity: k })] as [string, number, string, string?])} />
                </Section>
                <Section title="Findings by category">
                  <Bars rows={d.by_category.map((c) => [c.category || "other", c.count, undefined, c.category && c.category !== "other" ? reviewsLink(d, { category: c.category }) : undefined] as [string, number, string?, string?])} />
                </Section>
                <LabelSection d={d} title="Merge requests by label" description="The project labels reviews picked (suggested or set), one scope at a time." rows={(d.by_label ?? []).map((r) => ({ label: r.label, n: r.prs }))} kind="mr" />
                <LabelSection d={d} title="Issues by label" description="The project labels picked for issues (suggested or set), one scope at a time." rows={(d.issues_by_label ?? []).map((r) => ({ label: r.label, n: r.issues }))} kind="labels" />
                <Section title="Top repositories by reviews">
                  <RepoTable rows={d.top_by_reviews} unit="Review runs" link={(r) => reviewsLink(d, { host: r.host || "", repo: r.repo || "", state: "done" })} />
                </Section>
                <Section title="Top repositories by findings">
                  <RepoTable rows={d.top_by_findings} unit="Findings" link={(r) => reviewsLink(d, { host: r.host || "", repo: r.repo || "", severity: "any" })} />
                </Section>
                {d.late_merges && <LateMergeSection d={d} m={d.late_merges} />}
              </div>
              {d.outcomes && <OutcomeSection d={d} o={d.outcomes} />}
            </>
          )}
        </>
      )}
      <Note>
        Read from this console's own database; nothing leaves the installation. Findings are what reviews reported (questions aren't counted), each counted once per merge request: a review run after a push that reports a finding again doesn't count it again. Time to first review runs from the webhook to the first review's comments, including the wait after a push.
        Acceptance is the share of rated findings that were fixed; dismissed ones were resolved without a change or got more 👎 than 👍. They are read from the code host when a merge request closes (Bitbucket has no reactions), and findings on merge requests closed unmerged aren't rated. Periods are whole UTC days or months; reviews stored before this version are counted from their saved results.
      </Note>
    </section>
  );
}

// periodLabel names the days (or months) included, in UTC: "to" is the
// exclusive end, so the label ends on "through", the last day included.
function periodLabel(d: Impact): string {
  if (d.range === "all") return "Everything recorded (UTC)";
  const f = d.granularity === "month" ? fmtMonthUTC : fmtDayUTC;
  return f(d.from) + " – " + f(d.through) + " (UTC)";
}
