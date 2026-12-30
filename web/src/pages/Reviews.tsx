import { useEffect, useMemo, useState } from "react";
import { ChevronRight, ExternalLink, Play, Search } from "lucide-react";
import { get, post, qs } from "../api";
import JobsChart, { fillBuckets, Metrics, series } from "../Chart";
import { avg, ScoreChart, ScoreChips, ScoreKind, ScoreLegend, Scores, ScoreSums, scoreKinds } from "../scores";
import { useQueryState } from "../urlstate";
import { ExplainedError, type Explanation } from "../hosterr";
import { ago, fmtDur, fmtNum, fmtDateTime, utcTitle } from "../format";
import { Empty, errMsg, Locked, NativeSelect, Note, Panel, SidePanel, StateBadge, Sub, Toolbar, useFeature, useMe, useToast } from "../ui";
import { LabelReasons, LabelsLeftOut, PartlyReviewed, RunInfo, ScoreBases, TitleChanged } from "../reviewinfo";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Separator } from "@/components/ui/separator";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";

type Job = {
  id: number; kind: string; platform: string; host: string; repo: string; number: number; url: string; trigger: string;
  state: string; started: string; finished: string; error: string; note: string; comments: number; files: number;
  tokens_in: number; tokens_out: number; model: string; requested_by: string; result?: any; scores?: Scores | null; approval?: string;
  // A flow diagram drawn or kept by this job, and what drawing it cost.
  diagram?: boolean; diagram_tokens?: number;
  // The project labels the review picked (absent: labels off), those it
  // set on the PR, and what picking them cost.
  labels?: string[]; labels_applied?: string[]; labels_tokens?: number;
  // "merged" or "closed": the merge request was merged or closed while
  // the review ran (issue #218).
  ended?: string;
  // A code host error in error or note, explained (absent: none or not
  // recognised).
  explanation?: Explanation;
};

// LabelBadges are a review's labels; set ones are filled. onPick filters
// the list by a label.
function LabelBadges({ labels, applied, on = "merge request", onPick }: { labels?: string[]; applied?: string[]; on?: string; onPick?: (l: string) => void }) {
  if (!labels?.length) return null;
  const set = new Set((applied ?? []).map((l) => l.toLowerCase()));
  return (
    <span className="inline-flex flex-wrap gap-1">
      {labels.map((l) => (
        <button type="button" key={l} title={(set.has(l.toLowerCase()) ? "Set on the " + on : "Suggested") + (onPick ? " · show reviews with this label" : "")}
          onClick={(e) => { e.stopPropagation(); onPick?.(l); }} disabled={!onPick}>
          <Badge variant={set.has(l.toLowerCase()) ? "default" : "outline"} className="px-1.5 py-0 text-[11px] font-normal">{l}</Badge>
        </button>
      ))}
    </span>
  );
}

// superseded tells a run stopped or not posted because a newer commit was
// pushed (issue #188, code-review-bot 0.13.0) from other skipped runs.
function superseded(j: Job) {
  return j.state === "skipped" && (j.note || "").startsWith("superseded by a newer push");
}

// ApprovalMark shows what a review did with the bot's approval of the
// merge request on the code host (not operator change requests).
function ApprovalMark({ a }: { a?: string }) {
  if (a === "approved" || a === "already_approved")
    return (
      <StateBadge kind="on" className="ml-1" title={a === "approved" ? "The bot approved the merge request" : "The bot had already approved this head"}>
        ✓ approved
      </StateBadge>
    );
  if (a === "withdrawn")
    return (
      <StateBadge kind="warn" className="ml-1" title="The bot withdrew its approval">
        approval withdrawn
      </StateBadge>
    );
  if (a === "superseded")
    return (
      <StateBadge kind="idle" className="ml-1" title="A newer commit was pushed before the bot could approve; the review of that commit takes over">
        approval superseded
      </StateBadge>
    );
  if (a === "not_needed")
    return (
      <StateBadge kind="idle" className="ml-1" title="The merge request was merged or closed, so there was nothing to approve">
        no approval needed
      </StateBadge>
    );
  if (a === "failed")
    return (
      <StateBadge kind="off" className="ml-1" title="The code host refused the approval">
        approval failed
      </StateBadge>
    );
  return null;
}

const severityKind: Record<string, "off" | "warn" | "idle"> = { critical: "off", major: "warn", minor: "idle", nitpick: "idle" };

// Finding is one inline finding from the CLI's result. verdict,
// verdict_reason and url come from code-review-bot 0.11+; older results
// lack them. preexisting comes from 0.20+.
type Finding = {
  path: string; start_line: number; end_line: number; severity: string; category: string; title: string;
  body?: string; suggestion?: string; confidence?: number; source?: string; kind?: string;
  verdict?: string; verdict_reason?: string; url?: string; preexisting?: boolean;
};

