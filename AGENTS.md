# AGENTS.md — Divmora Code Review Console

Org-wide rules: [divmora/.github AGENTS.md](https://github.com/divmora/.github/blob/main/AGENTS.md).
License: **Elastic License 2.0** (one license for the whole repo). Paid features are protected by
license keys, and ELv2 forbids circumventing them. The engine it drives, `code-review-bot`, is
Apache 2.0; never copy console code into the bot repo.

## Layout

```
cmd/console/          serve, check-config, version
internal/config/      console config: engine keys (models as plain maps, review passed through) +
                      server/db/admin/executor; per-repo Overrides (the CLI's JSON contract)
internal/executor/    runs the codereview CLI: local.go, docker.go, kubernetes.go (one contract)
internal/hosts/       code host registry (GitHub, GitLab, Bitbucket): seeded from the config file,
                      then managed in the admin panel; secrets sealed with internal/secrets
internal/secrets/     AES-256-GCM with CODEREVIEW_CONSOLE_SECRET_KEY (never stored)
internal/settings/    runtime settings: config file seeds the database, admin panel edits
internal/server/      webhooks (GitHub, GitLab, Bitbucket), command parsing, queue + history, jobs.go
                      (targets, per-job config/secrets), status dashboard
internal/admin/       OIDC sign-in (code flow + PKCE + nonce), DB sessions, CSRF, admin JSON API;
                      embeds ui/ (the built admin app; not committed: only ui/.keep is, and a
                      build without it serves a "UI not built" page)
web/                  admin app source: React + TypeScript + Vite. `make web` builds it into
                      internal/admin/ui; the Dockerfile, GoReleaser (before hook) and CI build it
deploy/helm/          Helm chart (version = console version, bumped by release-please; published to
                      oci://ghcr.io/divmora/charts on release tags). Its env mirrors config.EnvVars:
                      a new startup variable gets a value there too. A bot bump also changes
                      values.yaml reviewJobs.image. `make helm-lint` (scripts/helm-check.sh)
internal/store/       PostgreSQL: repos, overrides, jobs + results, sessions, audit, model
                      profiles, settings; migrations under an advisory lock. storetest/ = fake
```

## The executor contract

The console never imports the review engine; it runs the CLI. The only Go import from
code-review-bot is `pkg/vcs` (webhook-side API calls). Per job:
- args from `executor.Args` (no secrets, ever);
- env from `executor.Env`: `CODEREVIEW_CONFIG_YAML` (built by `server.jobConfig`: secrets moved
  to env vars and referenced by name), `CODEREVIEW_OVERRIDES`, tokens, provider keys;
- stdout = JSON result (`executor.ParseOutput`), stderr = logs; Kubernetes uses
  `CODEREVIEW_RESULT_MARKER` because pod logs merge both streams;
- exit code 0 = success.
- reviews run in a fetch of the PR head and base commits (`executor.Checkout`, `checkout.sh`, run by every executor
  first; best effort, never fails the job) for the CLI's cross-file context.
- `console check-config` runs kind `validate` (`codereview config validate --format json`),
  which rejects unknown keys: teach the console a new engine key only after the bot supports it.
Changing this contract means changing the bot's CLI too; keep them in step.

## Invariants

- **Job isolation**: the local executor starts from a clean env (never the console's DB URL,
  OIDC secret or GitHub App key); Docker passes secret values via the client env, not argv;
  Kubernetes Secrets are deleted after the run (owner reference as backstop).
- **Issues are not merge requests** (issue #221): a `store.KindLabels` job's number is an issue's, and
  GitLab numbers the two separately. Give such jobs their own queue key and URL (`issueLabelsKey`,
  `issueURL`), comment with `postIssueComment` (never `Client.PostComment`), and keep them out of
  merge request counts. `Overrides.LabelIssues` is the console's own: `ForCLI` drops it from jobs.
- **A label test posts nothing** (`store.KindLabelTest`, "Try on a merge request"): its task has no `Post`, and
  its picks stay in the job's result, not in `Report.Labels`, so filters and Impact don't count them.
- **One review per PR at a time**; pending jobs for a PR merge (full review wins). A running review
  is stopped only when a push names a newer head than the automatic review it runs for (issue #188:
  `Job.Supersedes`, recorded as skipped); reviews asked for by command or from the admin panel, and
  `Queue.Cancel`, never stop a running one.
- **Retry only what never ran or was stopped from outside** (issues #189, #268): an executor returns
  `executor.TransientError` only when the CLI never started (Job/Secret create refused by a quota or a 429/5xx API server, a pod
  refused by the quota, an image pull that may work later). The queue puts such a job back to wait
  with backoff (`Queue.retry`, saved copy via `WaitQueued`); Run uses `WillRetry` to post nothing
  until the last try. Once the review pod may have run, an error is transient only when the pod was
  stopped from outside (`disrupted.go`: its node went away, or it was evicted), never for the CLI's own
  failure, a deadline or the pod's own limits; its message names no address. One more exception
  (issue #214): jobs that run in-process and are safe to repeat (`remember`, finding outcomes) wrap
  Run in `renewSafe`, which retries a 401 met while their GitLab token was renewed.
- **A failed status read doesn't stop a running review** (issue #263): the Kubernetes executor's `wait` asks
  again until reads have failed for `maxStatusOutage`; only a missing Job or a refused read ends it at once.
- **A lost result is not a failed review** (issue #261): when the CLI exited 0 but its pod's log can't be
  read, the executor returns `executor.LostResultError` (never a `TransientError`), and the review job
  checks the bot's summary (`Server.reviewedHead`) before it records or posts a failure.
- **Allowlist fails closed**: unknown repos are recorded as `inherit`; with no matching rule they
  are not reviewed, and store errors (repos or rules) mean "not reviewed". Precedence lives in
  `store.Resolve` only: repository mode, then the most specific rule, then the default.
- **Admin writes are audited** in the same transaction. Admin overrides win over
  `.codereview.yaml`; admin-chosen models must be configured profiles.
- **Admin auth**: verify ID-token signature, audience, nonce and allow rules; unverified emails
  never match email/domain rules.
- Executor settings in the DB (internal/execsettings) cover only tunables; the image repository,
  namespace, service account, token automount, kubeconfig and env stay config-file-only (a panel
  admin must not be able to choose what code or identity runs with the job's secrets).
- Model profiles stored in the DB never contain API keys (only `api_key_env`). internal/models
  merges them with the config file's (DB wins) and passes each DB profile's api_key_env value
  to jobs; names holding the console's own secrets (CODEREVIEW_CONSOLE_*, host tokens) are refused.
- Learnings are stored and scoped by the console; the CLI only uses them (CODEREVIEW_OVERRIDES)
  and extracts them (`codereview learn`). The console never calls a model itself.
- **"May be outdated" only points at a learning** (issue #273): `internal/learnings` works the flags out from stored facts
  when the page is read. `updated_at` / `updated_by` are an admin's last look, so nothing else may write them: background
  checks (`learncheck.go`) set only the fact columns. The one exception disables a `pr_only` learning when its merge
  request is merged.
- Host secrets are encrypted before the store sees them; APIs and audit entries expose only
  whether a secret is set. A delivery on `/webhooks/<platform>/<uuid>` (a webhook endpoint added in
  the admin panel) is routed by the URL and verified against that endpoint's secrets only (Host.Hook,
  set by Registry.Route); it never trusts headers or the payload to choose. There is no shared
  `/webhooks/<platform>` URL and hosts store no webhook secrets of their own (removed in 0.12).
- The host registry is an in-memory copy. Every write to hosts or webhook_endpoints bumps
  hosts_version (a trigger, migration 18); Registry.Refresh reloads when it moved. The server checks
  every 5 seconds (hostsLoop) and before answering an unknown webhook URL (refreshOnMiss, at most
  once a second), so other replicas' writes and `console hosts import` apply without a restart.
- Webhooks authenticate before parsing: a delivery without an auth header is rejected before its body
  is read (a GitLab token is checked before reading at all), and a rejected delivery's history record
  holds transport facts only (no project, sender or number). Saved rejections are capped per minute.
- Webhook replay protection is shared and durable (store.MarkSeen, table webhook_seen): a signed
  GitLab webhook-id for the signature window, and a hash of every verified body for 7 days (GitHub
  and Bitbucket signatures have no timestamp and their delivery IDs aren't signed). Never dedupe on
  an unsigned header alone. Without a database it falls back to memory.
  A generated endpoint secret is returned once (create or regenerate) and never again.

## Licensing (free core + license keys)

- Paid features are listed in `internal/ee/license` (`license.All`). The license is a Divmora DIV1
  token (github.com/divmora/license-go) for product `code-review-console`, issued by the license
  portal and verified offline against the keys in `internal/ee/license/keys.go`.
- A nil `*license.Manager` is the free core. Gate at one place per feature:
  `settings.Runtime` (learnings, budgets, branch-sync skip, retention), rules dropped before
  `store.Resolve`, `hosts.Registry.Enabled`/`CheckLicense`, admin APIs (`a.require` → 402), the
  executor at startup, SSO rules in `authorize`. The admin panel shows and saves stored values;
  runtime ignores the unlicensed ones, so a renewed license restores them.
- New paid features: add to `license.All`/`Titles`, the README table, the UI (`featureTitles`,
  `useFeature`, `<Locked>`) and the portal's product entry (license-portal `products.json`).
- Tests: `licensetest.Full(t)` for licensed setups; keep a free-core test for every gate.

## Admin UI

React + TypeScript + Vite, styled with **Tailwind CSS v4 and shadcn/ui** (Radix primitives, Lucide
icons), built with Node.js 26 and pnpm (the release `web/package.json` pins in `packageManager`; `web/pnpm-workspace.yaml` allows only esbuild's install script). Change `web/src` and run `make web` to see it in a local build; commit only `web/`
(`internal/admin/ui` is ignored, except `.keep`, which `web/public/.keep` restores on each build).

- `web/src/components/ui/` holds shadcn components (`pnpm dlx shadcn@<pinned> add <name>`). After adding
  one, check its imports: utilities come from `@/lib/utils`. The CLI has written `from "cn"` and
  installed an unrelated npm package by that name.
- Shared pieces live in `web/src/ui.tsx`: `Panel` (table card), `SidePanel` (editors and details),
  `Field`/`FormGrid`, `NativeSelect` and `Tri` (native selects for Inherit/On/Off), `StateBadge`,
  `Locked`/`LockNote` (license), `useConfirm` (confirm dialogs), toasts. Reuse them, not new CSS.
- Theme colours are CSS variables in `web/src/index.css` (`.dark` class, set by
  `public/assets/theme.js`). Use tokens (`text-muted-foreground`, `bg-success-soft`), not hex colours.
- Strict CSP: `script-src 'self'`; `style-src 'self'` plus a per-request nonce. The server
  replaces `__CSP_NONCE__` in `index.html` (`handlePage`), and `main.tsx` passes it to `get-nonce`
  for the `<style>` tag Radix adds to lock scroll under dialogs and sheets. No inline scripts and no
  `style=` attributes in HTML; React's `style` prop and `el.style` are fine. Don't add libraries that
  inject `<style>` tags unless they read the nonce.
- The CSRF token comes from `GET /admin/api/me`. New sections need a route in `web/src/App.tsx` and
  an entry in `adminSections` (handlers.go) so reloads land on them.

## Tests

`make test` (no services), `make test-db` (Postgres), `make test-e2e` (real CLI, local + Docker).
Kubernetes e2e: create a kind cluster with its own kubeconfig, `kind load docker-image`, then run
`TestEndToEnd` with `CRB_E2E_KUBECONFIG`, `CRB_E2E_IMAGE` and `CRB_E2E_HOST` (the kind network
gateway). Never point tests at a real cluster.
