#!/usr/bin/env bash
# Checks the Helm chart beyond lint and schemas: values that must fail to
# render, and what the chart must (not) render for a few setups.
#
# Requires: helm. --fail-cases-only skips lint/render/kubeconform (CI runs those
# through the shared divmora/.github helm-ci workflow); without it, kubeconform
# is needed too.
set -euo pipefail

CHART="${CHART:-deploy/helm/code-review-console}"
KUBE_VERSION="${KUBE_VERSION:-1.31.0}"
OUT="$(mktemp -d)"
trap 'rm -rf "$OUT"' EXIT

ONLY=false
[[ "${1:-}" == "--fail-cases-only" ]] && ONLY=true

for values in "$CHART"/ci/*-values.yaml; do
  $ONLY && break
  name="$(basename "$values" -values.yaml)"
  echo "==> $name"
  helm lint --strict "$CHART" -f "$values"
  helm template ci "$CHART" -f "$values" --namespace code-review --kube-version "$KUBE_VERSION" > "$OUT/$name.yaml"
  kubeconform -strict -summary -kubernetes-version "$KUBE_VERSION" "$OUT/$name.yaml"
done

min=(--set console.baseUrl=https://review.example.com --set secret.secretKey=k --set secret.databaseUrl=postgres://db/console)

must_fail() {
  local why="$1"; shift
  if helm template ci "$CHART" "$@" > /dev/null 2>&1; then
    echo "expected render to fail: $why" >&2
    exit 1
  fi
}

echo "==> values that must fail"
must_fail "no values" 
must_fail "no baseUrl" --set secret.secretKey=k --set secret.databaseUrl=postgres://db/console
must_fail "no secret key" --set console.baseUrl=https://review.example.com --set secret.databaseUrl=postgres://db/console
must_fail "no database" --set console.baseUrl=https://review.example.com --set secret.secretKey=k
must_fail "two replicas without a cookie secret" "${min[@]}" --set replicaCount=2
must_fail "issuer without a client" "${min[@]}" --set oidc.issuer=https://idp.example.com
must_fail "CODEREVIEW_ name in secret.extra" "${min[@]}" --set secret.extra.CODEREVIEW_CONSOLE_SECRET_KEY=x
must_fail "docker executor" "${min[@]}" --set console.executor=docker
must_fail "create=false without existingSecret" "${min[@]}" --set secret.create=false

echo "==> what the chart renders"
helm template ci "$CHART" "${min[@]}" > "$OUT/min.yaml"
grep -q '^kind: Role$' "$OUT/min.yaml"
grep -q 'resources: \["pods/log"\]' "$OUT/min.yaml"
grep -q 'name: CODEREVIEW_CONSOLE_KUBE_AUTOMOUNT_TOKEN' "$OUT/min.yaml"
# The local executor needs no RBAC and no API token.
helm template ci "$CHART" "${min[@]}" --set console.executor=local > "$OUT/local.yaml"
if grep -q '^kind: Role$' "$OUT/local.yaml"; then echo "local executor still renders a Role" >&2; exit 1; fi
grep -q 'automountServiceAccountToken: false' "$OUT/local.yaml"
# The trial database: DATABASE_URL points at it, the password is kept on uninstall.
helm template ci "$CHART" --set console.baseUrl=https://review.example.com --set secret.secretKey=k \
  --set postgresql.enabled=true > "$OUT/pg.yaml"
grep -q '^kind: StatefulSet$' "$OUT/pg.yaml"
grep -q 'postgres://console:$(CODEREVIEW_POSTGRES_PASSWORD)@ci-code-review-console-postgresql:5432/console' "$OUT/pg.yaml"
grep -q 'helm.sh/resource-policy: keep' "$OUT/pg.yaml"
# Jobs in another namespace: the Role goes there, bound to the console's account.
helm template ci "$CHART" "${min[@]}" --namespace app --set reviewJobs.namespace=jobs --show-only templates/rbac.yaml > "$OUT/rbac.yaml"
grep -q 'namespace: jobs' "$OUT/rbac.yaml"
grep -q 'namespace: app' "$OUT/rbac.yaml"
echo "ok"
