import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { get } from "./api";
import { Field, NativeSelect } from "./ui";

// Add repository, Add rule and Add learning pick platform and host from
// the configured code hosts in one select (issue #182): a repository on a
// host the console has no code host for never gets a webhook, and the
// API refuses it. With exactly one code host there is nothing to pick, so
// the field is hidden and that host is used (issue #185).

export type CodeHost = { platform: string; host: string; name: string; enabled: boolean };
export type Target = { platform: string; host: string };

export const platformName: Record<string, string> = { github: "GitHub", gitlab: "GitLab", bitbucket: "Bitbucket" };

const key = (t: Target) => t.platform + "|" + t.host.toLowerCase();

// useCodeHosts loads the configured code hosts (null while loading).
export function useCodeHosts() {
  const [hosts, setHosts] = useState<CodeHost[] | null>(null);
  useEffect(() => {
    get<{ hosts: CodeHost[] }>("/admin/api/hosts")
      .then((d) => setHosts(d.hosts || []))
      .catch(() => setHosts([]));
  }, []);
  return hosts;
}

// pickTarget is want when it is a configured host, else the first enabled
// host (the first at all if every one is off); null with none configured.
export function pickTarget(hosts: CodeHost[], want?: Partial<Target>): Target | null {
  const match = hosts.find((h) => want?.platform === h.platform && (want.host || "").toLowerCase() === h.host.toLowerCase());
  const h = match || hosts.find((x) => x.enabled) || hosts[0];
  return h ? { platform: h.platform, host: h.host } : null;
}

export function hostLabel(h: CodeHost) {
  const named = h.name && h.name.toLowerCase() !== h.host.toLowerCase() ? " (" + h.name + ")" : "";
  return (platformName[h.platform] || h.platform) + " · " + h.host + named + (h.enabled ? "" : " — disabled");
}

// HostSelect picks one configured code host. With none it says where to
// add one instead.
export function HostSelect({ hosts, value, onChange }: { hosts: CodeHost[] | null; value: Target | null; onChange: (t: Target) => void }) {
  if (hosts === null) return <NativeSelect disabled><option>Loading…</option></NativeSelect>;
  if (!hosts.length)
    return (
      <p role="status" className="rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-sm">
        No code hosts are configured yet. Add one under{" "}
        <Link className="font-medium underline underline-offset-2" to="/hosts">
          Code hosts
        </Link>{" "}
        first: only their repositories send webhooks.
      </p>
    );
  return (
    <NativeSelect
      aria-label="Code host"
      value={value ? key(value) : ""}
      onChange={(e) => {
        const h = hosts.find((x) => key(x) === e.target.value);
        if (h) onChange({ platform: h.platform, host: h.host });
      }}
    >
      {hosts.map((h) => (
        <option key={key(h)} value={key(h)}>
          {hostLabel(h)}
        </option>
      ))}
    </NativeSelect>
  );
}

// CodeHostField is the labelled Code host field of an Add dialog. With
// exactly one configured host it renders nothing: the dialogs preselect
// that host through pickTarget.
export function CodeHostField({ hosts, value, onChange, className = "sm:col-span-2" }: { hosts: CodeHost[] | null; value: Target | null; onChange: (t: Target) => void; className?: string }) {
  if (hosts?.length === 1) return null;
  return (
    <Field label="Code host" className={className}>
      <HostSelect hosts={hosts} value={value} onChange={onChange} />
    </Field>
  );
}
