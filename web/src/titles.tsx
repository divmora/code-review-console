import { Heading } from "lucide-react";
import { parsePatterns } from "./labels";
import type { Overrides, Title } from "./types";
import { Field, FormGrid, NativeSelect, Sub, Tri } from "./ui";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";

// Pull request title settings (issue #266): the title override's fields and
// auto_title_instructions, which the CLI keeps next to it.

export type TitleForm = { mode: string; branches: string; pattern: string; fromBranch: boolean | null; instructions: string };

export const titleForm = (st: Overrides): TitleForm => ({
  mode: st.title?.mode ?? "",
  branches: (st.title?.base_branches ?? []).join("\n"),
  pattern: st.title?.ticket_pattern ?? "",
  fromBranch: st.title?.ticket_from_branch ?? null,
  instructions: st.auto_title_instructions ?? "",
});

export function titleOf(f: TitleForm): Pick<Overrides, "title" | "auto_title_instructions"> {
  const t: Title = {};
  if (f.mode) t.mode = f.mode as Title["mode"];
  const branches = parsePatterns(f.branches);
  if (branches.length) t.base_branches = branches;
  if (f.pattern.trim()) t.ticket_pattern = f.pattern.trim();
  if (f.fromBranch !== null) t.ticket_from_branch = f.fromBranch;
  return {
    ...(Object.keys(t).length ? { title: t } : {}),
    ...(f.instructions.trim() ? { auto_title_instructions: f.instructions.trim() } : {}),
  };
}

export function titleChip(st: Overrides): string | null {
  if (st.title?.mode) return "titles " + st.title.mode;
  return st.title || st.auto_title_instructions ? "title settings" : null;
}

export function TitleFields({ value, onChange }: { value: TitleForm; onChange: (f: TitleForm) => void }) {
  const set = (k: Exclude<keyof TitleForm, "fromBranch">) => (v: string) => onChange({ ...value, [k]: v });
  return (
    <div className="grid gap-3 rounded-md border p-3">
      <div>
        <h3 className="flex items-center gap-1.5 text-xs font-semibold tracking-wide text-muted-foreground uppercase">
          <Heading className="size-3.5" /> Titles
        </h3>
        <Sub>These settings need code-review-bot 0.28.0 or later.</Sub>
      </div>
      <FormGrid className="lg:grid-cols-2">
        <Field
          label="Merge request titles"
          hint={<Sub>Suggest shows a better title in the walkthrough when the current one is inaccurate. Apply also replaces a title that says nothing, such as <code>fix</code> or only a ticket key, at most once per merge request.</Sub>}
        >
          <NativeSelect value={value.mode} onChange={(e) => set("mode")(e.target.value)}>
            <option value="">Inherit (repository config, Suggest by default)</option>
            <option value="off">Off</option>
            <option value="suggest">Suggest</option>
            <option value="apply">Apply</option>
          </NativeSelect>
        </Field>
        <Field label="Ticket key from the branch" hint={<Sub>When the title has no ticket key, take it from the source branch's name.</Sub>}>
          <Tri value={value.fromBranch} onChange={(v) => onChange({ ...value, fromBranch: v })} on="On" off="Off" inherit="Inherit (off by default)" />
        </Field>
        <Field
          label="Target branches"
          hint={<Sub>One pattern per line. <code>!staging</code> leaves a branch out, <code>**</code> is every branch. On other branches the bot changes a title only when its author puts the bot's name in it, for example <code>@codereview</code>. Empty: inherit (all by default).</Sub>}
        >
          <Textarea rows={3} placeholder="!staging" value={value.branches} onChange={(e) => set("branches")(e.target.value)} />
        </Field>
        <Field
          label="Ticket keys to keep"
          hint={<Sub>A regular expression for the keys a new title keeps from the current one. <code>none</code> keeps none. Add <code>(?i)</code> for lower-case keys. Empty: inherit (keys like <code>ABC-123</code> by default).</Sub>}
        >
          <Input className="font-mono text-xs" spellCheck={false} maxLength={500} placeholder="[A-Z][A-Z0-9]+-\d+" value={value.pattern} onChange={(e) => set("pattern")(e.target.value)} />
        </Field>
      </FormGrid>
      <Field label="Title instructions" hint={<Sub>How to write a title. They replace the repository's own title instructions.</Sub>}>
        <Textarea rows={2} maxLength={4000} placeholder="For example: start with the service's name, at most 60 characters" value={value.instructions} onChange={(e) => set("instructions")(e.target.value)} />
      </Field>
    </div>
  );
}
