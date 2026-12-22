import { useEffect, useMemo, useRef, useState } from "react";
import { Plus, Tags, X } from "lucide-react";
import { get, getBackground, post, qs } from "./api";
import { LabelReasons, LabelsLeftOut } from "./reviewinfo";
import type { Labels, Repo } from "./types";
import { errMsg, Field, FormGrid, NativeSelect, Sub, Tri } from "./ui";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";

// Label suggestions in review settings (issue #162). The patterns work as
// the CLI matches them: * any run of characters, ? one, case-insensitive,
// anything else literal; deny wins over suggest-only, which wins over allow.

export function labelGlob(pattern: string, name: string): boolean {
  const p = pattern.trim();
  if (!p) return false;
  if (!/[*?]/.test(p)) return p.toLowerCase() === name.toLowerCase();
  const re = "^" + p.split("").map((c) => (c === "*" ? ".*" : c === "?" ? "." : c.replace(/[.+^${}()|[\]\\/-]/g, "\\$&"))).join("") + "$";
  try {
    return new RegExp(re, "i").test(name);
  } catch {
    return false;
  }
}

// labelUse is how the patterns treat a label: set (allowed), suggest
// (suggest only), never (denied) or "" (no pattern matches: not used).
export function labelUse(name: string, allow: string[], suggestOnly: string[], deny: string[]): "set" | "suggest" | "never" | "" {
  if (deny.some((p) => labelGlob(p, name))) return "never";
  if (suggestOnly.some((p) => labelGlob(p, name))) return "suggest";
  if (allow.some((p) => labelGlob(p, name))) return "set";
  return "";
}

const scopeOf = (name: string) => {
  const i = name.lastIndexOf("::");
  return i > 0 ? name.slice(0, i) : "";
};

export const parsePatterns = (s: string) =>
  s
    .split(/[\n,]/)
    .map((x) => x.trim())
    .filter(Boolean);

export function labelsChip(l?: Labels): string | null {
  if (!l?.mode) return l && (l.allow || l.suggest_only || l.deny || l.require) ? "label patterns" : null;
  return "labels " + l.mode;
}

// LabelFields edits the labels block. The text fields hold one pattern
// per line (or comma-separated). require has a row per label with its
// companions, comma-separated.
type Companion = { label: string; needs: string };
export type LabelForm = { mode: string; allow: string; suggestOnly: string; deny: string; require: Companion[]; max: string; instructions: string };
type PatternKey = "allow" | "suggestOnly" | "deny";

export const labelForm = (l?: Labels): LabelForm => ({
  mode: l?.mode ?? "",
  allow: (l?.allow ?? []).join("\n"),
  suggestOnly: (l?.suggest_only ?? []).join("\n"),
  deny: (l?.deny ?? []).join("\n"),
  require: Object.entries(l?.require ?? {}).map(([label, needs]) => ({ label, needs: needs.join(", ") })),
  max: l?.max ? String(l.max) : "",
  instructions: l?.instructions ?? "",
});

export function labelsOf(f: LabelForm): Labels | undefined {
  const l: Labels = {};
  if (f.mode) l.mode = f.mode as Labels["mode"];
  const allow = parsePatterns(f.allow);
  const so = parsePatterns(f.suggestOnly);
  if (allow.length) l.allow = allow;
  if (so.length) l.suggest_only = so;
  const deny = parsePatterns(f.deny);
  if (deny.length) l.deny = deny;
  // A half-filled row is sent as it is, so the server says what is missing.
  const require = new Map<string, string[]>();
  for (const r of f.require) {
    const label = r.label.trim();
    const needs = parsePatterns(r.needs);
    if (label || needs.length) require.set(label, [...new Set([...(require.get(label) ?? []), ...needs])]);
  }
  if (require.size) l.require = Object.fromEntries(require);
  if (Number(f.max) > 0) l.max = Number(f.max);
  if (f.instructions.trim()) l.instructions = f.instructions.trim();
  return Object.keys(l).length ? l : undefined;
}

type LabelFieldsProps = {
  value: LabelForm;
  onChange: (f: LabelForm) => void;
  issues: boolean | null; // label issues too (null: inherit)
  onIssues: (v: boolean | null) => void;
  repo?: RepoRef;
};