// FixCheck is what checking the code changed near an earlier finding, whose
// own lines are as they were, gave (code-review-bot 0.28.1+).
type FixCheck = { title: string; path?: string; line?: number; fixed: boolean; verdict?: string; reason?: string };

// fixOutcome says it in the words of the bot's own summary comment.
function fixOutcome(c: FixCheck): string {
  if (c.fixed) return "fixed by a change near it";
  switch (c.verdict) {
    case "still_there": return "still there after a change near it";
    case "":
    case undefined: return "a change near it wasn't checked, the next review tries again";
  }
  return "kept, a change near it couldn't be confirmed as the fix";
}

// ReplyCheck is what checking people's replies to an earlier finding gave
// (code-review-bot 0.21+).
type ReplyCheck = { title: string; accepted: boolean; verdict?: string; reason?: string };

// replyOutcome says it in the words of the bot's own summary comment.
function replyOutcome(c: ReplyCheck): string {
  if (c.accepted) return "dropped, the reply is right";
  switch (c.verdict) {
    case "right": return "kept, though the reply may be right: a person has to decide";
    case "wrong": return "kept, the code doesn't bear the reply out";
    case "no_reason": return "kept, the reply gives no reason to check";
    case "unclear": return "kept, the reply couldn't be confirmed";
  }
  return "kept, the reply wasn't checked";
}

const verdicts: Record<string, { label: string; kind: "on" | "warn" | "idle"; title: string }> = {
  confirmed: { label: "confirmed", kind: "on", title: "The verifier agreed with this finding" },
  question: { label: "asked as a question", kind: "idle", title: "The verifier said it depends on something the code doesn't show" },
  false_positive: { label: "disputed", kind: "warn", title: "The verifier called it a false positive; it was kept and posted as a question" },
  speculative: { label: "disputed (speculative)", kind: "warn", title: "The verifier called it speculative; it was kept and posted as a question" },
};

function lines(f: Finding) {
  return f.start_line && f.start_line !== f.end_line ? `${f.start_line}–${f.end_line}` : String(f.end_line);
}

