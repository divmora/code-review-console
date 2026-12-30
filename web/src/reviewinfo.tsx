import { fmtNum } from "./format";

// What code-review-bot 0.10.0 and later add to a review's result: what each
// score rests on, the findings by severity, the cross-file context used,
// answers cut off at max_tokens, and every model call. 0.12.1 adds
// cross_checked: "X is missing" findings that another changed file answers,
// posted as questions. 0.14.0 adds prompt-cache tokens per call
// (cache_read_tokens, cache_write_tokens) and prompt_layout. 0.15.0 names the
// rule that left a label out (labels.skipped). 0.26.0 adds coverage (a merge
// request over the file limit is reviewed in parts) and, to upgrades, the
// calls a major library upgrade may break (changed_used). 0.27.1 names the
// commit .codereview.yaml was read from (config_source). 0.27.2 says when the
// code host didn't list every changed file (files_incomplete,
// coverage.incomplete). 0.27.3 names the file a library's old version was in
// when it isn't the one that makes the upgrade (upgrades.from_path), and the
// old version can be "unknown". 0.28.0 says when the bot changed the merge
// request's title (title_change). 0.28.1 adds fix_checks (shown in
// pages/Reviews.tsx, like reply_checks). Older results have none of it, and the
// sections are left out.

type ScoreBasis = {
  name: string; score: number; findings?: Record<string, number>;
  new?: number; overflow?: number; repeated?: number; carried?: number; reason?: string;
};
type LLMCall = {
  step: string; model: string; stop_reason?: string; input_tokens?: number; output_tokens?: number;
  truncated_retries?: number; error?: string; cache_read_tokens?: number; cache_write_tokens?: number;
};
type ConfigSource = { branch?: string; sha: string; fallback?: string };
type CrossFile = { source?: string; symbols: number; call_sites: number; definitions: number; note?: string };

const severities = ["critical", "major", "minor", "nitpick"];

// counts lists the non-zero counts of m in the order given, then any other.
function counts(m: Record<string, number> | undefined, order: string[]) {
  if (!m) return "";
  const keys = [...order.filter((k) => m[k]), ...Object.keys(m).filter((k) => !order.includes(k) && m[k])];
  return keys.map((k) => m[k] + " " + (k === "question" && m[k] > 1 ? "questions" : k)).join(" · ");
}

function where(b: ScoreBasis) {
  const parts = [
    b.new && b.new + " new",
    b.overflow && b.overflow + " beyond the comment limit",
    b.repeated && b.repeated + " already commented",
    b.carried && b.carried + " still open from earlier",
  ].filter(Boolean);
  return parts.length ? " (" + parts.join(", ") + ")" : "";
}

export function ScoreBases({ r }: { r: any }) {
  const basis: ScoreBasis[] = r?.score_basis ?? [];
  const mix: Record<string, number> | undefined = r?.severity_mix;
  const mixText = counts(mix, [...severities, "question"]);
  if (!basis.length && !mix) return null;
  return (
    <div className="grid gap-1 text-xs text-muted-foreground">
      {basis.map((b) => (
        <p key={b.name}>
          <span className="text-foreground">{b.name} {b.score}</span>
          {": "}
          {counts(b.findings, severities) ? "rests on " + counts(b.findings, severities) + where(b) : "no finding behind it"}
          {b.reason ? " — " + b.reason : ""}
        </p>
      ))}
      {mix && <p>New findings by severity: {mixText || "none"}</p>}
    </div>
  );
}

