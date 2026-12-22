# GitLab setup

Works with gitlab.com and self-managed GitLab (15.7+ recommended; older versions fall back to the `/changes` API).

## 1. Bot identity and token

Create a dedicated user (for example `codereview`) or a **project/group access token** with the `api` scope and the *Developer* role. The bot comments as this identity, and the server ignores that identity's own notes.

## 2. Webhook

In the console, open **Code hosts**, then **Manage webhooks** on the GitLab host, and click **Add webhook**. Name it after where you'll set it up (for example the group). The console generates:

- a URL of its own, `https://<your-host>/webhooks/gitlab/<uuid>`;
- a secret token, shown once.

Then in GitLab, Project (or group, or Admin → System hooks) → Settings → Webhooks → **Add new webhook**:

| Field | Value |
|---|---|
| URL | the webhook's URL from the console |
| Secret token | the secret from the console |
| Triggers | **Merge request events** · **Comments** · **Issues events** (optional, to [label issues](admin.md#issue-labels)) |
| SSL verification | enabled |

Add one webhook in the console for each hook you set up in GitLab (a system hook, each group hook).

To check a hook, click **Check a test delivery** on its card in the console, then **Test** on the hook in GitLab: the card says whether the delivery arrived and, if it was rejected, why. Each card also shows its latest delivery and the last 24 hours' accepted and rejected counts, with a link to its deliveries on the **Webhooks** page.

**A system hook alone is not enough.** GitLab system hooks send merge request events but never comments, so `@bot` commands and learnings from replies need a group or project webhook with **Comments**. A system hook plus group hooks is fine: the console drops the duplicate merge request event. When a host receives deliveries but no comment events, the Code hosts page and Setup say so. Each has its own URL and secret, so one can be given a new secret, disabled or deleted without touching the others. The URL alone picks the host, and only that webhook's secret verifies it.

**Signing tokens (GitLab 19.0+, recommended).** After saving the hook, GitLab shows its signing token (`whsec_…`). Paste it into the webhook in the console. Signed deliveries are then checked by signature, and unsigned ones are rejected: the older secret token no longer works on its own, so someone who has it (from an old hook or a screenshot) can't send events without a signature. While some hooks still send unsigned events, set the webhook's **Unsigned deliveries with the secret token** to **Accept too**; deliveries accepted that way show as "secret token, not signed" on the Webhooks page. Each webhook shows what it accepts. If the host's **Unsigned deliveries** setting is **Reject everywhere**, every webhook of the host needs its signing token.

Only pushes trigger reviews (`update` events with new commits). Title, label and description edits are ignored.

**Issues events** matter only where **Also label issues** is on. Opened and reopened issues get a label job; edits are ignored. System hooks don't send them, so use a group or project webhook. GitLab sends confidential issues only with its separate **Confidential issues events** trigger; with it on, their title and description go to the model like any other issue's.

**No shared URL.** The shared `https://<your-host>/webhooks/gitlab` URL was removed in 0.12: every hook needs a webhook of its own in the console, and the URL tells the console which GitLab host the delivery is for (headers such as `X-Gitlab-Instance` and the payload are never used to choose). A hook still on the shared URL gets `404 Not Found`.

## 3. Add the host

In the console, **Code hosts** → **Add host** → GitLab: the instance URL (`https://gitlab.example.com`) and the token from step 1. **Test** checks the token. Add one host per instance; each has its own token, webhooks and, optionally, its own bot name (the mention handle, `@codereview review`) and reviewer username.

## 4. One token per group (optional, licensed)

A single bot token with access to every group means a leaked token exposes them all. Instead, give each group its own **group access token** and add it under **Code hosts** → **Group tokens** on the host:

1. In GitLab, on the group: **Settings → Access tokens → Add new token**, role **Developer**, scope **api**, and an expiry date. GitLab creates a bot user for it (for example `group_42_bot_7f3a`).
2. In the console, **Group tokens** → add a credential: the group path (`acme/platform`, subgroups included, or a pattern such as `acme/svc-*`), the token, and a mention name. The mention name matters: people type `@review-bot review` more easily than `@group_42_bot_7f3a review`. Leave it empty to use the host's bot name.
3. Click **Test**. The console reads the token's user and its expiry (warned about two weeks ahead, like the host token).

For each repository the most specific enabled credential is used: for its reviews, comments, approvals, reactions and `@bot` commands, the same way Rules resolve. **Repositories** shows the credential a repository uses. The host's own token covers repositories no credential covers, and it is optional: remove it (edit the host) to review only the groups that have a credential; other repositories' reviews then fail with a message naming the group. Comments from any of the host's bot users count as the bot's, so they never answer each other.

Credentials are part of the licensed console (feature `hosts`). Webhooks are unchanged: a group webhook (or a system hook) delivers events, and the console picks the token by the repository.

## Replacing a token

When a save brings a new token (a host's or a credential's), the console checks it with GitLab before it replaces the working one:

- A token GitLab rejects (wrong paste, revoked, expired), or one without the **api** scope, is not saved: the form stays open with the error and reviews keep using the current token.
- If GitLab can't be reached from the console, it says so and offers **Save anyway** (for a host set up before the network allows it).
- It asks for a confirmation when the new token belongs to **another user** than the last successful check (mentions, reviewer requests and approvals follow the token's user), or **ends earlier** than the current one, or within 14 days.
- After a good save it shows what changed, for example "connected as @review-bot; the token now ends 16 Mar 2027, 00:00 UTC (was 22 Dec 2026, 00:00 UTC)".

To replace a token that is about to expire:

1. Create a **new** token in GitLab (same user or group, role and **api** scope) and copy it.
2. Paste it into the host (or the credential) and save.
3. Check one review: trigger it with `@<bot> review` on a merge request, and see it in **Reviews**.
4. Only then revoke the old token in GitLab.

Don't use GitLab's **Rotate** button for this: it ends the old token at once, before the new one is in the console, so reviews fail until it is saved.

## Renewing the token automatically

Instead of replacing it by hand, the console can renew a GitLab token itself. Edit the host (or a credential) and tick **Renew the token automatically** (off by default):

- **Days before the end date** (default 14): when the renewal starts. The console checks every hour.
- **New token lasts (days)**: the new token's lifetime. Empty: as long as the current token lasted (from its creation to its end date), or 90 days when GitLab doesn't say. The console always sends an explicit end date (GitLab would otherwise make it one week). If the date is past the instance's maximum token lifetime, GitLab refuses it and the console shows GitLab's message: set a shorter lifetime.

**Renew now**, on the host's row and on each credential, does the same at once, also after a suspected leak.

How a renewal runs, because GitLab revokes the old token the moment it issues the new one:

1. New reviews (and other jobs) that use the token wait, on every replica; reviews already running finish first (at most the job timeout).
2. The console calls `POST /api/v4/personal_access_tokens/self/rotate` with the end date, saves the new token encrypted, and writes an audit entry (`host.token.renew` or `credential.token.renew`, with the old and new end dates, never the token). The waiting reviews then run with the new token.
3. Only one replica renews a given token at a time.
4. Short jobs that don't hold up a renewal (`remember`, finding outcomes) and the lookups made while a webhook is answered (a comment author's role, a discussion's first note) can still meet the old token just as it is revoked. A 401 then is tried again with the new token, so nothing is lost.

**Use the token only in the console.** A renewal revokes the old token at once, and only the console learns the new one. Anything else that uses the same token, such as a `GITLAB_TOKEN` CI/CD variable for the code-review-bot CLI (see below) or a script, gets 401 from the first renewal on. Give those their own token.

The token must be able to rotate itself: a personal, group or project access token with the **api** or **self_rotate** scope, on GitLab 16.10 or later. The host editor says so when the token's scopes can't do it. Hosts that come from the config file (read-only) can't be renewed: the console couldn't write the new token back.

When a renewal fails:

- If GitLab refused (a date past the maximum lifetime, a missing scope) or couldn't be reached, the old token still works: the Code hosts page and the expiry banner show the reason, the daily log warning names it, and the console tries again an hour later.
- If GitLab may have rotated the token but the console has no new one saved (GitLab answered with an error after the request went out, or the database could not store the new token after several tries), the old token no longer works. The host shows **Renewal failed: replace the token**, the banner turns red, and the console never rotates that token again: GitLab's reuse detection would revoke the whole token family if a revoked token were rotated. Create a new token in GitLab and paste it into the host; that clears it.

## CI instead of a server

The free [code-review-bot](https://github.com/divmora/code-review-bot) CLI can run in GitLab CI instead: see its `examples/gitlab-ci.yml`. `CI_JOB_TOKEN` cannot write MR notes, so provide `GITLAB_TOKEN` as a masked CI/CD variable.
