import { useEffect, useState } from "react";
import { ExternalLink, Plus, Search } from "lucide-react";
import { del, get, post, put } from "../api";
import { ago } from "../format";
import { CodeHostField, pickTarget, useCodeHosts } from "../hostpick";
import { Empty, errMsg, Field, FormGrid, Locked, NativeSelect, Note, Panel, SidePanel, Sub, Toolbar, useConfirm, useFeature, useToast } from "../ui";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";

type Learning = {
  id: number; platform: string; host: string; scope: string; text: string; path: string;
  status: "active" | "pending" | "disabled"; source: string; source_url: string; source_author: string; source_role?: string; updated_at: string; updated_by: string;
  reason: Reason; reason_note: string; pr_only: boolean; source_number: number; source_state: "" | "open" | "merged" | "closed";
  flags?: string[]; similar?: number[];
};

type Reason = "" | "wrong" | "outdated" | "duplicate" | "hides" | "other";
const reasonLabel: Record<Exclude<Reason, "">, string> = { wrong: "Wrong", outdated: "Outdated", duplicate: "Duplicate", hides: "Hides a real problem", other: "Other" };
const rejected = (l: Learning) => l.status === "disabled" && (l.reason === "wrong" || l.reason === "hides");

// Why a learning may be outdated (the server's flags).
const flagLabel: Record<string, string> = {
  source_merged: "The merge request it came from has been merged",
  source_closed: "The merge request it came from was closed without merging",
  no_files: "No file on the default branch matches its path",
  one_change: "Reads like a rule for one ticket or merge request",
};

function ReasonFields({ reason, note, onReason, onNote }: { reason: Reason; note: string; onReason: (r: Reason) => void; onNote: (n: string) => void }) {
  return (
    <>
      <Field label="Reason">
        <NativeSelect value={reason} onChange={(e) => onReason(e.target.value as Reason)}>
          <option value="">Choose a reason</option>
          {Object.entries(reasonLabel).map(([v, label]) => (
            <option key={v} value={v}>
              {label}
            </option>
          ))}
        </NativeSelect>
      </Field>
      <Field label="Note">
        <Input value={note} maxLength={300} placeholder="optional, e.g. what replaced it" onChange={(e) => onNote(e.target.value)} />
      </Field>
    </>
  );
}

// DisableDialog asks why before a learning is disabled or rejected.
function DisableDialog({ l, onDisable, onCancel }: { l: Learning; onDisable: (reason: Reason, note: string) => void; onCancel: () => void }) {
  const [reason, setReason] = useState<Reason>("");
  const [note, setNote] = useState("");
  return (
    <DialogContent className="sm:max-w-lg">
      <DialogHeader>
        <DialogTitle>{l.status === "pending" ? "Reject this learning?" : "Disable this learning?"}</DialogTitle>
        <DialogDescription>{l.text}</DialogDescription>
      </DialogHeader>
      <ReasonFields reason={reason} note={note} onReason={setReason} onNote={setNote} />
      {(reason === "wrong" || reason === "hides") && <Note>If a similar learning comes in later, it waits for approval with this decision next to it.</Note>}
      <DialogFooter>
        <Button variant="outline" onClick={onCancel}>
          Cancel
        </Button>
        <Button disabled={!reason} onClick={() => onDisable(reason, note.trim())}>
          {l.status === "pending" ? "Reject" : "Disable"}
        </Button>
      </DialogFooter>
    </DialogContent>
  );
}

const sourceLabel: Record<string, string> = { reply: "from a reply", command: "@bot remember", manual: "added here" };

