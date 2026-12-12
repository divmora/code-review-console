// Code host errors, explained (issue #190): the server maps common API
// errors (401/403/404/409, ...) to what they usually mean and a fix; the
// raw response stays under a disclosure.
import { Link } from "react-router-dom";
import { ago, fmtDateTime } from "./format";
import { StateBadge, Sub } from "./ui";

export type Explanation = { kind: string; op: string; status: number; title: string; summary: string; fix?: string };

export type RepoFailure = { repo: string; count: number; last: string; last_job: number; raw: string; kind: string; title: string; summary: string; fix?: string };

export type FailureGroup = { kind: string; title: string; fix?: string; count: number; repos: RepoFailure[] };

// Benign kinds: nothing to fix.
const benign = new Set(["superseded", "own_pr"]);

export function isBenign(e?: Explanation | null) {
  return !!e && benign.has(e.kind);
}

// Raw is the code host's response, hidden until asked for.
export function Raw({ text, label = "Raw response" }: { text: string; label?: string }) {
  if (!text) return null;
  return (
    <details className="mt-2 text-xs">
      <summary className="cursor-pointer text-muted-foreground select-none hover:text-foreground">{label}</summary>
      <pre className="mt-1 font-mono whitespace-pre-wrap break-all text-muted-foreground">{text}</pre>
    </details>
  );
}

// ExplainedError is a job's code host error: what happened, the fix, and
// the raw response.
export function ExplainedError({ e, raw }: { e: Explanation; raw: string }) {
  const calm = isBenign(e);
  return (
    <div className={calm ? "rounded-md border p-3" : "rounded-md border border-warning/40 bg-warning-soft p-3"}>
      <div className={calm ? "font-medium" : "font-medium text-warning"}>
        {e.title} <span className="font-normal text-muted-foreground">(HTTP {e.status})</span>
      </div>
      <p className="mt-1 leading-relaxed">{e.summary}</p>
      {e.fix && <p className="mt-1 leading-relaxed text-muted-foreground">{e.fix}</p>}
      <Raw text={raw} />
    </div>
  );
}

// FailureBadges sum up a host's failures in its row ("Approvals not
// allowed · 3 projects").
export function FailureBadges({ groups, onOpen }: { groups?: FailureGroup[]; onOpen: () => void }) {
  if (!groups?.length) return null;
  return (
    <button type="button" className="mt-1.5 flex flex-wrap gap-1 text-left" onClick={onOpen} title="Code host errors in the last 7 days: show the projects and how to fix them">
      {groups.map((g) => (
        <StateBadge kind="warn" key={g.kind}>
          {g.title} · {g.repos.length === 1 ? "1 project" : g.repos.length + " projects"}
        </StateBadge>
      ))}
    </button>
  );
}

// FailureList is a host's failures by kind, with each project's latest
// error.
export function FailureList({ groups, host }: { groups: FailureGroup[]; host: string }) {
  return (
    <div className="grid gap-5 text-sm">
      {groups.map((g) => (
        <section key={g.kind} className="grid gap-2">
          <h3 className="font-semibold">
            {g.title} in {g.repos.length === 1 ? "1 project" : g.repos.length + " projects"}{" "}
            <span className="font-normal text-muted-foreground">({g.count === 1 ? "1 review" : g.count + " reviews"})</span>
          </h3>
          {g.fix && <p className="leading-relaxed text-muted-foreground">{g.fix}</p>}
          <div className="grid gap-2">
            {g.repos.map((r) => (
              <div key={r.repo} className="rounded-md border p-3">
                <div className="flex flex-wrap items-baseline justify-between gap-2">
                  <Link className="font-medium hover:underline" to={"/reviews?" + new URLSearchParams({ host, repo: r.repo })}>
                    {r.repo}
                  </Link>
                  <span className="text-xs text-muted-foreground" title={fmtDateTime(r.last, true)}>
                    {r.count === 1 ? "once" : r.count + " times"} · last {ago(r.last)}
                  </span>
                </div>
                <Sub>{r.summary}</Sub>
                <Raw text={r.raw} label="Latest raw response" />
              </div>
            ))}
          </div>
        </section>
      ))}
    </div>
  );
}