// LabelsLeftOut lists the labels the model picked that a rule left out, with
// the reason (skipped[].rule comes from code-review-bot 0.15.0).
export function LabelsLeftOut({ r }: { r: any }) {
  const skipped: { label: string; rule?: string; reason: string }[] = (r?.labels?.skipped ?? []).filter((s: any) => s.label && s.rule);
  if (!skipped.length) return null;
  return (
    <p className="text-xs text-muted-foreground">
      Labels left out:{" "}
      {skipped.map((s, i) => (
        <span key={i}>
          {i > 0 && " · "}
          <span className="text-foreground">{s.label}</span> ({s.reason.replace(/`/g, "")})
        </span>
      ))}
    </p>
  );
}

// LabelReasons lists the labels picked and why.
export function LabelReasons({ r }: { r: any }) {
  const picks: { name: string; reason?: string; suggest_only?: boolean }[] = r?.labels?.suggested ?? [];
  if (!picks.length) return null;
  return (
    <ul className="grid gap-1 text-xs text-muted-foreground">
      {picks.map((p) => (
        <li key={p.name}>
          <span className="text-foreground">{p.name}</span>
          {p.reason && ": " + p.reason}
          {p.suggest_only && " (suggested only)"}
        </li>
      ))}
    </ul>
  );
}

type Coverage = { files: number; reviewed: number; over_limit?: number; incomplete?: boolean };

// PartlyReviewed says that files were left out of the review: over the limit
// (left for the next one), or missing from the code host's list.
export function PartlyReviewed({ r }: { r: any }) {
  const c: Coverage | undefined = r?.coverage;
  const missing: string = r?.files_incomplete ?? "";
  if (!c?.over_limit && !missing) return null;
  return (
    <div className="grid gap-1 rounded-md border border-warning/60 p-3 text-muted-foreground">
      <div className="font-medium text-foreground">
        {c ? `${fmtNum(c.reviewed)} of ${missing ? "at least " : ""}${fmtNum(c.files)} changed files reviewed so far` : "Not all changed files reviewed"}
      </div>
      {missing && (
        <p className="break-words">
          The list of changed files is incomplete: {missing}. The missing files weren't reviewed, and the bot won't
          approve while any are missing, whatever the path filters exclude. Splitting the merge request up helps.
        </p>
      )}
      {!!c?.over_limit && (
        <p>
          This merge request has more files than one review takes, so the riskiest went first. {fmtNum(c.over_limit)}{" "}
          {c.over_limit === 1 ? "file is" : "files are"} not reviewed yet, and the bot won't approve until all are.
        </p>
      )}
    </div>
  );
}

// TitleChanged says that the bot replaced the merge request's title, and why.
export function TitleChanged({ r }: { r: any }) {
  const c: { from: string; to: string; placeholder?: boolean } | undefined = r?.title_change;
  if (!c) return null;
  return (
    <p className="text-xs break-words text-muted-foreground">
      Title changed to <span className="text-foreground">{c.to}</span> (it was {c.from || "empty"}),{" "}
      {c.placeholder ? "as its author asked in the title" : "because the old one said nothing about the change"}.
    </p>
  );
}

type UsedAPI = { name: string; total: number; uses?: string[] };
type Upgrade = { library: string; from: string; from_path?: string; to: string; still_used?: UsedAPI[]; changed_used?: UsedAPI[]; note?: string };

// Upgrades lists the major library upgrades and the code they may break.
function Upgrades({ list }: { list: Upgrade[] }) {
  const uses = (l: UsedAPI[]) => l.map((a) => a.name + (a.uses?.length ? " (" + a.uses[0] + (a.total > 1 ? ` and ${a.total - 1} more` : "") + ")" : "")).join(", ");
  return (
    <ul className="grid gap-1">
      {list.map((u) => (
        <li key={u.library} className="break-words">
          Major upgrade: <span className="text-foreground">{u.library}</span> {u.from === "unknown" ? "unknown version" : u.from}
          {u.from_path ? " (in " + u.from_path + ")" : ""} → {u.to}
          {u.still_used?.length ? "; may have removed " + uses(u.still_used) : ""}
          {u.changed_used?.length ? "; may break " + uses(u.changed_used) : ""}
          {!u.still_used?.length && !u.changed_used?.length && !u.note ? "; nothing found that it breaks" : ""}
          {u.note ? " — " + u.note : ""}
        </li>
      ))}
    </ul>
  );
}

export function RunInfo({ r }: { r: any }) {
  const truncated: string[] = r?.truncated ?? [];
  const calls: LLMCall[] = r?.llm_calls ?? [];
  const cf: CrossFile | undefined = r?.cross_file;
  const crossChecked: number = r?.cross_checked ?? 0;
  const layout: string = r?.prompt_layout ?? "";
  const upgrades: Upgrade[] = r?.upgrades ?? [];
  const source: ConfigSource | undefined = r?.config_source;
  const cached = calls.some((c) => c.cache_read_tokens || c.cache_write_tokens);
  const sum = (k: "cache_read_tokens" | "cache_write_tokens") => calls.reduce((n, c) => n + (c[k] ?? 0), 0);
  if (!truncated.length && !calls.length && !cf && !crossChecked && !layout && !upgrades.length && !source) return null;
  return (
    <div className="grid gap-2 text-xs text-muted-foreground">
      {source && (
        <p className="break-words">
          Repository settings read from {source.fallback ? "the base commit" : source.branch || "the target branch"} at {source.sha.slice(0, 7)}
          {source.fallback ? " — " + source.fallback : ""}
        </p>
      )}
      {cf && (
        <p>
          Cross-file context{cf.source ? " (" + cf.source + ")" : ""}:{" "}
          {cf.symbols ? `${cf.symbols} symbols · ${cf.call_sites} call sites · ${cf.definitions} definitions` : "none"}
          {cf.note ? " — " + cf.note : ""}
        </p>
      )}
      {upgrades.length > 0 && <Upgrades list={upgrades} />}
      {(layout || cached) && (
        <p>
          {layout && <>Prompt layout: {layout === "shared" ? "shared (the diff first in every step)" : layout === "per_step" ? "per step" : layout}</>}
          {layout && cached && " · "}
          {cached && <>Prompt cache: {fmtNum(sum("cache_read_tokens"))} tokens read, {fmtNum(sum("cache_write_tokens"))} written</>}
        </p>
      )}
      {crossChecked > 0 && (
        <p>
          {crossChecked === 1 ? "1 finding" : `${crossChecked} findings`} said something was missing that another changed
          file adds, so {crossChecked === 1 ? "it was" : "they were"} posted as {crossChecked === 1 ? "a question" : "questions"}.
        </p>
      )}
      {truncated.length > 0 && (
        <div className="rounded-md border border-warning/60 p-2.5">
          <div className="mb-1 font-medium text-foreground">Answers cut off at the output limit ({truncated.length})</div>
          <ul className="grid list-disc gap-0.5 pl-4">
            {truncated.map((t, i) => <li key={i}>{t}</li>)}
          </ul>
          <p className="mt-1">Raise the model profile's output tokens (max_tokens, max_tokens_cap) or lower tokens per model call.</p>
        </div>
      )}
      {calls.length > 0 && (
        <details>
          <summary className="cursor-pointer">Model calls ({calls.length})</summary>
          <table className="mt-1.5 w-full text-left">
            <thead>
              <tr className="text-foreground">
                <th className="pr-2 font-medium">Step</th><th className="pr-2 font-medium">Model</th><th className="pr-2 font-medium">Stop</th>
                <th className="pr-2 text-right font-medium">In</th>{cached && <><th className="pr-2 text-right font-medium">Cache read</th><th className="pr-2 text-right font-medium">Cache write</th></>}
                <th className="pr-2 text-right font-medium">Out</th><th className="font-medium">Note</th>
              </tr>
            </thead>
            <tbody>
              {calls.map((c, i) => (
                <tr key={i} className="align-top">
                  <td className="pr-2">{c.step}</td>
                  <td className="pr-2 break-all">{c.model}</td>
                  <td className="pr-2">{c.stop_reason || "—"}</td>
                  <td className="pr-2 text-right tabular-nums">{c.input_tokens ? fmtNum(c.input_tokens) : "—"}</td>
                  {cached && (
                    <>
                      <td className="pr-2 text-right tabular-nums">{c.cache_read_tokens ? fmtNum(c.cache_read_tokens) : "—"}</td>
                      <td className="pr-2 text-right tabular-nums">{c.cache_write_tokens ? fmtNum(c.cache_write_tokens) : "—"}</td>
                    </>
                  )}
                  <td className="pr-2 text-right tabular-nums">{c.output_tokens ? fmtNum(c.output_tokens) : "—"}</td>
                  <td className={c.error ? "text-destructive" : ""}>
                    {[c.truncated_retries ? `retried ${c.truncated_retries}× with a higher limit` : "", c.error || ""].filter(Boolean).join(" · ")}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </details>
      )}
    </div>
  );
}