export function LabelFields({ value, onChange, issues, onIssues, repo }: LabelFieldsProps) {
  const set = (k: Exclude<keyof LabelForm, "require">) => (v: string) => onChange({ ...value, [k]: v });
  const allow = parsePatterns(value.allow);
  const so = parsePatterns(value.suggestOnly);
  const deny = parsePatterns(value.deny);
  const setRow = (i: number, r: Partial<Companion>) => onChange({ ...value, require: value.require.map((x, j) => (j === i ? { ...x, ...r } : x)) });
  const addTo = (k: PatternKey, p: string) => {
    const cur = parsePatterns(value[k]);
    if (!cur.some((x) => x.toLowerCase() === p.toLowerCase())) onChange({ ...value, [k]: [...cur, p].join("\n") });
  };
  return (
    <div className="grid gap-3 rounded-md border p-3">
      <h3 className="flex items-center gap-1.5 text-xs font-semibold tracking-wide text-muted-foreground uppercase">
        <Tags className="size-3.5" /> Labels
      </h3>
      <FormGrid className="lg:grid-cols-2">
        <Field
          label="Label suggestions"
          hint={<Sub>Picks the project's own labels for each merge request. Suggest adds a line to the walkthrough; Apply also sets them (the bot only ever removes labels it set). Needs code-review-bot 0.8.0 or later.</Sub>}
        >
          <NativeSelect value={value.mode} onChange={(e) => set("mode")(e.target.value)}>
            <option value="">Inherit (repository config, off by default)</option>
            <option value="off">Off</option>
            <option value="suggest">Suggest</option>
            <option value="apply">Apply</option>
          </NativeSelect>
        </Field>
        {repo?.platform !== "bitbucket" && (
          <Field
            label="Also label issues"
            hint={<Sub>Runs these settings on issues too, when they are opened or reopened, or on <code>@bot labels</code> in a comment. Off by default. Turn on the webhook's issue events (Code hosts, Manage webhooks). Needs code-review-bot 0.15.0 or later.</Sub>}
          >
            <Tri value={issues} onChange={onIssues} on="On" off="Off" />
          </Field>
        )}
        <Field label="Labels per merge request" hint={<Sub>At most 10; one per scoped group like <code>type::</code>.</Sub>}>
          <Input type="number" min={1} max={10} placeholder="Inherit (4)" value={value.max} onChange={(e) => set("max")(e.target.value)} />
        </Field>
        <Field label="Allowed labels" hint={<Sub>One pattern per line, for example <code>type::*</code> or <code>backend</code>. Only labels the project already has are used. Empty: inherit.</Sub>}>
          <Textarea rows={3} placeholder={"type::*\ncomponent::*"} value={value.allow} onChange={(e) => set("allow")(e.target.value)} />
        </Field>
        <Field label="Suggest only" hint={<Sub>Shown in the walkthrough, never set, even in Apply mode, for example <code>priority::*</code>.</Sub>}>
          <Textarea rows={3} placeholder="priority::*" value={value.suggestOnly} onChange={(e) => set("suggestOnly")(e.target.value)} />
        </Field>
        <Field label="Never use" hint={<Sub>Left out even when an allowed pattern matches, for example <code>type::ignore</code>. Needs code-review-bot 0.15.0 or later.</Sub>}>
          <Textarea rows={3} placeholder="type::ignore" value={value.deny} onChange={(e) => set("deny")(e.target.value)} />
        </Field>
        <div className="grid content-start gap-1.5 lg:col-span-2" role="group" aria-label="Labels that go together">
          <span className="text-xs font-medium text-muted-foreground">Labels that go together</span>
          {value.require.map((r, i) => (
            <div key={i} className="flex items-center gap-1.5">
              <Input className="min-w-0" aria-label={`Label ${i + 1}`} placeholder="type::bug" value={r.label} onChange={(e) => setRow(i, { label: e.target.value })} />
              <span className="shrink-0 text-xs text-muted-foreground">needs one</span>
              <Input className="min-w-0" aria-label={`Companions of label ${i + 1}`} placeholder="bug::*" value={r.needs} onChange={(e) => setRow(i, { needs: e.target.value })} />
              <Button type="button" variant="ghost" size="icon" aria-label={`Remove rule ${i + 1}`} onClick={() => onChange({ ...value, require: value.require.filter((_, j) => j !== i) })}>
                <X />
              </Button>
            </div>
          ))}
          <div>
            <Button type="button" variant="outline" size="sm" onClick={() => onChange({ ...value, require: [...value.require, { label: "", needs: "" }] })}>
              <Plus /> Add rule
            </Button>
          </div>
          <Sub>
            The label is used only with one label matching the pattern, and those only with it. Separate several patterns with commas: one label of each. Companions must be allowed too. None: inherit. Needs code-review-bot 0.15.0 or later.
          </Sub>
        </div>
      </FormGrid>
      <Field label="Label instructions">
        <Textarea rows={2} maxLength={4000} placeholder="For example: type::maintenance is for refactors and dependency bumps" value={value.instructions} onChange={(e) => set("instructions")(e.target.value)} />
      </Field>
      <LabelPicker repo={repo} allow={allow} suggestOnly={so} deny={deny} onAdd={addTo} />
      <LabelTest scope={repo} labels={labelsOf(value)} />
      {!repo?.path && repo?.platform !== "bitbucket" && <LabelCoverage scope={repo} allow={allow} suggestOnly={so} deny={deny} />}
    </div>
  );
}

// RepoRef is what the settings are for: a repository (path) or a rule
// (pattern, "" for the whole host).
export type RepoRef = { platform: string; host: string; path?: string; pattern?: string };

type Tried = { state: string; error?: string; note?: string; tokens_in?: number; tokens_out?: number; explanation?: { title?: string }; result?: any };

// LabelTest shows which labels the settings as they are in the form would
// pick for a merge request. Nothing is saved, set or posted.
function LabelTest({ scope, labels }: { scope?: RepoRef; labels?: Labels }) {
  const [url, setUrl] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [res, setRes] = useState<{ job: Tried; settings: string } | null>(null);
  const gone = useRef(false);
  useEffect(() => {
    gone.current = false;
    return () => {
      gone.current = true;
    };
  }, []);
  const settings = JSON.stringify(labels ?? {});
  const run = async () => {
    const target = url.trim();
    setBusy(true);
    setErr("");
    setRes(null);
    try {
      const { since } = await post<{ since: string }>("/admin/api/label-test", { url: target, platform: scope?.platform, host: scope?.host, path: scope?.path, pattern: scope?.pattern, labels });
      for (const end = Date.now() + 10 * 60_000; !gone.current; ) {
        await new Promise((r) => setTimeout(r, 2000));
        if (gone.current) return;
        const job = await getBackground<Tried>("/admin/api/label-test" + qs({ url: target, since }));
        if (job.state !== "waiting") {
          setRes({ job, settings });
          return;
        }
        if (Date.now() > end) throw new Error("No answer after 10 minutes. It will show on Reviews (kind: label test) when it finishes.");
      }
    } catch (e) {
      setErr(errMsg(e));
    } finally {
      setBusy(false);
    }
  };
  const job = res?.job;
  const r = job?.result;
  return (
    <Field
      label="Try on a merge request"
      hint={<Sub>Shows what these settings would pick, saved or not, for a merge request the bot has reviewed. Nothing is posted or set. It uses tokens for one model call. Needs code-review-bot 0.16.0 or later.</Sub>}
    >
      <div className="flex flex-wrap gap-2">
        <Input
          className="min-w-0 flex-1"
          aria-label="Merge request URL"
          placeholder="https://gitlab.com/group/project/-/merge_requests/12"
          value={url}
          onChange={(e) => setUrl(e.target.value)}
          onKeyDown={(e) => {
            if (e.key !== "Enter") return;
            e.preventDefault();
            if (url.trim() && !busy) run();
          }}
        />
        <Button type="button" variant="outline" onClick={run} disabled={busy || !url.trim()}>
          {busy ? "Picking labels…" : "Try"}
        </Button>
      </div>
      {err && <p className="text-xs text-destructive">{err}</p>}
      {job && (
        <div className="grid gap-2 rounded-md border p-3 text-xs" role="status">
          {job.state === "failed" ? (
            <p className="text-destructive">{job.error || "The label test failed."}</p>
          ) : r?.labels ? (
            <>
              {r.labels.suggested?.length ? <LabelReasons r={r} /> : <p>No label would be picked.</p>}
              <LabelsLeftOut r={r} />
              {(r.labels.skipped ?? []).filter((s: any) => !s.label).map((s: any, i: number) => <p key={i} className="text-muted-foreground">{s.reason}</p>)}
            </>
          ) : (
            <p>{job.note || "No label would be picked."}</p>
          )}
          {job.state !== "failed" && r?.labels && job.note && <p className="text-destructive">{job.note}</p>}
          {res.settings !== settings && <p className="text-muted-foreground">The settings changed since: try again to see their effect.</p>}
        </div>
      )}
    </Field>
  );
}

type Coverage = { repos: string[]; labels: { name: string; repos: number[] }[]; failed: { repo: string; error: string }[]; total: number };

// LabelCoverage says in how many of the reviewed repositories under a rule
// (or all of them) each allowed pattern matches a label: the bot uses only
// labels a project already has, and suggests nothing where they're missing.
function LabelCoverage({ scope, allow, suggestOnly, deny }: { scope?: RepoRef; allow: string[]; suggestOnly: string[]; deny: string[] }) {
  const [cov, setCov] = useState<Coverage | null>(null);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const patterns = [...new Set([...allow, ...suggestOnly])];
  const load = () => {
    setBusy(true);
    setErr("");
    post<Coverage>("/admin/api/label-coverage", scope ? { platform: scope.platform, host: scope.host, pattern: scope.pattern ?? "" } : {})
      .then(setCov)
      .catch((e) => {
        setCov(null);
        setErr(errMsg(e));
      })
      .finally(() => setBusy(false));
  };
  const rows = patterns.map((p) => {
    const have = new Set<number>();
    for (const l of cov?.labels ?? []) if (labelGlob(p, l.name) && !deny.some((d) => labelGlob(d, l.name))) l.repos.forEach((i) => have.add(i));
    return { p, have: have.size, missing: (cov?.repos ?? []).filter((_, i) => !have.has(i)) };
  });
  const n = cov?.repos.length ?? 0;
  const gaps = rows.filter((r) => r.missing.length);
  const repos = (k: number) => k + (k === 1 ? " repository" : " repositories");
  return (
    <div className="grid gap-2">
      <div>
        <Button type="button" variant="outline" size="sm" onClick={load} disabled={busy || !patterns.length} title={patterns.length ? undefined : "Add allowed labels first"}>
          {busy ? "Reading labels…" : "Check which repositories have these labels"}
        </Button>
      </div>
      {err && <p className="text-xs text-destructive">{err}</p>}
      {cov && n === 0 && !cov.failed.length && <Sub>No reviewed repository here yet.</Sub>}
      {n > 0 && patterns.length > 0 && !gaps.length && <Sub>Every pattern matches a label in all {repos(n)}.</Sub>}
      {n > 0 && gaps.length > 0 && (
        <>
          <Sub>The bot uses only labels a project already has, so it suggests nothing from a pattern where its labels are missing.</Sub>
          <ul className="grid gap-1.5 text-xs" aria-label="Label coverage">
            {rows.map((r) => (
              <li key={r.p}>
                <code>{r.p}</code>: {r.have} of {repos(n)}
                {r.missing.length > 0 && r.missing.length < n && (
                  <span className="text-muted-foreground">
                    {" "}· missing in {r.missing.slice(0, 5).join(", ")}
                    {r.missing.length > 5 && ` and ${r.missing.length - 5} more`}
                  </span>
                )}
              </li>
            ))}
          </ul>
        </>
      )}
      {cov && cov.failed.length > 0 && (
        <p className="text-xs text-destructive">
          Could not read {repos(cov.failed.length)}, not counted above: {cov.failed.slice(0, 3).map((f) => `${f.repo} (${f.error})`).join(", ")}
          {cov.failed.length > 3 && ` and ${cov.failed.length - 3} more`}
        </p>
      )}
      {cov && cov.total > n + cov.failed.length && <Sub>Only the first {n + cov.failed.length} of {repos(cov.total)} were read.</Sub>}
    </div>
  );
}

type Listed = { listable: boolean; labels: { name: string; description?: string }[] };

// LabelPicker reads a repository's labels from the code host (with the
// bot's token) and shows which ones the patterns allow.
function LabelPicker({ repo, allow, suggestOnly, deny, onAdd }: { repo?: RepoRef; allow: string[]; suggestOnly: string[]; deny: string[]; onAdd: (k: PatternKey, p: string) => void }) {
  const [as, setAs] = useState<PatternKey>("allow");
  const verb = { allow: "Allow", suggestOnly: "Suggest only", deny: "Never use" }[as];
  const done = { allow: "set", suggestOnly: "suggest", deny: "never" }[as];
  const [open, setOpen] = useState(false);
  const [repos, setRepos] = useState<Repo[]>([]);
  const [pick, setPick] = useState(repo?.path ? `${repo.platform}:${repo.host}/${repo.path}` : "");
  const [res, setRes] = useState<Listed | null>(null);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (open && !repos.length) get<Repo[]>("/admin/api/repos").then((r) => setRepos(r || [])).catch(() => {});
  }, [open]); // eslint-disable-line react-hooks/exhaustive-deps
  const options = repos.filter((r) => !repo || (r.platform === repo.platform && r.host === repo.host)).map((r) => `${r.platform}:${r.host}/${r.path}`);
  const load = () => {
    const m = /^([a-z]+):([^/]+)\/(.+)$/.exec(pick.trim());
    const ref = m ? { platform: m[1], host: m[2], repo: m[3] } : repo ? { platform: repo.platform, host: repo.host, repo: pick.trim() } : null;
    if (!ref || !ref.repo) {
      setErr("Pick a repository (platform:host/path).");
      return;
    }
    setBusy(true);
    setErr("");
    post<Listed>("/admin/api/repo-labels", ref)
      .then(setRes)
      .catch((e) => {
        setRes(null);
        setErr(errMsg(e));
      })
      .finally(() => setBusy(false));
  };
  const groups = useMemo(() => {
    const g = new Map<string, { name: string; description?: string }[]>();
    for (const l of res?.labels ?? []) {
      const s = scopeOf(l.name);
      g.set(s, [...(g.get(s) ?? []), l]);
    }
    return [...g.entries()].sort(([a], [b]) => (a === "" ? 1 : b === "" ? -1 : a.localeCompare(b)));
  }, [res]);
  const used = (res?.labels ?? []).filter((l) => ["set", "suggest"].includes(labelUse(l.name, allow, suggestOnly, deny))).length;
  if (!open) {
    return (
      <div>
        <Button type="button" variant="outline" size="sm" onClick={() => setOpen(true)}>
          Pick from a repository's labels
        </Button>
      </div>
    );
  }
  return (
    <div className="grid gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <Input className="max-w-md" list="label-picker-repos" placeholder={repo ? "group/project" : "gitlab:gitlab.com/group/project"} value={pick} onChange={(e) => setPick(e.target.value)} onKeyDown={(e) => e.key === "Enter" && (e.preventDefault(), load())} />
        <datalist id="label-picker-repos">
          {options.map((o) => (
            <option key={o} value={o} />
          ))}
        </datalist>
        <Button type="button" size="sm" onClick={load} disabled={busy}>
          {busy ? "Reading…" : "Show labels"}
        </Button>
        <Button type="button" variant="ghost" size="sm" onClick={() => setOpen(false)}>
          Close
        </Button>
      </div>
      {err && <p className="text-xs text-destructive">{err}</p>}
      {res && !res.listable && (
        <Sub>Bitbucket pull requests have no labels: only exact names in Allowed labels are suggested, in the walkthrough.</Sub>
      )}
      {res?.listable && (
        <>
          <Sub>
            {res.labels.length} labels; the patterns use {used}. <Badge variant="default">set</Badge> allowed · <Badge variant="secondary">suggest</Badge> suggest only · <Badge variant="destructive">never</Badge> never used
          </Sub>
          <label className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
            Click a label, or a scope for all of it, to
            <NativeSelect className="w-auto" value={as} onChange={(e) => setAs(e.target.value as PatternKey)}>
              <option value="allow">allow it</option>
              <option value="suggestOnly">suggest it only</option>
              <option value="deny">never use it</option>
            </NativeSelect>
          </label>
          <div className="grid max-h-72 gap-2 overflow-y-auto">
            {groups.map(([scope, ls]) => (
              <div key={scope || "-"} className="flex flex-wrap items-center gap-1.5">
                {scope ? (
                  <Button type="button" variant="ghost" size="sm" className="h-6 px-1.5 font-mono text-xs" title={`${verb}: ${scope}::*`} onClick={() => onAdd(as, scope + "::*")}>
                    {scope}::*
                  </Button>
                ) : (
                  <span className="px-1.5 text-xs text-muted-foreground">unscoped</span>
                )}
                {ls.map((l) => {
                  const u = labelUse(l.name, allow, suggestOnly, deny);
                  return (
                    <button type="button" key={l.name} title={l.description || verb + ": " + l.name} onClick={() => u !== done && onAdd(as, l.name)}>
                      <Badge variant={u === "set" ? "default" : u === "suggest" ? "secondary" : u === "never" ? "destructive" : "outline"} className={u ? "" : "text-muted-foreground"}>
                        {l.name}
                      </Badge>
                    </button>
                  );
                })}
              </div>
            ))}
          </div>
        </>
      )}
    </div>
  );
}