// FindingItem is a finding that expands to its body, suggestion, the
// verifier's verdict and a link to its discussion (issue #186).
function FindingItem({ f, verified, prURL }: { f: Finding; verified: boolean; prURL?: string }) {
  const [open, setOpen] = useState(false);
  const vd = f.verdict ? verdicts[f.verdict] ?? { label: f.verdict, kind: "idle" as const, title: "" } : null;
  return (
    <div className="finding rounded-md border">
      <button type="button" className="flex w-full items-start gap-2 p-3 text-left hover:bg-muted/50" aria-expanded={open} onClick={() => setOpen(!open)}>
        <ChevronRight className={"mt-0.5 size-4 shrink-0 text-muted-foreground transition-transform" + (open ? " rotate-90" : "")} />
        <span className="min-w-0 flex-1">
          <span className="block font-medium">{(f.kind === "question" ? "❓ " : "") + f.title}</span>
          <span className="mt-1.5 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
            <StateBadge kind={severityKind[f.severity] ?? "idle"}>{f.severity}</StateBadge>
            <Badge variant="outline" className="font-normal">
              {f.category}
            </Badge>
            {vd && (
              <StateBadge kind={vd.kind} title={vd.title}>
                {vd.label}
              </StateBadge>
            )}
            {f.preexisting && (
              <StateBadge kind="idle" title="This was there before the change, so it doesn't lower the scores">
                old problem
              </StateBadge>
            )}
            <span className="font-mono">
              {f.path}:{f.end_line}
            </span>
          </span>
        </span>
      </button>
      {open && (
        <div className="grid gap-3 border-t p-3">
          {f.body ? <p className="leading-relaxed whitespace-pre-wrap">{f.body}</p> : <p className="text-muted-foreground">No description.</p>}
          {f.suggestion && (
            <div>
              <div className="mb-1 text-xs text-muted-foreground">
                Suggested change · <span className="font-mono">{f.path}:{lines(f)}</span>
              </div>
              <pre className="overflow-x-auto rounded-md border bg-muted/40 p-2 font-mono text-xs" aria-label="Suggested change">
                {f.suggestion.replace(/\n$/, "").split("\n").map((l, i) => (
                  <div key={i} className="text-success">
                    {"+ " + l}
                  </div>
                ))}
              </pre>
            </div>
          )}
          {f.source === "verifier" ? (
            <p className="text-xs text-muted-foreground">Added by the verifier: the first review missed it.</p>
          ) : vd ? (
            <p className="text-xs text-muted-foreground">
              Verifier: <span className="text-foreground">{vd.label}</span>
              {f.verdict_reason ? " — " + f.verdict_reason : ""}
            </p>
          ) : verified ? (
            <p className="text-xs text-muted-foreground">No verdict recorded for this finding: the verifier gave no answer, or the review is by code-review-bot before 0.11.</p>
          ) : null}
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
            {f.url ? (
              <a href={f.url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-primary hover:underline">
                Open discussion <ExternalLink className="size-3" />
              </a>
            ) : prURL ? (
              <a href={prURL} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-primary hover:underline" title="This review didn't record where the comment was posted">
                Open merge request <ExternalLink className="size-3" />
              </a>
            ) : null}
            {typeof f.confidence === "number" && f.confidence > 0 && <span>confidence {Math.round(f.confidence * 100)}%</span>}
            {f.source === "secret-scan" && <span>found by the secret scanner</span>}
          </div>
        </div>
      )}
    </div>
  );
}

function Detail({ job, onRerun }: { job: Job; onRerun: (full: boolean) => void }) {
  const toast = useToast();
  const [d, setD] = useState<Job | null>(null);
  useEffect(() => {
    get<Job>("/admin/api/reviews/" + job.id).then(setD).catch((e) => toast(errMsg(e), true));
  }, [job.id]);
  if (!d) return <p className="text-sm text-muted-foreground">Loading…</p>;
  let r: any = null;
  try {
    r = d.result ? (typeof d.result === "string" ? JSON.parse(d.result) : d.result) : null;
  } catch {
    r = null;
  }
  const v = r?.verification;
  const ex = d.explanation;
  const issue = d.kind === "labels"; // a job about an issue: no findings or files
  const labelTest = d.kind === "label test"; // settings tried out: nothing was posted
  const labelsOnly = issue || labelTest;
  const thing = issue ? "issue" : "merge request";
  return (
    <div className="grid gap-5 text-sm">
      {ex && <ExplainedError e={ex} raw={d.error || d.note} />}
      {d.error && !ex && (
        <div className="rounded-md border border-destructive/40 bg-danger-soft p-3">
          <div className="mb-1 font-medium text-destructive">Error</div>
          <pre className="font-mono text-xs whitespace-pre-wrap text-destructive">{d.error}</pre>
        </div>
      )}
      {labelTest && <p className="text-muted-foreground">Label settings tried out from the admin panel. Nothing was posted or set.</p>}
      {labelsOnly ? (
        d.note && !ex && <p className="text-muted-foreground">{d.note}</p>
      ) : r ? (
        <>
          {r.stale && (
            <div className="rounded-md border p-3 text-muted-foreground">
              <div className="mb-1 font-medium text-foreground">Superseded by a newer push</div>
              {d.state === "skipped"
                ? <>A newer commit{r.current_head_sha ? " (" + String(r.current_head_sha).slice(0, 7) + ")" : ""} was pushed while this review ran, so nothing was posted: the review of that commit takes over. The findings below were never posted, and Impact doesn't count them.</>
                : <>A newer commit{r.current_head_sha ? " (" + String(r.current_head_sha).slice(0, 7) + ")" : ""} was pushed after these comments were posted, so the bot left its approval for the review of that commit.</>}
            </div>
          )}
          {d.ended && (
            <div className="rounded-md border p-3 text-muted-foreground">
              <div className="mb-1 font-medium text-foreground">{d.ended === "merged" ? "Merged" : "Closed"} before the review finished</div>
              The merge request was {d.ended} while this review ran. The findings were still posted
              {d.ended === "merged" ? ", but nobody saw them before the merge" : ""}, and the bot didn't approve: nothing to fix on the bot's side.
              {d.ended === "merged" && " To make merges wait for the review, require the bot's commit status before merging (see the documentation)."}
            </div>
          )}
          <PartlyReviewed r={r} />
          <TitleChanged r={r} />
          {r.summary && (
            <div>
              <h3 className="mb-1 font-semibold">Summary</h3>
              <p className="leading-relaxed text-muted-foreground">{r.summary}</p>
            </div>
          )}
          {r.scores && (
            <div className="grid grid-cols-3 gap-2">
              {(["quality", "security", "maintainability"] as const).map((k) => (
                <div key={k} className="rounded-md border p-2.5">
                  <div className="text-lg font-semibold">{r.scores[k]}</div>
                  <div className="text-xs text-muted-foreground capitalize">{k}</div>
                </div>
              ))}
            </div>
          )}
          <div>
            <h3 className="mb-2 font-semibold">{(r.findings || []).length ? `Findings (${r.findings.length})` : "No findings"}</h3>
            <div className="grid gap-2">
              {(r.findings || []).map((f: Finding, i: number) => (
                <FindingItem key={i} f={f} verified={!!v?.ran} prURL={d.url} />
              ))}
            </div>
          </div>
          {(d.approval || r.approval) && (
            <p className="text-muted-foreground">
              Approval: <span className="text-foreground">{({ approved: "approved", already_approved: "already approved", withdrawn: "withdrawn", not_approved: "not approved", unchanged: "left as it was", failed: "failed", not_needed: "not needed (nothing to fix)", superseded: "superseded by a newer push (nothing to fix)", stale: "superseded by a newer push (nothing to fix)" } as Record<string, string>)[d.approval || r.approval] || d.approval || r.approval}</span>
              {r.approval_reason && !(ex && r.approval === "failed") ? " — " + r.approval_reason : ""}
            </p>
          )}
          {v?.ran && (
            <p className="text-muted-foreground">
              Verification ({v.model}): {v.confirmed || 0} confirmed · {v.false_positives || 0} removed · {v.questions || 0} questions
              {v.unanswered ? ` · ${v.unanswered} not checked (no answer)` : ""}
            </p>
          )}
          {(v?.removed || []).length > 0 && (
            <div className="grid gap-1.5">
              {(v.removed as any[]).map((x: any, i: number) => (
                <p key={"r" + i} className="text-xs text-muted-foreground">
                  Removed: <span className="text-foreground">{x.title}</span> — {x.reason}
                </p>
              ))}
            </div>
          )}
          {(r.fix_checks || []).length > 0 && (
            <div className="grid gap-1.5">
              {(r.fix_checks as FixCheck[]).map((x, i) => (
                <p key={"f" + i} className="text-xs break-words text-muted-foreground">
                  Earlier finding <span className="text-foreground">{x.title}</span>
                  {x.path ? ` (${x.path}${x.line ? ":" + x.line : ""})` : ""}: {fixOutcome(x)}
                  {x.reason ? " — " + x.reason : ""}
                </p>
              ))}
            </div>
          )}
          {(r.reply_checks || []).length > 0 && (
            <div className="grid gap-1.5">
              {(r.reply_checks as ReplyCheck[]).map((x, i) => (
                <p key={"a" + i} className="text-xs text-muted-foreground">
                  Reply to <span className="text-foreground">{x.title}</span>: {replyOutcome(x)}
                  {x.reason ? " — " + x.reason : ""}
                </p>
              ))}
            </div>
          )}
          <ScoreBases r={r} />
          <RunInfo r={r} />
        </>
      ) : (
        !d.error && !ex && <p className="text-muted-foreground">{d.note || "No review result stored for this job."}</p>
      )}
      <Separator />
      <p className="text-xs text-muted-foreground">
        Model {d.model || "—"}
        {!labelsOnly && <> · {d.comments} comments · {d.files} files</>}
        {d.diagram && <> · flow diagram{d.diagram_tokens ? " (" + fmtNum(d.diagram_tokens) + " tokens)" : " (kept from the last review)"}</>}
        {d.labels && <> · labels{d.labels_tokens ? " (" + fmtNum(d.labels_tokens) + " tokens)" : d.labels.length ? (issue ? " (kept from last time)" : " (kept from the last review)") : ""}</>}
      </p>
      {d.labels && (
        <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
          {d.labels.length ? <>Labels: <LabelBadges labels={d.labels} applied={d.labels_applied} on={thing} /> {d.labels_applied?.length ? <span>filled: set on the {thing}</span> : null}</> : "No label picked."}
        </div>
      )}
      <LabelsLeftOut r={r} />
      {labelsOnly && <LabelReasons r={r} />}
      {issue && (
        <div>
          <Button variant="outline" onClick={() => onRerun(false)}>
            Pick labels again
          </Button>
        </div>
      )}
      {job.kind.includes("review") && (
        <div className="flex flex-wrap gap-2">
          <Button variant="outline" onClick={() => onRerun(false)}>
            Re-run (new changes)
          </Button>
          <Button variant="outline" onClick={() => onRerun(true)}>
            Re-run full review
          </Button>
        </div>
      )}
    </div>
  );
}

// Finding categories the CLI uses, for the category filter (a link from
// Impact may add another).
const findingCategories = ["bug", "security", "performance", "reliability", "maintainability", "style", "docs", "tests"];

// The query-string names match /admin/api/reviews.
const filterKeys = ["host", "repo", "state", "kind", "trigger", "from", "to", "score_kind", "score_below", "severity", "category", "approval", "label", "ended"] as const;
const reviewView = {
  host: "", repo: "", state: "", kind: "", trigger: "", from: "", to: "", score_kind: "", score_below: "", severity: "", category: "", approval: "", label: "", ended: "",
  sort: "", granularity: "day", review: "",
};

export default function Reviews() {
  const toast = useToast();
  // Filters, sort, chart period and the open review live in the URL
  // (/admin/reviews?score_kind=security&score_below=60&sort=security).
  const [q, setQ] = useQueryState(reviewView);
  const gran = q.granularity;
  const setGran = (v: string) => setQ({ granularity: v });
  const f = useMemo(() => Object.fromEntries(filterKeys.map((k) => [k, q[k]])) as Record<(typeof filterKeys)[number], string>,
    filterKeys.map((k) => q[k]));
  const setF = (next: Partial<typeof f>) => setQ(next);
  const sort = q.sort as "" | ScoreKind | "lowest";
  const setSort = (v: typeof sort) => setQ({ sort: v });
  const open = q.review ? Number(q.review) : null;
  const setOpen = (id: number | null) => setQ({ review: id ? String(id) : "" });
  const [metrics, setMetrics] = useState<Metrics | null>(null);
  const [hosts, setHosts] = useState<{ host: string; name: string }[]>([]);
  const [repoQ, setRepoQ] = useState(q.repo);
  const [labelQ, setLabelQ] = useState(q.label);
  useEffect(() => setLabelQ(q.label), [q.label]);
  const [jobs, setJobs] = useState<Job[] | null>(null);
  const [more, setMore] = useState(false);
  // A review opened from a link may not be on the first page of the list.
  const [linked, setLinked] = useState<Job | null>(null);
  const [url, setURL] = useState("");
  const [full, setFull] = useState(false);

  useEffect(() => {
    get<{ hosts: { host: string; name: string }[] }>("/admin/api/hosts").then((d) => setHosts(d.hosts || [])).catch(() => {});
  }, []);
  const hasMetrics = useFeature("metrics");
  const me = useMe();
  useEffect(() => {
    if (hasMetrics) get<Metrics>("/admin/api/metrics" + qs({ granularity: gran, host: f.host })).then(setMetrics).catch((e) => toast(errMsg(e), true));
  }, [gran, f.host, hasMetrics]);
  useEffect(() => {
    const t = window.setTimeout(() => setF({ repo: repoQ.trim() }), 300);
    return () => window.clearTimeout(t);
  }, [repoQ]);
  useEffect(() => {
    const t = window.setTimeout(() => labelQ.trim() !== q.label && setF({ label: labelQ.trim() }), 300);
    return () => window.clearTimeout(t);
  }, [labelQ]);
  useEffect(() => {
    if (q.repo !== repoQ.trim()) setRepoQ(q.repo); // the URL changed (a link, Back)
  }, [q.repo]);
  useEffect(() => {
    if (!open || !jobs || jobs.some((j) => j.id === open) || linked?.id === open) return;
    get<Job>("/admin/api/reviews/" + open).then(setLinked).catch((e) => toast(errMsg(e), true));
  }, [open, jobs]);
  const loadJobs = (before?: number) =>
    get<{ reviews: Job[] }>("/admin/api/reviews" + qs({ limit: 100, ...f, before }))
      .then((d) => {
        setJobs((js) => (before ? (js || []).concat(d.reviews) : d.reviews));
        setMore(d.reviews.length >= 100);
      })
      .catch((e) => toast(errMsg(e), true));
  useEffect(() => {
    loadJobs();
  }, [f]);

  const reviewNow = () => {
    if (!url.trim()) return toast("Paste a pull request or merge request URL", true);
    post<{ pr: string }>("/admin/api/reviews", { url: url.trim(), full })
      .then((r) => {
        setURL("");
        toast("Queued " + r.pr + " — it appears here when it finishes");
      })
      .catch((e) => toast(errMsg(e), true));
  };
  const rerun = (j: Job, isFull: boolean) =>
    post<{ pr: string }>(`/admin/api/reviews/${j.id}/rerun`, { full: isFull })
      .then((r) => toast("Queued " + r.pr))
      .catch((e) => toast(errMsg(e), true));

  const pts = metrics ? fillBuckets(metrics) : [];
  const tot = { jobs: 0, done: 0, skipped: 0, failed: 0, comments: 0, tokens_in: 0, tokens_out: 0, duration_ms: 0,
    scored: 0, quality_sum: 0, security_sum: 0, maintainability_sum: 0 } as Record<string, number>;
  pts.forEach((p) => Object.keys(tot).forEach((k) => (tot[k] += ((p as any)[k] as number) || 0)));
  const ran = tot.done + tot.failed;
  const tiles: [string, string][] = [
    ["Jobs", fmtNum(tot.jobs)],
    ["Reviewed", fmtNum(tot.done)],
    ["Skipped", fmtNum(tot.skipped)],
    ["Failed", fmtNum(tot.failed) + (ran ? " · " + Math.round((100 * tot.failed) / ran) + "%" : "")],
    ["Comments posted", fmtNum(tot.comments)],
    ["Tokens in / out", fmtNum(tot.tokens_in) + " / " + fmtNum(tot.tokens_out)],
    ["Avg time", fmtDur(ran ? tot.duration_ms / Math.max(1, tot.jobs) : 0)],
    ["Tokens today (UTC)", fmtNum(metrics?.today_tokens || 0) + (metrics?.daily_token_budget ? " of " + fmtNum(metrics.daily_token_budget) : "")],
  ];
  const periodAvg = Object.fromEntries(scoreKinds.map(([k]) => [k, avg({ bucket: "", ...tot } as ScoreSums, k)])) as Record<ScoreKind, number | null>;
  if (tot.scored)
    tiles.push(["Avg scores (Q / S / M)", scoreKinds.map(([k]) => Math.round(periodAvg[k] || 0)).join(" / ")], ["Scored reviews", fmtNum(tot.scored)]);
  const lowest = (j: Job) => (j.scores ? Math.min(j.scores.quality, j.scores.security, j.scores.maintainability) : 101);
  const shown = !jobs || !sort ? jobs : [...jobs].sort((a, b) => (sort === "lowest" ? lowest(a) - lowest(b) : (a.scores?.[sort] ?? 101) - (b.scores?.[sort] ?? 101)));
  const set = (k: keyof typeof f) => (e: { target: { value: string } }) => setF({ [k]: e.target.value });
  const openJob = jobs?.find((j) => j.id === open) ?? (linked?.id === open ? linked : null);

  return (
    <section className="grid gap-4">
      <Toolbar>
        {hasMetrics && (
          <NativeSelect className="w-auto" aria-label="Period" value={gran} onChange={(e) => setGran(e.target.value)}>
            <option value="hour">Last 48 hours</option>
            <option value="day">Last 30 days</option>
            <option value="month">Last 12 months</option>
          </NativeSelect>
        )}
        <span className="flex-1" />
        <Input type="url" className="rn-url w-full sm:w-80" placeholder="Paste a PR/MR URL to review it now" aria-label="Pull request URL" value={url} onChange={(e) => setURL(e.target.value)} onKeyDown={(e) => e.key === "Enter" && reviewNow()} />
        <div className="flex items-center gap-2">
          <Checkbox id="rnFull" checked={full} onCheckedChange={(v) => setFull(v === true)} />
          <Label htmlFor="rnFull" className="text-sm font-normal text-muted-foreground">
            Full
          </Label>
        </div>
        <Button onClick={reviewNow}>
          <Play /> Review now
        </Button>
      </Toolbar>

      {!hasMetrics && (
        <Locked feature="metrics">
          Totals, charts and token use, and history kept longer than {me.free_retention_days} days, are part of the licensed console. Every review is listed below.
        </Locked>
      )}
      {hasMetrics && (
        <>
          <div className="tiles grid grid-cols-2 gap-3 md:grid-cols-4">
            {tiles.map(([l, v]) => (
              <Card key={l} className="tile gap-1 py-4">
                <CardContent className="px-4">
                  <div className="text-xl font-semibold tabular-nums">{v}</div>
                  <div className="text-xs text-muted-foreground">{l}</div>
                </CardContent>
              </Card>
            ))}
          </div>
          <Card className="py-4">
            <CardContent className="grid gap-3 px-4">
              <div className="flex flex-wrap gap-4 text-xs text-muted-foreground">
                {series.map(([k, label, c]) => (
                  <span key={k} className="flex items-center gap-1.5">
                    <span className="size-2.5 rounded-sm" ref={(el) => el?.style.setProperty("background", `var(${c})`)} />
                    {label} {fmtNum(tot[k as string] || 0)}
                  </span>
                ))}
              </div>
              {metrics && <JobsChart points={pts} granularity={metrics.granularity} />}
            </CardContent>
          </Card>
          {tot.scored > 0 && metrics && (
            <Card className="py-4">
              <CardContent className="grid gap-3 px-4">
                <ScoreLegend values={periodAvg} />
                <ScoreChart points={pts as ScoreSums[]} granularity={metrics.granularity} />
                <Sub>Average scores of the reviews in each {metrics.granularity}. Dashed lines at 80 and 50 are the bands of the score labels.</Sub>
              </CardContent>
            </Card>
          )}
        </>
      )}

      <Toolbar>
        <NativeSelect className="w-auto" aria-label="Host" value={f.host} onChange={set("host")}>
          <option value="">All hosts</option>
          {hosts.map((h) => (
            <option key={h.host} value={h.host}>
              {h.name}
            </option>
          ))}
        </NativeSelect>
        <div className="relative w-full sm:w-52">
          <Search className="pointer-events-none absolute top-2.5 left-2.5 size-4 text-muted-foreground" />
          <Input type="search" className="pl-8" placeholder="Repository" aria-label="Repository" value={repoQ} onChange={(e) => setRepoQ(e.target.value)} />
        </div>
        <NativeSelect className="w-auto" aria-label="State" value={f.state} onChange={set("state")}>
          <option value="">Any state</option>
          <option value="done">Done</option>
          <option value="skipped">Skipped</option>
          <option value="failed">Failed</option>
        </NativeSelect>
        <NativeSelect className="w-auto" aria-label="Kind" value={f.kind} onChange={set("kind")}>
          <option value="">Any kind</option>
          <option value="review">Review</option>
          <option value="full review">Full review</option>
          <option value="labels">Issue labels</option>
          <option value="label test">Label test</option>
          <option value="mr">All but issue labels</option>
          <option value="answer">Answer</option>
          <option value="help">Help</option>
          <option value="learn">Learn</option>
          <option value="remember">Remember</option>
        </NativeSelect>
        <NativeSelect className="w-auto" aria-label="Trigger" value={f.trigger} onChange={set("trigger")}>
          <option value="">Any trigger</option>
          <option value="push">Push</option>
          <option value="issue">Issue</option>
          <option value="command">Command</option>
          <option value="reply">Reply</option>
          <option value="ui">Admin panel</option>
        </NativeSelect>
        <Input type="date" className="w-auto" aria-label="From" value={f.from} onChange={set("from")} />
        <Input type="date" className="w-auto" aria-label="To" value={f.to} onChange={set("to")} />
        <NativeSelect className="w-auto" aria-label="Merge request approval" value={f.approval} onChange={set("approval")}>
          <option value="">Any approval</option>
          <option value="approved">Approved by the bot</option>
          <option value="already_approved">Already approved</option>
          <option value="withdrawn">Approval withdrawn</option>
          <option value="not_approved">Not approved</option>
          <option value="failed">Approval failed</option>
          <option value="superseded">Approval superseded</option>
          <option value="not_needed">No approval needed</option>
        </NativeSelect>
        <NativeSelect className="w-auto" aria-label="Merged during the review" value={f.ended} onChange={set("ended")}>
          <option value="">Any merge timing</option>
          <option value="merged">Merged before the review finished</option>
          <option value="closed">Closed before the review finished</option>
          <option value="any">Merged or closed during the review</option>
        </NativeSelect>
        <Input className="w-40" aria-label="Label" placeholder="Label, e.g. type::bug" value={labelQ} onChange={(e) => setLabelQ(e.target.value)} />
        <NativeSelect className="w-auto" aria-label="Finding severity" value={f.severity} onChange={set("severity")}>
          <option value="">Any findings</option>
          <option value="any">With findings</option>
          <option value="critical">Critical finding</option>
          <option value="major">Major finding</option>
          <option value="minor">Minor finding</option>
          <option value="nitpick">Nitpick</option>
        </NativeSelect>
        <NativeSelect className="w-auto" aria-label="Finding category" value={f.category} onChange={set("category")}>
          <option value="">Any category</option>
          {Array.from(new Set([...findingCategories, ...(f.category ? [f.category] : [])])).map((c) => (
            <option key={c} value={c} className="capitalize">
              {c[0].toUpperCase() + c.slice(1)}
            </option>
          ))}
        </NativeSelect>
        <NativeSelect className="w-auto" aria-label="Score" value={f.score_kind} onChange={set("score_kind")}>
          <option value="">Any score</option>
          <option value="any">Lowest score</option>
          {scoreKinds.map(([k, label]) => (
            <option key={k} value={k}>
              {label}
            </option>
          ))}
        </NativeSelect>
        {f.score_kind && (
          <NativeSelect className="w-auto" aria-label="Score below" value={f.score_below} onChange={set("score_below")}>
            <option value="">at any value</option>
            <option value="50">below 50</option>
            <option value="60">below 60</option>
            <option value="70">below 70</option>
            <option value="80">below 80</option>
            <option value="90">below 90</option>
          </NativeSelect>
        )}
        <NativeSelect className="w-auto" aria-label="Sort" value={sort} onChange={(e) => setSort(e.target.value as typeof sort)}>
          <option value="">Newest first</option>
          <option value="lowest">Lowest score first</option>
          {scoreKinds.map(([k, label]) => (
            <option key={k} value={k}>
              Lowest {label.toLowerCase()} first
            </option>
          ))}
        </NativeSelect>
      </Toolbar>

      <Panel>
        {!jobs ? (
          <Empty>Loading…</Empty>
        ) : !shown || !shown.length ? (
          <Empty>No reviews match.</Empty>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="pl-4">Finished</TableHead>
                <TableHead>Pull request</TableHead>
                <TableHead>Job</TableHead>
                <TableHead>State</TableHead>
                <TableHead>Scores</TableHead>
                <TableHead className="text-right">Comments / files</TableHead>
                <TableHead className="text-right">Tokens in / out</TableHead>
                <TableHead className="text-right">Took</TableHead>
                <TableHead />
              </TableRow>
            </TableHeader>
            <TableBody>
              {shown.map((j) => {
                const dur = j.started && !j.started.startsWith("0001-") ? new Date(j.finished).getTime() - new Date(j.started).getTime() : 0;
                return (
                  <TableRow key={j.id} className="cursor-pointer" onClick={() => setOpen(j.id)}>
                    <TableCell className="pl-4 text-muted-foreground" title={fmtDateTime(j.finished, true) + " · " + utcTitle(j.finished)}>
                      {ago(j.finished)}
                    </TableCell>
                    <TableCell>
                      <div className="font-medium">
                        {j.url ? (
                          <a className="inline-flex items-center gap-1 hover:underline" href={j.url} target="_blank" rel="noopener noreferrer" onClick={(e) => e.stopPropagation()}>
                            {j.repo} #{j.number} <ExternalLink className="size-3 text-muted-foreground" />
                          </a>
                        ) : (
                          `${j.repo} #${j.number}`
                        )}
                      </div>
                      <Sub>
                        {j.platform} · {j.host}
                      </Sub>
                      {!!j.labels?.length && (
                        <div className="mt-1">
                          <LabelBadges labels={j.labels} applied={j.labels_applied} on={j.kind === "labels" ? "issue" : undefined} onPick={(l) => setF({ label: l })} />
                        </div>
                      )}
                    </TableCell>
                    <TableCell>
                      <div>{j.kind === "labels" ? "issue labels" : j.kind}</div>
                      <Sub>{j.trigger + (j.requested_by ? " · " + j.requested_by : "")}</Sub>
                    </TableCell>
                    <TableCell className="max-w-64 whitespace-normal">
                      <StateBadge kind={j.state === "done" ? "on" : j.state === "failed" ? "off" : "idle"} title={superseded(j) ? "A newer commit was pushed during this review, so it posted nothing; the review of that commit takes over" : undefined}>
                        {superseded(j) ? "superseded" : j.state}
                      </StateBadge>
                      <ApprovalMark a={j.approval} />
                      {j.ended && (
                        <StateBadge kind="warn" className="ml-1" title={`The merge request was ${j.ended} while this review ran: its findings were posted after that`}>
                          {j.ended} during review
                        </StateBadge>
                      )}
                      {j.explanation ? (
                        <Sub className="line-clamp-2" title={j.explanation.summary + (j.explanation.fix ? " " + j.explanation.fix : "") + " (details for the raw response)"}>
                          {j.explanation.title}: {j.explanation.summary}
                        </Sub>
                      ) : (
                        (j.error || j.note) && <Sub className="line-clamp-2">{j.error ? j.error.slice(0, 120) : j.note}</Sub>
                      )}
                    </TableCell>
                    <TableCell>
                      <ScoreChips s={j.scores} />
                    </TableCell>
                    <TableCell className="text-right tabular-nums">
                      {j.comments} / {j.files}
                    </TableCell>
                    <TableCell className="text-right text-muted-foreground tabular-nums">
                      {fmtNum(j.tokens_in)} / {fmtNum(j.tokens_out)}
                    </TableCell>
                    <TableCell className="text-right text-muted-foreground tabular-nums">{fmtDur(dur)}</TableCell>
                    <TableCell className="pr-4 text-right">
                      <Button variant="ghost" size="sm" onClick={(e) => (e.stopPropagation(), setOpen(j.id))}>
                        Details
                      </Button>
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
      </Panel>
      {more && (
        <div>
          <Button variant="outline" onClick={() => jobs && loadJobs(jobs[jobs.length - 1].id)}>
            Load older
          </Button>
        </div>
      )}
      <Note>
        Every finished review, answer, help and learning job. Charts read hourly, daily and monthly rollups that are updated as each job finishes. Reviews are kept for the retention set in Settings; hourly detail for 3 days, daily and monthly totals for good.
        Scores (quality, security, maintainability, 1 to 100) come from the review; sorting by score orders the reviews loaded so far, and the score filter searches all of them.
      </Note>

      <SidePanel
        wide
        open={!!openJob}
        onClose={() => setOpen(null)}
        title={openJob ? `${openJob.repo} #${openJob.number}` : ""}
        description={openJob ? `${openJob.kind === "labels" ? "issue labels" : openJob.kind} · ${openJob.trigger} · ${openJob.state} · ${ago(openJob.finished)}` : undefined}
      >
        {openJob && <Detail key={openJob.id} job={openJob} onRerun={(isFull) => rerun(openJob, isFull)} />}
      </SidePanel>
    </section>
  );
}