function Editor({ l, onSave, onCancel, onDelete }: { l: Learning; onSave: (b: Partial<Learning>) => void; onCancel: () => void; onDelete: () => void }) {
  const [scope, setScope] = useState(l.scope);
  const [path, setPath] = useState(l.path);
  const [text, setText] = useState(l.text);
  const [prOnly, setPROnly] = useState(l.pr_only);
  const [reason, setReason] = useState<Reason>(l.reason);
  const [note, setNote] = useState(l.reason_note);
  return (
    <div className="grid gap-4">
      <Field label="Applies to">
        <Input value={scope} placeholder="empty = whole host · group · group/repo" onChange={(e) => setScope(e.target.value)} />
      </Field>
      <Field label="Only files matching">
        <Input value={path} placeholder="optional glob" onChange={(e) => setPath(e.target.value)} />
      </Field>
      <Field label="Learning">
        <Textarea rows={5} maxLength={600} value={text} onChange={(e) => setText(e.target.value)} />
      </Field>
      {l.source_number > 0 && l.source_state !== "merged" && (
        <Field label="Merge requests" hint={<Sub>Limited to its own, it is disabled when that is merged.</Sub>}>
          <NativeSelect value={String(prOnly)} onChange={(e) => setPROnly(e.target.value === "true")}>
            <option value="false">Every one it matches</option>
            <option value="true">Only the one it came from (#{l.source_number})</option>
          </NativeSelect>
        </Field>
      )}
      {l.status === "disabled" && <ReasonFields reason={reason} note={note} onReason={setReason} onNote={setNote} />}
      <div className="flex flex-wrap gap-2">
        <Button onClick={() => onSave({ scope: scope.trim(), path: path.trim(), text: text.trim(), pr_only: prOnly, reason, reason_note: note.trim() })}>Save</Button>
        <Button variant="outline" onClick={onCancel}>
          Cancel
        </Button>
        <span className="flex-1" />
        <Button variant="ghost" className="text-destructive hover:text-destructive" onClick={onDelete}>
          Delete
        </Button>
      </div>
    </div>
  );
}

export default function Learnings() {
  const toast = useToast();
  const confirm = useConfirm();
  const licensed = useFeature("learnings");
  const [list, setList] = useState<Learning[] | null>(null);
  const [q, setQ] = useState("");
  const [status, setStatus] = useState("");
  const [reason, setReason] = useState("");
  const [disabling, setDisabling] = useState<Learning | null>(null);
  const [editing, setEditing] = useState<number | null>(null);
  const [adding, setAdding] = useState(false);
  const [form, setForm] = useState({ platform: "", host: "", scope: "", path: "", text: "" });
  const codeHosts = useCodeHosts();
  useEffect(() => {
    const t = codeHosts && pickTarget(codeHosts);
    if (t) setForm((f) => ({ ...f, ...t }));
  }, [codeHosts]);

  // Every change can alter what the others are flagged for, so the list is read again.
  const load = () => get<{ learnings: Learning[] }>("/admin/api/learnings").then((d) => setList(d.learnings || [])).catch((e) => toast(errMsg(e), true));
  useEffect(() => {
    load();
  }, []);
  const save = (l: Learning, patch: Partial<Learning>) =>
    put<Learning>("/admin/api/learnings/" + l.id, { scope: l.scope, text: l.text, path: l.path, status: l.status, reason: l.reason, reason_note: l.reason_note, pr_only: l.pr_only, ...patch }).then(async (x) => {
      await load();
      return x;
    });
  const add = () =>
    post<Learning>("/admin/api/learnings", form)
      .then(async () => {
        await load();
        setForm({ ...form, text: "" });
        setAdding(false);
        toast("Learning added");
      })
      .catch((e) => toast(errMsg(e), true));
  const remove = async (l: Learning) => {
    if (!(await confirm({ title: "Delete this learning?", description: l.text, action: "Delete", danger: true }))) return;
    del("/admin/api/learnings/" + l.id)
      .then(() => {
        setList((ls) => (ls || []).filter((x) => x.id !== l.id));
        setEditing(null);
        toast("Deleted");
      })
      .catch((e) => toast(errMsg(e), true));
  };

  const setStatusOf = async (l: Learning, to: Learning["status"]) => {
    if (to === "disabled") return setDisabling(l);
    if (rejected(l) && !(await confirm({ title: "Use this learning again?", description: `It was disabled as “${reasonLabel[l.reason as Exclude<Reason, "">]}”${l.updated_by ? " by " + l.updated_by : ""}.${l.reason_note ? " " + l.reason_note : ""}`, action: "Use it again" }))) return;
    save(l, { status: to, reason: "", reason_note: "" }).then((x) => toast("Learning " + x.status)).catch((x) => toast(errMsg(x), true));
  };

  const byId = new Map((list || []).map((l) => [l.id, l]));
  const outdated = (l: Learning) => !!l.flags?.length;
  const similar = (l: Learning) => !!l.similar?.length;
  const counts = { active: 0, pending: 0, disabled: 0 };
  (list || []).forEach((l) => (counts[l.status] += 1));
  const shown = (list || []).filter((l) => (!status || (status === "outdated" ? outdated(l) : status === "similar" ? similar(l) : l.status === status)) && (status !== "disabled" || !reason || (reason === "none" ? !l.reason : l.reason === reason)) && (!q || (l.text + " " + l.scope + " " + l.host + " " + l.path + " " + l.reason_note).toLowerCase().includes(q.toLowerCase())));
  const edited = list?.find((l) => l.id === editing) ?? null;

  return (
    <section className="grid gap-4">
      {!licensed && (
        <Locked feature="learnings">
          Capturing team decisions from review replies, <code>@bot remember</code>, and applying them to reviews are part of the licensed console. Without a license nothing new is learned and existing learnings are not applied.
        </Locked>
      )}
      <Toolbar>
        <div className="relative w-full sm:w-64">
          <Search className="pointer-events-none absolute top-2.5 left-2.5 size-4 text-muted-foreground" />
          <Input type="search" className="pl-8" placeholder="Search learnings" aria-label="Search learnings" value={q} onChange={(e) => setQ(e.target.value)} />
        </div>
        <NativeSelect className="w-auto" aria-label="Status" value={status} onChange={(e) => setStatus(e.target.value)}>
          <option value="">Any status</option>
          <option value="active">Active</option>
          <option value="pending">Waiting for approval</option>
          <option value="disabled">Disabled</option>
          <option value="outdated">May be outdated ({(list || []).filter(outdated).length})</option>
          <option value="similar">Similar to another ({(list || []).filter(similar).length})</option>
        </NativeSelect>
        {status === "disabled" && (
          <NativeSelect className="w-auto" aria-label="Reason" value={reason} onChange={(e) => setReason(e.target.value)}>
            <option value="">Any reason</option>
            {Object.entries(reasonLabel).map(([v, label]) => (
              <option key={v} value={v}>
                {label}
              </option>
            ))}
            <option value="none">No reason given</option>
          </NativeSelect>
        )}
        <span className="text-sm text-muted-foreground">{list && `${counts.active} active · ${counts.pending} waiting · ${counts.disabled} disabled`}</span>
        <span className="flex-1" />
        {licensed && (
          <Button variant="outline" onClick={() => setAdding(true)}>
            <Plus /> Add learning
          </Button>
        )}
      </Toolbar>

      <Panel>
        {!list ? (
          <Empty>Loading…</Empty>
        ) : !shown.length ? (
          <Empty>{list.length ? "No learnings match." : "No learnings yet. Reply to one of the bot's comments with a team decision, or use @bot remember."}</Empty>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="pl-4">Applies to</TableHead>
                <TableHead>Learning</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Source</TableHead>
                <TableHead />
              </TableRow>
            </TableHeader>
            <TableBody>
              {shown.map((l) => (
                <TableRow key={l.id}>
                  <TableCell className="pl-4 align-top">
                    <div>{l.scope ? <code>{l.scope}</code> : <b>Whole host</b>}</div>
                    <Sub>
                      {l.platform} · {l.host}
                    </Sub>
                  </TableCell>
                  <TableCell className="min-w-64 align-top whitespace-normal">
                    <div>{l.text}</div>
                    {l.path && (
                      <Badge variant="outline" className="mt-1 shrink justify-start rounded-md font-normal break-all whitespace-normal text-muted-foreground">
                        files: {l.path}
                      </Badge>
                    )}
                    {l.pr_only && <Sub>Only for the merge request it came from (#{l.source_number})</Sub>}
                    {outdated(l) && (
                      <div className="mt-1.5 grid gap-0.5 text-xs text-warning">
                        {l.flags!.map((f) => (
                          <div key={f}>{flagLabel[f] || f}.</div>
                        ))}
                      </div>
                    )}
                    {(l.similar || []).map((id) => byId.get(id)).filter((o): o is Learning => !!o).map((o) => (
                      <div key={o.id} className="mt-1.5 border-l-2 border-warning pl-2 text-xs text-muted-foreground">
                        <b>
                          {o.status === "disabled" ? `Similar to one ${o.updated_by || "an admin"} disabled as “${reasonLabel[o.reason as Exclude<Reason, "">]}”` : o.status === "pending" ? "Similar to one that is waiting" : "Similar to an active one"}
                          {o.scope !== l.scope && ` (${o.scope || "whole host"})`}:
                        </b>{" "}
                        {o.text}
                        {o.reason_note && <div>Note: {o.reason_note}</div>}
                      </div>
                    ))}
                    {licensed && l.status === "active" && (outdated(l) || similar(l)) && (
                      <Button variant="outline" size="sm" className="mt-2" onClick={() => save(l, {}).then(() => toast("Kept")).catch((x) => toast(errMsg(x), true))}>
                        Keep it
                      </Button>
                    )}
                  </TableCell>
                  <TableCell className="align-top">
                    {/* The width goes on the select: a table squeezes a cell's own width when a long learning needs the room. */}
                    <NativeSelect
                      className="w-28"
                      aria-label="Status"
                      value={l.status}
                      disabled={!licensed}
                      onChange={(e) => setStatusOf(l, e.target.value as Learning["status"])}
                    >
                      <option value="active">Active</option>
                      <option value="pending">Waiting</option>
                      <option value="disabled">Disabled</option>
                    </NativeSelect>
                    {l.status === "disabled" && (
                      <div className="mt-1 max-w-44 text-xs whitespace-normal">
                        <div>{l.reason ? reasonLabel[l.reason] : <span className="text-muted-foreground">No reason given</span>}</div>
                        {l.reason_note && <div className="break-words text-muted-foreground">{l.reason_note}</div>}
                      </div>
                    )}
                  </TableCell>
                  <TableCell className="align-top text-muted-foreground">
                    <div>{(sourceLabel[l.source] || l.source) + (l.source_author ? " · " + l.source_author : "") + (l.source_role ? " (" + l.source_role + ")" : "")}</div>
                    {l.source_url && (
                      <a className="inline-flex items-center gap-1 text-xs hover:text-foreground hover:underline" href={l.source_url} target="_blank" rel="noopener noreferrer">
                        open PR <ExternalLink className="size-3" />
                      </a>
                    )}
                    <Sub>{ago(l.updated_at)}</Sub>
                  </TableCell>
                  <TableCell className="pr-4 text-right align-top">
                    {licensed ? (
                      <Button variant="ghost" size="sm" onClick={() => setEditing(l.id)}>
                        Edit
                      </Button>
                    ) : (
                      <Button variant="ghost" size="sm" className="text-destructive hover:text-destructive" onClick={() => remove(l)}>
                        Delete
                      </Button>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Panel>

      <Note>
        Learnings are team decisions from review discussions. When someone replies to one of the bot's comments, the bot reacts 👀, asks the model whether the reply states a rule for future reviews, and if so saves it here (✅ on GitLab, 🎉 on GitHub). <code>@bot remember &lt;rule&gt;</code> saves one directly. Each starts scoped to its repository; widen <b>Applies to</b> to a group or the whole host so one standard covers many repositories. Matching active learnings go with every review: the reviewer follows them and the verifier drops findings they rule out. An active learning <b>may be outdated</b> when the merge request it came from is merged or closed after you last saved it, or when its path matches no file any more; <b>Keep it</b> clears that. Nothing is disabled for it on its own, except a learning limited to one merge request once that is merged.
      </Note>

      <SidePanel open={!!edited} onClose={() => setEditing(null)} title="Edit learning" description={edited ? `${edited.platform} · ${edited.host}` : undefined}>
        {edited && (
          <Editor
            key={edited.id}
            l={edited}
            onCancel={() => setEditing(null)}
            onDelete={() => remove(edited)}
            onSave={(p) =>
              save(edited, p)
                .then(() => {
                  setEditing(null);
                  toast("Saved");
                })
                .catch((x) => toast(errMsg(x), true))
            }
          />
        )}
      </SidePanel>

      <Dialog open={!!disabling} onOpenChange={(o) => !o && setDisabling(null)}>
        {disabling && (
          <DisableDialog
            key={disabling.id}
            l={disabling}
            onCancel={() => setDisabling(null)}
            onDisable={(reason, reason_note) =>
              save(disabling, { status: "disabled", reason, reason_note })
                .then(() => {
                  toast(disabling.status === "pending" ? "Learning rejected" : "Learning disabled");
                  setDisabling(null);
                })
                .catch((x) => toast(errMsg(x), true))
            }
          />
        )}
      </Dialog>

      <Dialog open={adding} onOpenChange={setAdding}>
        <DialogContent className="sm:max-w-xl">
          <DialogHeader>
            <DialogTitle>Add learning</DialogTitle>
            <DialogDescription>A rule future reviews should follow.</DialogDescription>
          </DialogHeader>
          <FormGrid className="lg:grid-cols-2">
            <CodeHostField hosts={codeHosts} value={form.platform ? form : null} onChange={(t) => setForm({ ...form, ...t })} />
            <Field label="Applies to">
              <Input placeholder="empty = whole host · group · group/repo" value={form.scope} onChange={(e) => setForm({ ...form, scope: e.target.value })} />
            </Field>
            <Field label="Only files matching">
              <Input placeholder="optional glob, e.g. api/legacy/**" value={form.path} onChange={(e) => setForm({ ...form, path: e.target.value })} />
            </Field>
          </FormGrid>
          <Field label="Learning">
            <Textarea rows={4} maxLength={600} placeholder="e.g. Account numbers are compared without leading zeros on purpose." value={form.text} onChange={(e) => setForm({ ...form, text: e.target.value })} />
          </Field>
          <DialogFooter>
            <Button variant="outline" onClick={() => setAdding(false)}>
              Cancel
            </Button>
            <Button onClick={add} disabled={!form.platform}>
              Add learning
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  );
}
