# Deploying the console

Each release publishes:

| Artifact | Where | Contains |
|---|---|---|
| Container image | `ghcr.io/divmora/code-review-console:X.Y.Z` (linux/amd64, linux/arm64) | the console, the admin UI, and the pinned `codereview` CLI for the local executor |
| Helm chart | `oci://ghcr.io/divmora/charts/code-review-console`, version `X.Y.Z` | the console Deployment, the RBAC for review Jobs, Secrets, optional Ingress, review pod NetworkPolicy and quota; see [Helm](#helm) |
| Binaries | the GitHub release (Linux and macOS; amd64, arm64). There is no Windows build: use the container image there | the console only; install the CLI from [code-review-bot](https://github.com/divmora/code-review-bot/releases) |

All include every feature; a license key turns the paid ones on (see [License](#license)).

The admin UI is built into the binary: there is nothing else to serve.

## CLI compatibility

The console runs the `codereview` CLI for every review, so the two must agree on the
`CODEREVIEW_OVERRIDES` keys and commands. Each console release states the oldest CLI it supports
(`MinCLIVersion` in `internal/config/cli.go`):

| Console | code-review-bot CLI |
|---|---|
| 0.2.0 and later | v0.4.0 or later |

- **Approving merge requests** (Settings → Approve merge requests) needs v0.5.0 or later: older CLIs
  don't know `--approve`, and reviews fail while it is on. v0.5.0 also anchors scores to the
  previous review, so they don't swing between runs.
- **Labels** (a review setting) need v0.8.0 or later. **Flow
  diagrams** (a review setting, and `@bot diagram`) need v0.7.0 or later. Older CLIs reject these
  settings, so the admin panel refuses them while the Executor runs an older release, and the console
  sends them only when they're set.
- **v0.9.0 changed how the approval rule is passed.** It reads
  the rule and the `@bot` command footer from its config file (`review.approve`, `review.commands`)
  and no longer has `--approve-block`, `--approve-min-score`, `--approve-withdraw` or `--commands`.
  The console handles both: it writes those keys into each job's config for v0.9.0 or later and passes
  the flags to older releases. It learns the release from the Executor's image tag, or by running the
  local binary's `codereview version` once, on its first job. An image with no tag or a bare digest counts as
  current, so pin a release tag when the Executor runs anything older than v0.9.0.
- **v0.29.0, which the console image bundles,** says when a reply to the bot is a rule for its own merge request only
  ("that code comes from another ticket"). The console then limits the learning to that merge request and disables it when
  that is merged. With an older release on the Executor, an admin limits it under **Learnings → Edit**. No new settings.
- **v0.28.1** notices when an earlier finding was fixed by a change near its
  reported lines instead of on them, so it no longer holds back the approval. This takes one or two more model calls in
  a review that has such findings. It needs the verification pass, and with **The verifier may drop** limited to minor
  findings it covers only those. A review's details show what each check found. No new settings.
- **v0.28.0** adds the title settings (**Titles** in the review settings, and
  `title` in the repository defaults).
  The admin panel refuses them while the Executor runs an older release, which would reject the keys.
- **v0.27.4** no longer asks in a follow-up review whether a file was committed when
  the same merge request adds it and an earlier review read it. No new settings.
- **v0.27.3** does a full review after a force-push or rebase on GitHub, where an
  incremental one could miss files. It also recognises a major library upgrade when the old and new version are in
  different files (a deleted `bower_components/` copy and a new `package.json` entry); a review's details name the file
  the old version was in. No new settings.
- **v0.27.2** notices when the code host lists only a part of a very large merge request's files. On GitLab it finds the
  missing files itself. While any are still missing it doesn't approve, whatever the path filters say, and the review's
  note and details say that the list is incomplete. GitHub lists at most 3000 files. No new settings.
- **v0.27.1** reads `.codereview.yaml` and the guideline files from the target
  branch's current head, so a change merged there applies to merge requests that are already open, from their next
  review. Before, they kept the settings of the commit they started from. A review's details name the commit. No new
  settings.
- **v0.27.0** can approve merge requests that remove an unused library. It adds two settings, which the admin panel
  refuses while the Executor runs an older release:
  - Settings → Approve merge requests → **Deleted files the bot doesn't read** (`review.approve.unused_deletions`,
    off by default): a deleted image, minified, generated or vendored file no longer blocks approval when nothing
    left in the repository names it. The search needs the [checkout](#checkout-for-cross-file-context) and cross-file
    context on; without them such a file still blocks. It misses names put together at run time and uses in other
    repositories. Deleted lockfiles always block.
  - Settings → Review engine → **Deleted code per review** (`review.deletion_batches`, 3 by default): how much deleted
    code one review reads, in model calls. A larger deletion is read in parts, over the next reviews, and isn't
    approved until all of it is read.
- **v0.26.0** reviews a merge request with more files than the limit (Settings →
  Review engine → **Files per review, at most**) in parts: the riskiest files first, the rest in the next reviews. It
  isn't approved until all are reviewed. Before, such a merge request wasn't reviewed at all. On GitLab it also reviews
  files whose diff the API leaves out because they are too big. When a merge request raises a library to a new major
  version, it also looks for calls the new version breaks (needs the [checkout](#checkout-for-cross-file-context)). Score
  labels are removed when a new commit couldn't be reviewed. No new settings.
- **v0.25.0** works better with Claude models on Bedrock: it sends the reasoning
  effort in Claude's own format, asks for the answer as a JSON schema, and passes a refused request to the next
  fallback model. An answer it can't read is asked for once more, with any model. It adds a setting:
  Models → **Service tier** (`service_tier`: `default`, `priority`, `flex` or `reserved`, Bedrock). `flex` costs
  less and answers slower. A model without the tier runs on the default one, at its normal price; Claude
  Sonnet 5.6 and Haiku 5.5 have no Flex tier. The admin panel refuses the setting while the Executor runs an older
  release.
- **v0.24.0** looks up the constants a finding depends on, and the code that reads a
  saved status when a finding says that something goes wrong later. A finding that the code contradicts is dropped, and one
  that can't be settled becomes a question. This needs the [checkout](#checkout-for-cross-file-context). No new settings.
- **v0.23.0** checks what still uses the functions a change removes: it names a
  caller that was missed, and doesn't report one as undefined when every call was removed too. It also drops a
  finding that rests on code that doesn't exist. Both need the [checkout](#checkout-for-cross-file-context). No new
  settings.
- **v0.22.0** drops a finding about a problem in a file that nothing in the
  repository uses, such as an old bundle. This needs the [checkout](#checkout-for-cross-file-context). No new
  settings.
- **v0.21.0** checks replies to its earlier comments against the code: on the next
  review, a finding that a reply shows to be wrong is dropped, except a major or critical security one. A reply
  alone starts no review. It also counts a finding as fixed when the duplicate code it was on is deleted. No new
  settings.
- **v0.20.0** no longer lowers a review's scores for a problem that was there
  before the change. Such a problem is still posted, with a note, and still blocks an approval. It also checks
  again the findings its verification skipped. No new settings.
- **v0.19.0** reads the merge request's commit messages, so it no longer
  asks about what a commit explains, and posts fewer questions. It also points out places that a change
  leaves on the old way, which works best with the [checkout](#checkout-for-cross-file-context). No new
  settings.
- **v0.18.0** looks for code that still uses functions a major library
  upgrade removes. It needs the [checkout](#checkout-for-cross-file-context), makes one more model call
  when a change contains such an upgrade, and is off when `review.cross_file.enabled` is `false`. The
  walkthrough also says why a review didn't approve.
- **v0.17.0** reviews deleted files and changes that only remove lines,
  so it can approve or block them. It finds what still uses the removed code in the
  [checkout](#checkout-for-cross-file-context); without one it can miss that a deleted file is still
  in use. A deletion too large to read in full still blocks approval. A finding left open by an earlier
  review now blocks approval after pushes that don't touch its code; resolving its thread doesn't clear it.
- **v0.16.2** draws flow diagrams without quote marks around names,
  keeps whole steps instead of cutting them at 60 characters, and lists `@bot diagram` in the
  walkthrough's commands.
- **v0.16.0** lets `codereview labels` take a pull request URL, which
  **Try on a merge request** in the label settings runs. The admin panel refuses it while the Executor runs
  an older release.
- **v0.15.0** adds the label settings **Never use** (`labels.deny`) and
  **Labels that go together** (`labels.require`). The admin panel refuses both while the Executor runs an
  older release, which would reject the keys. **Also label issues** needs it too: it runs
  `codereview labels ISSUE_URL`, with no checkout. It also doesn't approve a merge request that was merged or
  closed during its review.
- **v0.14.0** adds settings that cut model cost (code-review-bot issue #86):
  - Settings → Review engine → **Prompt layout** (`review.prompt_layout`: `auto`, `shared` or
    `per_step`). `shared` puts the pull request and its diff first in the review and verification
    prompts, so a model that caches prompts reads them back instead of writing them again; `auto`
    (the CLI's default) does that for models that cache prompts.
  - Models → **Reasoning effort** (`reasoning_effort`: `none`, `low`, `medium`, `high`, `xhigh` or
    `max`). Kimi K3/K3.1 on Bedrock reason at `max` unless told otherwise; `low` kept the review eval's
    recall and precision and cut its cost by 56%.
  - Models → **Prompt cache points** (`prompt_cache`: `off`, `system` or `auto`, Bedrock) and
    **Extra request fields** (`request_fields`: Bedrock `additionalModelRequestFields`, or the top
    level of an OpenAI-compatible request).
  - a review's details show the prompt layout used and the prompt-cache tokens read and written per
    model call.

  The admin panel refuses these settings while the Executor runs an older release.
- **v0.13.0** re-reads the merge request's head just before
  posting. When a newer commit landed during the review it posts nothing and sets the reviewed
  commit's status to canceled; Reviews shows the run as superseded (skipped), its details keep the
  findings, and Impact doesn't count them. When the push lands after the comments went out, the
  approval is left for the newer commit's review (approval superseded). No settings change.
- **v0.12.1** checks findings that say something is missing
  against the rest of the merge request: when another changed file adds it, the finding is posted as
  a question instead, and a review's details say how many were. No settings change.
- **v0.12.0** reports each review's profile (chill, balanced or
  assertive), so Impact can show acceptance by profile, and tags Bitbucket comments with the commit
  they were posted on, so finding outcomes there can tell whether the lines changed. Finding outcomes
  themselves are read by the console from the code host and work with any release.
- **v0.11.0** reports each finding's verifier verdict and a link
  to its discussion on the merge request. A review's details show both when you open a finding;
  reviews by older releases link to the merge request instead.
- **v0.10.0 adds:**
  - a security score check before approving: Settings → Approve merge requests → **Lowest security score
    to approve** (`review.approve.min_security_score`, 50 by default, 0 turns it off). The console
    writes it for v0.10.0 or later only. Approvals on a review with a security score below 50 now wait,
    even when no finding blocks them; set it to 0 to keep the old behaviour.
  - scores tied to the findings behind them: a review's details say what each score rests on
    (`score_basis`) and count its new findings by severity (`severity_mix`).
  - retries of answers cut off at the model's output limit, up to a model profile's `max_tokens_cap`
    (Models → **Output tokens on retry**). A review's details list the cut-off answers (`truncated`)
    and every model call with its stop reason (`llm_calls`).
  - cross-file context (`review.cross_file`, Settings → Review engine): call sites and definitions from
    other files, found with `git grep` in a checkout of the pull request. Review jobs fetch the pull
    request's head commit first; see [Checkout for cross-file context](#checkout-for-cross-file-context).

  The admin panel refuses `max_tokens_cap` and cross-file settings while the Executor runs an older release.
- **v0.6.1 or later is recommended.** 0.6.0 brought security fixes (see the
  code-review-bot advisories):
  - no GitLab quick actions or mentions in what the bot posts;
  - only the bot's own, or signed, comments are read back as its state, using a key the console passes each job;
  - tokens go only to their configured host;
  - an approval is withdrawn when a new commit can't be judged, and files the review skipped hold approval back.

  It also changes scoring: only fixed findings raise scores, and summaries say what was fixed and dismissed.
  0.6.1 fixes 0.6.0 refusing jobs when a host's API URL and PR links use different names, such as an internal URL
  or GitHub Enterprise Cloud's `api.<name>.ghe.com`. The console tells it the PR host; avoid 0.6.0 in those setups.

- The container image already contains a supported CLI.
- With the `kubernetes` executor, use v0.4.1 or later: from then on the CLI writes its logs to the
  same stream as the result, so they can't end up inside it (the console also repairs results
  from older CLIs).
- With the `docker` or `kubernetes` executor, `executor.*.image` is the CLI image. A release tag
  older than the minimum is rejected when the config loads.
- Always run `code-review-console check-config` after an upgrade (add `--config console.yaml` if you use a file). It asks
  the CLI the executor actually runs to validate the config, and fails if that CLI is too old.
  It uses what reviews use: the executor settings (version, resources, scheduling) and model
  profiles saved in the admin panel, so it needs `database.url`. It only reads the database: no
  migrations, nothing written.

## License

Without a key the console runs the **free core**: reviews for one host per platform, the local
executor, repository on/off, `@bot` commands, 30 days of history, the dashboard and admin sign-in
by email. Paid features need a Divmora license key (a `DIV1.…` token, or the armored
`-----BEGIN DIVMORA LICENSE KEY-----` block) for product `code-review-console`. The README lists
the features.

**Manage the key under License in the admin panel**: paste it to install or replace it, or remove it.
It is stored in the database and audited without the key itself, and applies at once, with no
restart. That includes the docker and kubernetes executors: without the `executors` feature the
console still starts, shows "reviews are paused" in the panel and on **Setup**, and refuses review
jobs with a clear error until the key is added.

Two other sources exist:

- `CODEREVIEW_CONSOLE_LICENSE`: an **override**, for example when nobody can sign in. While it is
  set, it wins over the panel, and the panel shows the key as managed by the variable.
- `license.file` (**deprecated**): when the database has no key yet, a valid key from the file is
  copied into it on start, and from then on the panel manages it. Afterwards the file is ignored,
  and the console logs a warning until you remove `license.file`.

Keys are verified offline against Divmora's public key; nothing is sent anywhere.

**Expiry warnings.** From 14 days before the license or a code host token expires, every admin page
shows a banner with the date and what stops, the matching Setup step turns amber, and the server
logs a warning once a day. A host's token expiry is read from the code host when the host is saved
or tested, a minute after start and then daily: GitLab reports it for personal, group and project
access tokens (`/api/v4/personal_access_tokens/self`), GitHub for fine-grained and expiring tokens.
GitHub Apps mint their own short-lived tokens, and Bitbucket doesn't report an expiry. The Code hosts
page shows each token's expiry. GitLab tokens can also renew themselves before their end date
(**Renew the token automatically** on the host or credential, issue #214): see
[GitLab: renewing the token automatically](gitlab.md#renewing-the-token-automatically). A failed
renewal adds its reason to the banner and the daily log warning.

When a license expires, paid features keep working for its grace period (14 days unless
the license says otherwise), with a banner in the admin panel. After that the console goes back
to the free core. It never stops reviewing, and settings for paid features are kept for when the
license is renewed.

## Environment

The console needs no config file. Its startup settings are environment variables, listed by
`code-review-console env` and in [examples/console.env](../examples/console.env); each one wins over
the same key in an optional config file.

| Variable | Config file key | |
|---|---|---|
| `CODEREVIEW_CONSOLE_ADDR` | `server.addr` | listen address, default `:8080` |
| `CODEREVIEW_CONSOLE_TRUSTED_PROXIES` | `server.trusted_proxies` | the load balancer's or ingress controller's own IPs, comma-separated; see [Client addresses](#client-addresses) |
| `CODEREVIEW_CONSOLE_TRUSTED_PROXY_HOPS` | `server.trusted_proxy_hops` | instead: how many proxies are in front (usually `1`) |
| `CODEREVIEW_CONSOLE_BASE_URL` | `admin.base_url` | public URL (sign-in redirect, webhook URLs) |
| `CODEREVIEW_CONSOLE_ADMIN_ENABLED` | `admin.enabled` | default true once an OIDC issuer is set |
| `CODEREVIEW_CONSOLE_SESSION_TTL` | `admin.session_ttl` | default `12h` |
| `CODEREVIEW_CONSOLE_COOKIE_SECRET` | `admin.cookie_secret` | 32+ random characters, for several replicas |
| `CODEREVIEW_CONSOLE_HSTS` | `admin.hsts.enabled` | default `true`: send `Strict-Transport-Security` when `base_url` is https; see [HTTPS](#https) |
| `CODEREVIEW_CONSOLE_HSTS_MAX_AGE` | `admin.hsts.max_age` | default `8760h` (a year) |
| `CODEREVIEW_CONSOLE_HSTS_INCLUDE_SUBDOMAINS` | `admin.hsts.include_subdomains` | default `false` |
| `CODEREVIEW_CONSOLE_OIDC_ISSUER`, `_OIDC_CLIENT_ID`, `_OIDC_CLIENT_SECRET` | `admin.oidc.*` | [admin.md](admin.md) |
| `CODEREVIEW_CONSOLE_OIDC_SCOPES`, `_OIDC_ALLOWED_EMAILS`, `_OIDC_ALLOWED_DOMAINS`, `_OIDC_ALLOWED_GROUPS` | `admin.oidc.*` | comma-separated; the allowed ones are admins |
| `CODEREVIEW_CONSOLE_OIDC_OPERATOR_EMAILS`, `_OIDC_OPERATOR_GROUPS`, `_OIDC_VIEWER_EMAILS`, `_OIDC_VIEWER_GROUPS` | `admin.oidc.*` | operators and read-only viewers ([roles](admin.md#roles)); license: `sso_rules` |
| `CODEREVIEW_CONSOLE_OIDC_GROUPS_CLAIM` | `admin.oidc.groups_claim` | default `groups` |
| `CODEREVIEW_CONSOLE_OIDC_ALLOWED_SUBJECTS`, `_OIDC_OPERATOR_SUBJECTS`, `_OIDC_VIEWER_SUBJECTS` | `admin.oidc.*_subjects` | match `subject_claim`; operators and viewers need `sso_rules` |
| `CODEREVIEW_CONSOLE_OIDC_SUBJECT_CLAIM` | `admin.oidc.subject_claim` | default `sub`; Entra ID: `oid` |
| `CODEREVIEW_CONSOLE_OIDC_REQUIRE_EMAIL_VERIFIED` | `admin.oidc.require_email_verified` | default `true`: email and domain rules need `email_verified: true` |
| `CODEREVIEW_CONSOLE_EXECUTOR` | `executor.type` | `local` (default), `docker` or `kubernetes` |
| `CODEREVIEW_CONSOLE_IMAGE` | `executor.docker.image`, `executor.kubernetes.image` | review image; its tag is used until a version is saved on the Executor page |
| `CODEREVIEW_CONSOLE_CLI_BINARY`, `_DOCKER_BINARY`, `_DOCKER_NETWORK` | `executor.local.binary`, `executor.docker.*` | |
| `CODEREVIEW_CONSOLE_KUBE_NAMESPACE`, `_KUBE_SERVICE_ACCOUNT`, `_KUBE_AUTOMOUNT_TOKEN`, `_KUBECONFIG` | `executor.kubernetes.*` | see [Kubernetes](#kubernetes) |
| `CODEREVIEW_CONSOLE_CONFIG` | | path of an optional config file |

Variables starting with `CODEREVIEW_` can't be passed to review jobs, so the OIDC client secret and
the other startup secrets stay in the console.

Secrets and credentials:

| Variable | Needed for |
|---|---|
| `DATABASE_URL` | **Required.** PostgreSQL 13+ (`database.url`): code hosts, models, settings, the license, history and learnings live there. Migrations run at startup under an advisory lock, so several replicas can start together. Replicas share webhook replay protection through it: a delivery is processed once, whichever replica receives it. |
| `CODEREVIEW_CONSOLE_LICENSE` | The Divmora license key (see [License](#license)) |
| `CODEREVIEW_CONSOLE_SECRET_KEY` | **Required.** 32 bytes as base64 or hex (`openssl rand -base64 32`), or a passphrase of 32+ characters. Host tokens and webhook secrets are encrypted with it, and each review job gets a key derived from it per code host (`CODEREVIEW_STATE_KEY`), which the CLI (0.6 or later) uses to sign what it posts, so its earlier comments still count after a host's token changes to another user. Changing this key only means older comments are no longer recognised as signed. **Keep it safe:** if it is lost, the stored tokens cannot be read and must be entered again. |
| `CODEREVIEW_CONSOLE_REGISTRY_USERNAME`, `CODEREVIEW_CONSOLE_REGISTRY_PASSWORD` | Optional: read-only credentials for a private image registry, so the **Executor** page can list the versions in your repository and pin them to their digests (public ones such as ghcr.io need none). Without them, or offline, you type the version. Amazon ECR's 12-hour passwords aren't refreshed, so type the version there. |
| Provider keys (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `AWS_*`, ...) | Forwarded to each review job; add other names under **Settings → Bot and review jobs** (the console's own secrets can't be added) |

`GET /healthz` returns `{"status":"ok"}` for probes. It no longer shows the version or the queue to
anyone who can reach the console: admins see both in the panel, and monitoring reads them from
[`/metrics`](#prometheus-metrics) (`codereview_build_info`, `codereview_queue_pending`,
`codereview_queue_running`).

## Docker Compose

```bash
cp examples/console.env .env      # set CODEREVIEW_CONSOLE_SECRET_KEY and the OIDC settings
docker compose up -d
docker compose exec console code-review-console check-config
```

Then sign in to the admin panel and follow **Setup**: add a code host, a model profile and the
license there.

To run a published image instead of building, replace `build: .` with
`image: ghcr.io/divmora/code-review-console:X.Y.Z` in `docker-compose.yml`.

## Kubernetes

Run the console as a Deployment with the `kubernetes` executor, so each review is its own Job.
The [Helm chart](#helm) sets all of this up; the rest of this section explains what it creates,
for installs without Helm and for tuning.

### Helm

Each release publishes a chart with the same version as the console, and its image tag defaults to
that version. You need PostgreSQL 13+ (a managed database such as RDS or Cloud SQL is best), an
OIDC client for admin sign-in, and an ingress controller or load balancer for webhooks.

```bash
kubectl create namespace code-review
helm show values oci://ghcr.io/divmora/charts/code-review-console --version X.Y.Z > values.yaml
# edit values.yaml, then:
helm install code-review oci://ghcr.io/divmora/charts/code-review-console \
  --version X.Y.Z --namespace code-review -f values.yaml
helm test code-review --namespace code-review      # runs check-config
```

A minimal `values.yaml`:

```yaml
console:
  baseUrl: https://review.example.com
  trustedProxyHops: 1                # behind one ingress controller
oidc:
  issuer: https://accounts.google.com
  allowedEmails: [admin@example.com]
secret:
  databaseUrl: postgres://console:change-me@db.example.com:5432/console?sslmode=require
  secretKey: ""                      # openssl rand -base64 32; keep a copy
  oidcClientId: ""
  oidcClientSecret: ""
  extra:
    ANTHROPIC_API_KEY: ""            # a model profile names its variable (api_key_env)
ingress:
  enabled: true
  className: nginx
  tls: [{ secretName: code-review-tls, hosts: [review.example.com] }]
```

Register `https://review.example.com/admin/callback` as the OIDC redirect URI. Then sign in and
follow **Setup**: code hosts, model profiles, settings, the Executor page and the license are
managed in the admin panel, not in values. The `kubernetes` executor needs a license with the
`executors` feature; until one is added under License, the panel says reviews are paused. Set
`console.executor: local` to run reviews inside the console pod with the free core instead.

What the chart does, and the values for it ([full list](../deploy/helm/code-review-console/README.md),
checked by `values.schema.json`):

- **Secrets.** By default the chart creates a Secret from `secret.*`, and every key in it becomes an
  environment variable of the console. To keep secrets out of values, create your own Secret
  (External Secrets, Sealed Secrets, Vault…) with the variable names as keys (`DATABASE_URL`,
  `CODEREVIEW_CONSOLE_SECRET_KEY`, `CODEREVIEW_CONSOLE_OIDC_CLIENT_ID`,
  `CODEREVIEW_CONSOLE_OIDC_CLIENT_SECRET`, model keys…) and set `secret.existingSecret`. Without
  `secret.secretKey` or a database the install fails with a message instead of starting a console
  that can't work.
- **Review Jobs** run in the release namespace, or in `reviewJobs.namespace` (it must exist). The chart
  creates the Role below there and binds it to the console's service account. Review pods get no
  service account token; `reviewJobs.serviceAccount` creates one for a cloud identity (IRSA, Workload
  Identity). `reviewJobs.image` is the bot image, used until a version is saved on the Executor page.
- **Review pods' network and quota.** `reviewJobs.networkPolicy.enabled` adds the
  [NetworkPolicy below](#review-pods-network-access) (add a private GitLab or LLM gateway under
  `extraEgress`), and `reviewJobs.resourceQuota` a quota sized as in
  [Sizing the namespace quota](#sizing-the-namespace-quota).
- **Several replicas** need `secret.cookieSecret`. The console pod runs as a non-root user with a
  read-only root filesystem and `/healthz` probes; a startup probe gives migrations time after an
  upgrade.
- **A trial database.** `postgresql.enabled: true` runs a single PostgreSQL pod with a volume and a
  generated password (kept on upgrades and on uninstall) and points `DATABASE_URL` at it. It has no
  backups or failover: use your own database in production. To move off it, `pg_dump` it into the new
  database, set `secret.databaseUrl` and turn it off.
- `helm test` runs `code-review-console check-config` with the console's settings: it asks the review
  CLI (in a Job, with the `kubernetes` executor) to validate the config. Run it after every upgrade.

Upgrade with `helm upgrade code-review oci://ghcr.io/divmora/charts/code-review-console --version
X.Y.Z -n code-review -f values.yaml` after reading the release notes and [Upgrading](#upgrading).

### Without Helm

The console's service account needs only these permissions, in the namespace where the jobs run:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: { name: code-review-console, namespace: code-review }
rules:
  - apiGroups: ["batch"]
    resources: ["jobs"]
    verbs: ["create", "get", "delete"]
  - apiGroups: [""]
    resources: ["secrets"]
    verbs: ["create", "patch", "delete"]
  - apiGroups: [""]
    resources: ["pods"]
    verbs: ["list"]
  - apiGroups: [""]
    resources: ["pods/log"]
    verbs: ["get"]
  - apiGroups: [""]               # optional, see below
    resources: ["events"]
    verbs: ["list"]
```

Configure the Deployment with environment variables, for example:

```yaml
env:
  - { name: CODEREVIEW_CONSOLE_EXECUTOR, value: kubernetes }
  - { name: CODEREVIEW_CONSOLE_IMAGE, value: ghcr.io/divmora/code-review-bot:0.29.0 }
  - { name: CODEREVIEW_CONSOLE_KUBE_NAMESPACE, value: code-review }
  - { name: CODEREVIEW_CONSOLE_BASE_URL, value: https://review.example.com }
  - { name: CODEREVIEW_CONSOLE_OIDC_ISSUER, value: https://idp.example.com }
envFrom:
  - secretRef: { name: code-review-console }   # DATABASE_URL, CODEREVIEW_CONSOLE_SECRET_KEY,
                                               # CODEREVIEW_CONSOLE_OIDC_CLIENT_ID/_SECRET, model keys
```

Bind the Role to the console's service account with a RoleBinding. `patch` on secrets lets the console
make each job's Secret owned by its Job, so Kubernetes deletes the Secret with the Job even if the
console stops mid-review. Without it the console logs a warning and the Secret, which holds the job's
tokens and provider keys, can be left behind. `list` on events is optional: with it, a review pod that
Kubernetes refuses to create (a ResourceQuota, a LimitRange, an admission webhook) is noticed at once,
with the reason; without it, the review waits for its deadline.

### When a review can't start

A review whose Job or pod Kubernetes refuses for a reason that usually passes goes back to the queue
and is tried again, instead of failing: a full ResourceQuota (`exceeded quota`), an API server that
answers 429 or 5xx or doesn't answer, and an image pull that fails for a reason other than a missing
image or tag (a registry outage or rate limit). It waits 30 seconds, then twice as long each time up
to 5 minutes, and fails after 9 tries (about half an hour) with the last error. Nothing was posted on
the merge request at that point, because the review CLI never ran; a review that already started is
retried only when its [node or pod is taken away](#when-a-reviews-node-goes-away). While it waits, the
status dashboard's **Pending** list shows why, for example
`waiting: namespace quota full, try 2 of 9`, a review that ran after a retry says so on **Reviews**
(`ran on try 3 (namespace quota full)`), and `codereview_job_retries_total` counts the retries. A
push to the same merge request joins the waiting review. A missing image, an RBAC refusal, a
LimitRange or an admission webhook's refusal still fail the review at once.

### When a review's node goes away

A review that is stopped from outside, not by its own error, also goes back to the queue, with the same
waits and the same limit of 9 tries: its node was shut down, reclaimed (a spot interruption) or lost, or
its pod was evicted by a drain, by a pod with a higher priority or because the node ran short of memory
or disk. The console sees this on the review's pod, or from a pod or node that no longer exists or
can't be reached. The next try is a complete run and uses tokens again; findings already posted are
recognized and not posted twice. Until it starts, the commit status can say that the review failed. No
failure comment is posted while a try is left. After the last one the review fails with, for example,
`the node running the review was shut down`; the console's log has the details. A review that runs past
its deadline or its own memory or storage limits still fails at once.

Where the API server can never reach the nodes' kubelets, so that no pod log can be read, a failing
review looks like one whose node is gone and is tried again too.

### When a running review's status can't be read

While a review runs, the console asks the Kubernetes API for its Job's status every 2 seconds. If the API
server doesn't answer (a restart, an upgrade, a 429 or 5xx), the review runs on and the console keeps
asking. It stops the review and records it as failed only after 5 minutes without an answer, or at the
job's deadline if that comes first. A Job that no longer exists, or a Role that doesn't allow the read,
fails the review at once.

### When a review's result can't be read

The console reads a finished review's result from its pod's log. If the node doesn't answer, it tries
again for about 45 seconds, as long as the pod exists. If the result still can't be read, the review is
not run again: when the bot's summary on the merge request covers the reviewed commit, the review is
recorded as done with the note `posted for <commit>, but its result could not be read`, without its
findings, scores, tokens and approval. Otherwise it is recorded as failed.

### Sizing the namespace quota

A ResourceQuota on the jobs' namespace keeps a burst of reviews from taking over the cluster. Size it
from **Reviews at once** (Settings, Queue; `server.workers` in old config files), the number of console
replicas and the Executor page's job TTL, or reviews wait for the quota instead of a worker:

- `count/jobs.batch`: finished Jobs count until their TTL removes them, so allow the running ones,
  workers × replicas, plus the reviews that finish within one TTL (10 minutes by default). A
  shorter TTL, such as 2 minutes, needs less.
- `pods`: workers × replicas. Finished pods don't count.
- `requests.cpu`, `requests.memory`, `requests.ephemeral-storage` and the matching `limits.*`:
  workers × replicas × the Executor page's CPU, memory and disk (requests equal limits).
- `count/secrets` or `secrets`: workers × replicas for the jobs' Secrets (deleted when a review
  ends), plus the namespace's own Secrets.

For example, 4 workers on 2 replicas with the default 1 CPU, 1Gi memory, 2Gi disk and a 10 minute
TTL, at up to 30 reviews in 10 minutes:

```yaml
apiVersion: v1
kind: ResourceQuota
metadata: { name: code-review, namespace: code-review }
spec:
  hard:
    pods: "8"
    count/jobs.batch: "40"        # 8 running + 30 finished within the TTL, with room to spare
    requests.cpu: "8"
    limits.cpu: "8"
    requests.memory: 8Gi
    limits.memory: 8Gi
    requests.ephemeral-storage: 16Gi
    limits.ephemeral-storage: 16Gi
```

If the console shares the namespace, add its own pod and resources.

Leave `CODEREVIEW_CONSOLE_KUBECONFIG` (`executor.kubernetes.kubeconfig`) empty to use the in-cluster
config. Set `CODEREVIEW_CONSOLE_KUBE_SERVICE_ACCOUNT` (`executor.kubernetes.service_account`) only when review jobs need a cloud identity (for example IRSA,
EKS Pod Identity or GKE Workload Identity for Bedrock or Vertex). These don't need the Kubernetes API
token, so review pods never get one by default, with or without a service account. Set
`CODEREVIEW_CONSOLE_KUBE_AUTOMOUNT_TOKEN=true` only if your setup really needs the API
token in review pods. Review pods run untrusted PR content, so keep RBAC bound to that service account
to a minimum.

### Settings in the admin panel

The **Executor** page manages the image version (a tag, a digest, or both as `0.6.1@sha256:…`;
the repository stays in the config file), CPU and memory (1 CPU and 1Gi to start), and for
Kubernetes the disk (ephemeral storage, 2Gi by default) and /tmp size (1Gi by default), the job TTL,
node selector, tolerations, affinity, priority class, pod labels and annotations, and the CA bundle
below. Until a version is saved there, reviews use the image tag in the config file. The version is
picked from the release tags found in the image repository (your own registry or mirror works: the
console lists its tags with the registry API), or typed. A change applies to the next review without
a restart.

A version saved as a tag alone is **pinned to its digest**: the console asks the registry which image
the tag points to and saves `0.6.1@sha256:…`, so docker and Kubernetes pull exactly that image even if
the tag is re-pushed later, and the audit log records the digest. If the tag later points to another
image, the Executor page says so; reviews keep running the saved image until you choose **Pin the new
image**. When the registry can't be reached, the tag is saved unpinned and the page says why; save
again later to pin it. Typing a digest (or `tag@digest`) yourself keeps it as typed.

The executor type, binaries, the Docker network, `kubeconfig`, `namespace`, `service_account` and
`automount_service_account_token` stay in the config file only: they decide what review jobs, which
carry the code host tokens and model keys, can reach.

### Where review pods run

The **Executor** page's scheduling fields are copied into each review Job's pod template: node
selector, tolerations, affinity, priority class, pod labels and annotations. Tolerations and
affinity are JSON with the Kubernetes field names, for example this affinity:

```json
{"nodeAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": {"nodeSelectorTerms": [
  {"matchExpressions": [{"key": "kubernetes.io/arch", "operator": "In", "values": ["amd64"]}]}]}}}
```

An unknown field is refused when you save, so a typo doesn't silently drop a rule. The priority
class must exist.
`pod_labels` are merged with the console's own labels, which win on conflict because the console
finds review pods by them. With Karpenter, `karpenter.sh/do-not-disrupt: "true"` keeps
consolidation from evicting a review mid-run. It doesn't stop a spot interruption: the cloud provider
takes the node back about two minutes after its warning. Such a review
[runs again](#when-a-reviews-node-goes-away); to avoid the lost time and tokens, keep review pods on
on-demand nodes with this **node selector** (Karpenter):

```
karpenter.sh/capacity-type=on-demand
```

On EKS managed node groups the label is `eks.amazonaws.com/capacityType=ON_DEMAND`. On GKE, where only
spot nodes have a label, use this **affinity**:

```json
{"nodeAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": {"nodeSelectorTerms": [
  {"matchExpressions": [{"key": "cloud.google.com/gke-spot", "operator": "DoesNotExist"}]}]}}}
```

### Private CA certificates

When a self-managed GitLab or GitHub Enterprise, an LLM gateway or a TLS-inspecting proxy uses a
certificate from a private CA, put the CA certificates (PEM) in a ConfigMap in the jobs'
namespace and name it under **CA bundle** on the Executor page (the key defaults to `ca.crt`). CA
certificates aren't secret, so the Executor page takes a ConfigMap. A Secret can only be the one the
config file names (`executor.kubernetes.ca_bundle.secret`, with its key): review pods process untrusted
code, and the namespace usually also holds the console's own Secret, which must never be mounted into
them. A Secret saved on the Executor page before 0.14.1 that isn't the config file's is no longer
mounted, and the console logs a warning at start. Create the ConfigMap like this:

```bash
kubectl -n code-review create configmap corporate-ca --from-file=ca.crt=corporate-ca.pem
```

The key is mounted read-only at `/etc/codereview/ca/ca.crt`, and `SSL_CERT_DIR` points at that
directory. These certificates are trusted **in addition to** the image's public CAs, so the bundle
only needs your own CAs. No extra RBAC is needed: the kubelet mounts the volume, not the console.

Point the Deployment's liveness and readiness probes at `GET /healthz` on the server port.

### Checkout for cross-file context

Before a review, every executor fetches the pull request's head and base commits (code-review-bot
0.10.0 or later, unless Settings → Review engine turns cross-file context off), so the CLI can look up
call sites and definitions in other files with `git grep`, and (0.27.3 or later) read what the pull
request deletes, such as the old copy of an upgraded library:

- **what**: `git fetch --depth 1` of the PR's head ref (`refs/pull/<n>/head` on GitHub,
  `refs/merge-requests/<n>/head` on GitLab, both also for PRs from forks; the source branch on
  Bitbucket, so a Bitbucket PR from a fork has no checkout), then of the base commit by its SHA. The
  code host sends only what the head doesn't have, so the base usually adds little. Only git objects are
  written, no files: nothing in the pull request (a `codereview.yaml`, hooks) takes effect.
- **how**: over HTTPS to the repository's web host (`github.com` or your GitHub Enterprise host, your
  GitLab instance URL, `bitbucket.org`) with the job's own code host token, sent as an Authorization
  header to that host only (no redirects). Proxy (`HTTPS_PROXY`, `NO_PROXY`) and CA settings
  (`SSL_CERT_FILE`, the Kubernetes CA bundle) and a GitLab host's skip TLS verification apply.
- **where**: the local executor in a temporary directory (removed after the job), Docker in the
  container's `/tmp/src`, Kubernetes in a `checkout` init container (same image, resources and
  hardening, given only the checkout's variables, not the model keys) into the pod's `/tmp/src`.
- **limits**, for both commits together: it stops after 2 minutes, or once it takes more than 256 MiB
  with the local and Docker executors, 512 MiB on Kubernetes (at most half of `tmp_size_limit`, so the
  pod is not evicted; raise it for large repositories). The local executor keeps a checkout per running review in the console's
  `/tmp`: size that for the queue's workers (the Helm chart's `tmpSizeLimit`). Docker's `/tmp` is a
  tmpfs, so a checkout counts towards the container's memory limit.

A fetch that fails or stops never fails the review. Without the head commit it runs without a checkout,
and its details say "no git checkout in the working directory". Without only the base commit it runs with
the head, and may miss a major library upgrade whose old version isn't in the diff. The local
executor logs why; with Docker it is in the job's logs (`checkout: ...` lines); on Kubernetes in the `checkout` container's log (kept until
the Job's TTL).

### Review pods' network access

Review pods hold the code host token (in the job's Secret) and the model credentials, and they read
untrusted input: diffs, files and comments from any merge request in an enabled repository. The CLI
has no tool that fetches URLs, but limiting what the pods can reach narrows the impact of any future
bug in it, a dependency or a provider SDK. Most clusters let pods reach everything by default.

A review pod needs, over HTTPS (443):

- the **code host API** (`gitlab.com` or your GitLab, `api.github.com` or your GitHub Enterprise,
  `api.bitbucket.org`);
- the **code host's git server** for the [checkout](#checkout-for-cross-file-context) (`github.com`
  or your GitHub Enterprise host, your GitLab, `bitbucket.org`);
- the **model endpoint**: Bedrock (`bedrock-runtime.<region>.amazonaws.com`), Anthropic, OpenAI,
  Gemini, your LLM gateway…;
- for IRSA or Workload Identity, the token exchange (`sts.<region>.amazonaws.com`,
  `sts.googleapis.com`);

plus **DNS**. It does **not** need the Kubernetes API (it gets no API token), the cloud metadata
endpoint (`169.254.169.254`), other services in the cluster or the internal network, or the image
registry (the kubelet pulls the image, not the pod). EKS Pod Identity is the exception: its agent
listens on `169.254.170.23:80`, so allow that address if you use it.

Every review pod carries the label `codereview/role: review` (the console never does), for a policy
to select. A standard `NetworkPolicy` can't match host names, so this one allows HTTPS to public
addresses only and blocks the metadata endpoint and private ranges:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: { name: codereview-review-pods, namespace: code-review }
spec:
  podSelector:
    matchLabels: { codereview/role: review }
  policyTypes: [Ingress, Egress]
  ingress: []                      # nothing connects to a review pod
  egress:
    - to:                          # DNS
        - namespaceSelector: {}
          podSelector: { matchLabels: { k8s-app: kube-dns } }
      ports: [{ port: 53, protocol: UDP }, { port: 53, protocol: TCP }]
    - to:                          # HTTPS to public addresses
        - ipBlock:
            cidr: 0.0.0.0/0
            except: [10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, 169.254.0.0/16]
      ports: [{ port: 443, protocol: TCP }]
    # A self-managed GitLab or an LLM gateway on a private address: allow it alone, e.g.
    # - to: [{ ipBlock: { cidr: 10.20.30.40/32 } }]
    #   ports: [{ port: 443, protocol: TCP }]
    # EKS Pod Identity:
    # - to: [{ ipBlock: { cidr: 169.254.170.23/32 } }]
    #   ports: [{ port: 80, protocol: TCP }]
```

The policy only takes effect with a network plugin that enforces it (Calico, Cilium, the AWS VPC CNI
with network policies turned on, GKE Dataplane V2…). With Cilium you can allow the exact host names
instead of all public addresses:

```yaml
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: { name: codereview-review-pods, namespace: code-review }
spec:
  endpointSelector:
    matchLabels: { codereview/role: review }
  ingress: []
  egress:
    - toEndpoints:
        - matchLabels: { "k8s:io.kubernetes.pod.namespace": kube-system, k8s-app: kube-dns }
      toPorts:
        - ports: [{ port: "53", protocol: ANY }]
          rules: { dns: [{ matchPattern: "*" }] }
    - toFQDNs:
        - matchName: gitlab.example.com   # API and git; on GitHub both api.github.com and github.com
        - matchName: bedrock-runtime.us-east-1.amazonaws.com
        - matchName: sts.us-east-1.amazonaws.com
      toPorts:
        - ports: [{ port: "443", protocol: TCP }]
```

Calico Enterprise and Calico Cloud have the same with `destination.domains` in a `NetworkPolicy`.

With the **Docker** executor, run review containers on a network of their own
(`CODEREVIEW_CONSOLE_DOCKER_NETWORK`) and limit it with the host's firewall the same way. On EC2, set
the instance's metadata hop limit to 1 so containers can't reach `169.254.169.254`.

## Config file and admin panel

Outside the panel are only what the console needs to start, and the limits a panel admin must not
change: the database, admin sign-in, the listen address, and the executor (type, image repository,
Kubernetes namespace, service account, token automount, kubeconfig, Docker network). Set them as
[environment variables](#environment) or, if you prefer, in a config file
([examples/console.yaml](../examples/console.yaml)).

Everything else is managed in the admin panel and stored in the database: code hosts and webhooks,
model profiles and the default model, the repository settings, retention and status page, the
executor's version, resources and scheduling, the license, and under **Settings → Queue**, **Review
engine** and **Bot and review jobs**: how many reviews run at once, the queue size, the review
timeout, the wait after a push, the codereview CLI's review settings (passes, verification, batch
size, repository defaults…), whether repositories may pick a model, the default bot name, extra
environment variables for review jobs, and who can open the status dashboard (see below). These apply without
a restart; another replica picks them up within 30 seconds. Code hosts and webhooks (added, changed,
rotated or deleted in the panel or with `console hosts import`) apply on every replica within 5
seconds, and a delivery to a webhook URL a replica doesn't know yet makes it check the database
first, so a webhook created a moment ago works on its first delivery.

**Upgrading from an older config file.** These keys used to be in the file: `github`, `gitlab`,
`bitbucket`, `models`, `model`, `fallback`, `repos`, `license`, `server.review_retention`,
`server.webhook_retention`, `server.workers`, `queue_size`, `job_timeout`, `debounce`,
`server.dashboard`, `review`, `allow_repo_model`, `bot_name`, `executor.env`, and the executor's
resources, TTL, scheduling, pod metadata and `ca_bundle`; also the `GITHUB_TOKEN`, `GITLAB_TOKEN`,
`CODEREVIEW_MODEL` and similar variables. On start, each one is copied into the database while the
database has no value for it yet, and ignored after that. The log lists the ones still present
(`these config file keys are managed in the admin panel now`): remove them once the panel shows
your setup. Model profiles with a literal `api_key` or with `headers` can't be stored in the panel:
put the key in an environment variable and add the profile under **Models** with that name as its
key variable. A `review:` key the panel doesn't know is reported in the log and not copied. A future
release stops reading these keys.

## Status dashboard

Dashboards are managed on the **Dashboards** page of the admin panel. Each has its own title, link,
access, token and repositories, and shows its repositories' running, waiting and recent reviews
(repository, merge or pull request, errors, token use, scores) plus, with a database, its scores and
totals. Hiding repository names hides the scores and per-repository lists too.

The **default** dashboard is the one consoles had before there were several: `/dashboard`,
`/api/status` and `/admin/dashboard`, the sidebar's *Status dashboard* link, with every repository.
It can be turned off but not deleted.

To share a `token` dashboard, open its **Token** on the Dashboards page, choose how long it works
(7, 30 or 90 days, a year, or never) and copy the link: only a SHA-256 hash of the token is stored
(never in the audit log), so it can't be shown again. An expired link tells its viewer to ask an admin
for a new one; replacing the token stops the old link at once. When a dashboard is public, consider
hiding repository names: new `public` and `token` dashboards start with them hidden.

### Several dashboards

Since dashboards (issue #155), the dashboard above is the **default** dashboard: `/dashboard`,
`/api/status` and `/admin/dashboard` keep working, with the same title, access, token and expiry.
More dashboards (license feature `metrics`) each have their own title, access, token and
repositories, attached one by one or by a group pattern (new repositories in the group join on their
own). Each shows only its repositories, filtered on the server: other repositories never appear,
not even as counts, and the queue shows only as "N waiting overall" (not on a public dashboard).

| Access | Who | Where |
|---|---|---|
| `admins` | signed-in admins | `/admin/dashboards/<slug>` |
| `signed_in` | anyone signed in (viewer, operator, admin) | `/admin/dashboards/<slug>` |
| `token` | admins, and anyone with this dashboard's token | `/dashboards/<slug>?token=…`; JSON at `/api/dashboards/<slug>/status` |
| `public` | everyone | `/dashboards/<slug>` |

With a database, each dashboard also shows its repositories' **scores and totals**: reviews, comments
and findings by severity for the last 7 and 30 days with the average scores, a 30-day trend of the
daily average scores, each repository's latest scores, and the five lowest-scoring merge requests
reviewed in the last 30 days. They come from the database's rollups (the same on every replica) and
refresh every minute. A dashboard that hides repository names keeps the totals and the trend and
leaves out the per-repository lists.

A token opens only its own dashboard. New `public` and `token` dashboards hide repository names
until an admin shows them. On upgrade, the old "signed-in admins only" setting becomes `signed_in`,
because it let in every signed-in role; set the default dashboard to `admins` to keep viewers and
operators out. The admin API is `/admin/api/dashboards` (list, create, change, delete,
`/{id}/token` to rotate). On **Repositories**, each repository lists the dashboards that pick it out,
and selected repositories can be added to a dashboard at once (**Add to dashboard…**).

## HTTPS

Serve the console over HTTPS, usually by terminating TLS at the load balancer or ingress. When
`base_url` starts with `https://`, every response carries
`Strict-Transport-Security: max-age=31536000`, so browsers that have visited once keep to HTTPS
for a year, even if someone later follows an `http://` link or a network tries to downgrade the
connection. Browsers ignore the header on plain-HTTP responses, so the redirect from HTTP to
HTTPS belongs to the load balancer.

- `admin.hsts.max_age` (`CODEREVIEW_CONSOLE_HSTS_MAX_AGE`) changes how long, default `8760h`.
- `admin.hsts.include_subdomains: true` extends it to every subdomain of the console's host. Set it
  only when they all serve HTTPS.
- `admin.hsts.enabled: false` (`CODEREVIEW_CONSOLE_HSTS=false`) stops sending it. Browsers remember
  the last value they saw, so to move the console back to HTTP, send a short `max_age` (such as
  `1s`) for a while first.

## Client addresses

Sign-ins, denied sign-ins, sign-outs and every audited change record the client's IP address and
browser (user agent); **Settings → Signed-in admins** shows each session's address, browser and last
activity; and the **Webhooks** page shows where each delivery, rejected ones included, came from.

Behind a load balancer or ingress, the connection comes from the proxy, so the console has to read
the client from `X-Forwarded-For`, a header anyone can send. Tell it which part to believe, in one
of two ways:

- **Hop count (recommended):** `CODEREVIEW_CONSOLE_TRUSTED_PROXY_HOPS=1` (`server.trusted_proxy_hops`)
  when exactly one proxy is in front, such as an AWS ALB, a Google or Azure load balancer, or one
  ingress controller. The console takes the address that proxy appended, which the client can't
  forge, and it keeps working when the proxy's addresses change. Use `2` for two proxies in a row
  (for example a CDN in front of the load balancer). A request that reaches the console without going
  through the proxies is recorded with its own address.
- **Trusted addresses:** `CODEREVIEW_CONSOLE_TRUSTED_PROXIES` (`server.trusted_proxies`) set to the
  proxies' own IP addresses. The console takes the right-most `X-Forwarded-For` address that isn't
  one of them.

> **List only the proxies' own addresses, never a range that clients connect from.** Any client
> that connects from a trusted address can choose the IP the console records in the audit log,
> sessions and webhook history. Ranges such as `10.0.0.0/8`, a pod network, or the load balancer's
> whole subnets usually include clients too: people on a VPN or zero-trust connector that SNATs into
> the network (Cloudflare WARP with `cloudflared`, Tailscale subnet routers, AWS Client VPN), bastions
> and other workloads. The console warns at startup when a trusted range is wider than /16 (IPv4) or
> /48 (IPv6). When the proxy's addresses aren't fixed, use the hop count.

Finding the addresses:

- **AWS ALB (target type ip):** its network interfaces,
  ```bash
  aws ec2 describe-network-interfaces --filters Name=description,Values='ELB app/<lb-name>/*' \
    --query 'NetworkInterfaces[].PrivateIpAddress' --output text
  ```
  They change when the ALB scales, so the hop count suits an ALB better.
- **ingress-nginx and similar controllers:** the controller pods' addresses (they change on
  restarts too), or the hop count.

Without either setting, the header is ignored and the connection's address is recorded, which behind
a proxy is the proxy itself.

## Prometheus metrics

`/metrics` serves the console's metrics in the Prometheus text format, which Prometheus,
VictoriaMetrics, Grafana Agent or Alloy, the OpenTelemetry collector and Datadog can scrape. It is off
until you choose who can read it under **Settings → Prometheus metrics**: scrapers with a bearer
token (generated there, stored hashed, shown once) or anyone who can reach the console. The page
gives a ready-made scrape config:

```yaml
- job_name: code-review-console
  scheme: https
  metrics_path: /metrics
  static_configs:
    - targets: ["review.example.com"]
  authorization:
    credentials: <the metrics token>
```

| Metric | Type | Labels |
|---|---|---|
| `codereview_build_info` | gauge | `version` |
| `codereview_start_time_seconds` | gauge | |
| `codereview_queue_pending`, `codereview_queue_running`, `codereview_queue_capacity`, `codereview_workers` | gauge | |
| `codereview_jobs_total` | counter | `kind` (review, full_review, answer, help), `state` (done, skipped, failed) |
| `codereview_job_retries_total` | counter | `kind`, `reason` (namespace quota full, Kubernetes API busy, Kubernetes API unavailable, image pull failing, node shut down, pod evicted) |
| `codereview_job_duration_seconds` | histogram | `kind` |
| `codereview_model_tokens_total` | counter | `direction` (input, output) |
| `codereview_review_comments_total` | counter | |
| `codereview_webhooks_total` | counter | `platform`, `outcome` (queued, ignored, duplicate, rejected, error) |
| `codereview_license_state` | gauge | `state` (none, active, grace, expired, invalid) |
| `codereview_license_expiry_timestamp_seconds` | gauge | |
| `codereview_host_token_expiry_timestamp_seconds` | gauge | `platform`, `host`, `credential` (a credential's pattern; empty for the host's own token) |
| `codereview_review_score` | gauge | `kind` (quality, security, maintainability), `platform`, `host`, `repo` |

Counters and the queue are per replica (Prometheus adds them up), and their labels never carry
repository names. `codereview_review_score` is each repository's latest review score, read from the
database (the same on every replica, refreshed at most once a minute), one series per repository and
kind. While the status dashboard hides repository names, it has only the `kind` label instead: the
average of the repositories' latest scores. For example, to alert when a repository's latest
security score drops below 50: `codereview_review_score{kind="security"} < 50`.
For example, to alert two weeks before a code host token expires:

```yaml
- alert: CodeReviewHostTokenExpiring
  expr: codereview_host_token_expiry_timestamp_seconds - time() < 14 * 86400
```

## Moving code hosts

Code hosts and their webhooks are managed in the admin panel.

To keep hosts in Git, move them to another install, or change them when nobody can sign in, use the
`hosts` commands. They need `database.url` and `CODEREVIEW_CONSOLE_SECRET_KEY`, like `serve`:

```bash
console hosts export > hosts.yaml                  # secrets left out
console hosts export --with-secrets -o hosts.yaml  # full copy, clear text: keep it out of Git
console hosts import --dry-run -f hosts.yaml       # show what would change
console hosts import -f hosts.yaml
```

```yaml
hosts:
  - platform: gitlab
    base_url: https://gitlab.example.com
    name: Our GitLab
    token: ${GITLAB_TOKEN}            # ${VAR} is read from the environment
    settings: { bot_name: codereview }
    webhooks:
      - id: 0b6c2f9e-5b1d-4c2a-9f0e-1d2c3b4a5f60   # keep the id to keep the URL
        name: platform group
        secret: ${GITLAB_HOOK_PLATFORM}
      - name: web group                # no id or secret: both are generated, the secret printed once
    credentials:                       # group tokens, matched by pattern (licensed)
      - pattern: acme/platform
        name: Platform team
        token: ${GITLAB_TOKEN_PLATFORM}
        settings: { bot_name: review-bot }
```

Import creates or updates hosts (matched by platform and URL), webhooks (matched by id) and
credentials (matched by pattern), and never deletes. An absent secret keeps the stored value. The whole file is checked before anything is
written, and unknown fields are rejected. Imports are audited as `cli: hosts import`. A running console
applies the import within 5 seconds, without a restart (versions before 0.12 need a restart).

## Upgrading

1. Read the release notes for a new minimum CLI version.
2. Update the image or binary (with Helm: `helm upgrade` to the chart of the new version). For `docker` or `kubernetes` executors, change the CLI version on the
   **Executor** page.
3. Run `check-config`.
4. Restart. Database migrations apply automatically. On SIGTERM the console stops taking work and
   gives running reviews up to 2 minutes to finish; give the container at least that long
   (Kubernetes `terminationGracePeriodSeconds: 150`, the chart's default). Reviews, answers and help replies
   that are still waiting (including pushes inside the wait-after-push window) are saved in the
   database and queued again when the console is back, with the wait they had left. A review that
   was running when the console stopped isn't run again on its own (it could post its comments
   twice): it shows on **Reviews** as interrupted, with **Re-run**. With several replicas, a replica
   that stops hands its waiting jobs to another (at once on a clean shutdown, within 90 seconds if it
   was killed), and each job runs once. Learnings saved from replies (`@bot remember`, replies to the
   bot) are not kept across a restart: ask again.

**Upgrading to 0.12: the shared webhook URLs are gone.** `/webhooks/github`, `/webhooks/gitlab` and
`/webhooks/bitbucket` no longer exist; a hook still pointing at one gets `404 Not Found` and is not in
the webhook history. Every hook needs a webhook of its own in the console (**Code hosts** → **Manage
webhooks** → **Add webhook**), with its own URL and secret. Before upgrading, check the **Webhooks**
page: deliveries listed as "shared URL" come from hooks to move. On the first start, 0.12 deletes the
webhook secrets and signing tokens that hosts kept for the shared URL (the log says which hosts), and
the config file's `webhook_secret`, `webhook_secrets`, `signing_token` and `signing_tokens` keys, and
`GITHUB_WEBHOOK_SECRET`, `GITLAB_WEBHOOK_SECRET` and `GITLAB_WEBHOOK_SIGNING_TOKEN`, are no longer
read. A hosts file exported from an older version still imports; its host-level webhook secrets are
ignored.
