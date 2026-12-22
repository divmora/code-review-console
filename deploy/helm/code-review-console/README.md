# code-review-console Helm chart

Installs the Divmora Code Review Console on Kubernetes. Each review runs as a
Kubernetes Job with the `code-review-bot` image; the chart creates the RBAC the
console needs for that. Full deployment guide: [docs/deploy.md](https://github.com/divmora/code-review-console/blob/main/docs/deploy.md#helm).

The chart is published with every release as an OCI artifact; its version is the
console version.

```bash
helm install code-review oci://ghcr.io/divmora/charts/code-review-console \
  --version 0.16.0 --namespace code-review --create-namespace -f values.yaml
```

## Minimal values

```yaml
console:
  baseUrl: https://review.example.com
oidc:
  issuer: https://accounts.google.com
  allowedEmails: [admin@example.com]
secret:
  databaseUrl: postgres://console:...@db.example.com:5432/console?sslmode=require
  secretKey: "<openssl rand -base64 32>"
  oidcClientId: "..."
  oidcClientSecret: "..."
  extra:
    ANTHROPIC_API_KEY: "..."
ingress:
  enabled: true
  className: nginx
  tls: [{ secretName: code-review-tls, hosts: [review.example.com] }]
```

Then sign in and follow **Setup** in the admin panel: code hosts, model profiles,
settings, the Executor page and the license key are managed there, not in values.

## Values

| Key | Default | |
|---|---|---|
| `image.repository`, `image.tag`, `image.digest` | `ghcr.io/divmora/code-review-console`, appVersion | console image; a digest wins over the tag |
| `replicaCount` | `1` | more than one needs `secret.cookieSecret` |
| `console.baseUrl` | | **required**: public URL (sign-in redirect, webhook URLs) |
| `console.executor` | `kubernetes` | `kubernetes` (a Job per review; license feature `executors`) or `local` (the CLI in the console pod; free core) |
| `console.trustedProxyHops`, `console.trustedProxies` | `0`, `[]` | client addresses behind an ingress (usually `trustedProxyHops: 1`) |
| `console.sessionTTL`, `console.hsts` | | admin session length; `Strict-Transport-Security` (null = on) |
| `console.env` | `{}` | any other startup variable (`code-review-console env`), not secret |
| `oidc.*` | | admin sign-in: `issuer`, `scopes`, `allowedEmails`/`Domains`/`Groups`/`Subjects`, `operator*`, `viewer*`, `groupsClaim`, `subjectClaim`, `requireEmailVerified` |
| `secret.create`, `secret.existingSecret` | `true`, | use your own Secret; its keys are the variable names (`DATABASE_URL`, `CODEREVIEW_CONSOLE_SECRET_KEY`, `CODEREVIEW_CONSOLE_OIDC_CLIENT_ID`, ...) |
| `secret.databaseUrl` | | **required** unless `postgresql.enabled` |
| `secret.secretKey` | | **required**: encrypts code host tokens; keep a copy |
| `secret.oidcClientId`, `secret.oidcClientSecret`, `secret.cookieSecret`, `secret.license`, `secret.registryUsername`/`Password` | | |
| `secret.extra` | `{}` | model API keys and other variables for review jobs, e.g. `ANTHROPIC_API_KEY` |
| `config`, `existingConfigSecret` | | optional `console.yaml` for keys with no variable |
| `serviceAccount.*`, `rbac.create`, `rbac.events` | `true` | the console's account and its Role in the jobs' namespace |
| `reviewJobs.image` | `ghcr.io/divmora/code-review-bot:0.18.0` | review image; the tag applies until a version is saved on the Executor page |
| `reviewJobs.namespace` | release namespace | where Jobs run; must exist |
| `reviewJobs.serviceAccount.*` | off | account for review pods, only for a cloud identity (IRSA, Workload Identity) |
| `reviewJobs.automountServiceAccountToken` | `false` | |
| `reviewJobs.networkPolicy.*` | off | review pods: DNS and HTTPS to public addresses only; `extraEgress` for private hosts |
| `reviewJobs.resourceQuota.*` | off | quota for the jobs' namespace (`hard`) |
| `service.*`, `ingress.*` | ClusterIP :80, off | `ingress.host` defaults to the host of `console.baseUrl` |
| `resources`, `podSecurityContext`, `securityContext`, scheduling, `extraEnv`, `extraVolumes`, probes | | read-only root filesystem, non-root, `/healthz` probes |
| `terminationGracePeriodSeconds` | `150` | running reviews get 2 minutes to finish on shutdown |
| `podDisruptionBudget.*`, `serviceMonitor.*` | off | |
| `postgresql.enabled` | `false` | a single PostgreSQL pod for trials (no backups); password generated and kept |
| `tests.enabled` | `true` | `helm test` runs `code-review-console check-config` |

`values.schema.json` validates every value. `make helm-lint` lints and renders
the chart with each file in `ci/`.
