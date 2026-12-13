{{/* Chart name. */}}
{{- define "crc.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Fully qualified app name. */}}
{{- define "crc.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 50 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 50 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 50 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "crc.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "crc.selectorLabels" -}}
app.kubernetes.io/name: {{ include "crc.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "crc.labels" -}}
helm.sh/chart: {{ include "crc.chart" . }}
{{ include "crc.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: code-review
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{- define "crc.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "crc.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "crc.image" -}}
{{- if .Values.image.digest }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else }}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) }}
{{- end }}
{{- end }}

{{/* Namespace review Jobs run in. */}}
{{- define "crc.jobsNamespace" -}}
{{- default .Release.Namespace .Values.reviewJobs.namespace }}
{{- end }}

{{- define "crc.kubernetes" -}}
{{- if eq .Values.console.executor "kubernetes" }}true{{ end }}
{{- end }}

{{/* Service account of review pods; empty when none is set. */}}
{{- define "crc.reviewServiceAccountName" -}}
{{- if .Values.reviewJobs.serviceAccount.create }}
{{- default (printf "%s-review" (include "crc.fullname" .)) .Values.reviewJobs.serviceAccount.name }}
{{- else }}
{{- .Values.reviewJobs.serviceAccount.name }}
{{- end }}
{{- end }}

{{/* Name of the Secret holding the console's secrets. */}}
{{- define "crc.secretName" -}}
{{- default (include "crc.fullname" .) .Values.secret.existingSecret }}
{{- end }}

{{/* Name of the Secret holding console.yaml; empty when there is none. */}}
{{- define "crc.configSecretName" -}}
{{- if .Values.existingConfigSecret }}
{{- .Values.existingConfigSecret }}
{{- else if .Values.config }}
{{- printf "%s-config" (include "crc.fullname" .) }}
{{- end }}
{{- end }}

{{- define "crc.configSecretKey" -}}
{{- if .Values.existingConfigSecret }}{{ .Values.existingConfigSecretKey }}{{ else }}console.yaml{{ end }}
{{- end }}

{{- define "crc.postgresql.fullname" -}}
{{- printf "%s-postgresql" (include "crc.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "crc.postgresql.secretName" -}}
{{- default (include "crc.postgresql.fullname" .) .Values.postgresql.auth.existingSecret }}
{{- end }}

{{- define "crc.postgresql.secretKey" -}}
{{- if .Values.postgresql.auth.existingSecret }}{{ .Values.postgresql.auth.existingSecretKey }}{{ else }}password{{ end }}
{{- end }}

{{/* Host of console.baseUrl, for the Ingress. */}}
{{- define "crc.ingressHost" -}}
{{- if .Values.ingress.host }}
{{- .Values.ingress.host }}
{{- else }}
{{- (urlParse .Values.console.baseUrl).host }}
{{- end }}
{{- end }}

{{/*
Fail early on values that would start a console that can't work.
*/}}
{{- define "crc.validate" -}}
{{- if not .Values.console.baseUrl }}
{{- fail "console.baseUrl is required: the console's public URL, e.g. https://review.example.com" }}
{{- end }}
{{- if not (or (hasPrefix "https://" .Values.console.baseUrl) (hasPrefix "http://" .Values.console.baseUrl)) }}
{{- fail "console.baseUrl must start with https:// or http://" }}
{{- end }}
{{- if and .Values.secret.create (not .Values.secret.existingSecret) }}
{{- if not .Values.secret.secretKey }}
{{- fail "secret.secretKey is required (openssl rand -base64 32), or set secret.existingSecret" }}
{{- end }}
{{- if and (not .Values.secret.databaseUrl) (not .Values.postgresql.enabled) }}
{{- fail "secret.databaseUrl is required (PostgreSQL 13+), or set postgresql.enabled=true for a trial database, or secret.existingSecret" }}
{{- end }}
{{- if and (gt (int .Values.replicaCount) 1) (not .Values.secret.cookieSecret) }}
{{- fail "secret.cookieSecret (32+ random characters) is required with more than one replica" }}
{{- end }}
{{- if and .Values.oidc.issuer (not .Values.secret.oidcClientId) }}
{{- fail "oidc.issuer is set: secret.oidcClientId and secret.oidcClientSecret are required" }}
{{- end }}
{{- range $k, $v := .Values.secret.extra }}
{{- if hasPrefix "CODEREVIEW_" $k }}
{{- fail (printf "secret.extra.%s: names starting with CODEREVIEW_ have their own keys under secret" $k) }}
{{- end }}
{{- end }}
{{- end }}
{{- if and (not .Values.secret.create) (not .Values.secret.existingSecret) }}
{{- fail "secret.create=false needs secret.existingSecret" }}
{{- end }}
{{- if and .Values.reviewJobs.resourceQuota.enabled (not .Values.reviewJobs.resourceQuota.hard) }}
{{- fail "reviewJobs.resourceQuota.enabled needs reviewJobs.resourceQuota.hard (see docs/deploy.md, Sizing the namespace quota)" }}
{{- end }}
{{- end }}

{{/* Comma-joined list env var, only when the list is not empty. */}}
{{- define "crc.listEnv" -}}
{{- if .list }}
- name: {{ .name }}
  value: {{ join "," .list | quote }}
{{- end }}
{{- end }}

{{/* The console's environment, shared by the Deployment and the helm test. */}}
{{- define "crc.env" -}}
- name: CODEREVIEW_CONSOLE_BASE_URL
  value: {{ .Values.console.baseUrl | quote }}
- name: CODEREVIEW_CONSOLE_EXECUTOR
  value: {{ .Values.console.executor | quote }}
{{- if include "crc.kubernetes" . }}
- name: CODEREVIEW_CONSOLE_IMAGE
  value: {{ .Values.reviewJobs.image | quote }}
- name: CODEREVIEW_CONSOLE_KUBE_NAMESPACE
  value: {{ include "crc.jobsNamespace" . | quote }}
{{- with include "crc.reviewServiceAccountName" . }}
- name: CODEREVIEW_CONSOLE_KUBE_SERVICE_ACCOUNT
  value: {{ . | quote }}
{{- end }}
- name: CODEREVIEW_CONSOLE_KUBE_AUTOMOUNT_TOKEN
  value: {{ .Values.reviewJobs.automountServiceAccountToken | quote }}
{{- end }}
{{- if gt (int .Values.console.trustedProxyHops) 0 }}
- name: CODEREVIEW_CONSOLE_TRUSTED_PROXY_HOPS
  value: {{ .Values.console.trustedProxyHops | quote }}
{{- end }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_TRUSTED_PROXIES" "list" .Values.console.trustedProxies) }}
{{- with .Values.console.sessionTTL }}
- name: CODEREVIEW_CONSOLE_SESSION_TTL
  value: {{ . | quote }}
{{- end }}
{{- if not (kindIs "invalid" .Values.console.hsts) }}
- name: CODEREVIEW_CONSOLE_HSTS
  value: {{ .Values.console.hsts | quote }}
{{- end }}
{{- with .Values.oidc }}
{{- if .issuer }}
- name: CODEREVIEW_CONSOLE_OIDC_ISSUER
  value: {{ .issuer | quote }}
{{- end }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_SCOPES" "list" .scopes) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_ALLOWED_EMAILS" "list" .allowedEmails) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_ALLOWED_DOMAINS" "list" .allowedDomains) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_ALLOWED_GROUPS" "list" .allowedGroups) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_ALLOWED_SUBJECTS" "list" .allowedSubjects) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_OPERATOR_EMAILS" "list" .operatorEmails) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_OPERATOR_GROUPS" "list" .operatorGroups) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_OPERATOR_SUBJECTS" "list" .operatorSubjects) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_VIEWER_EMAILS" "list" .viewerEmails) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_VIEWER_GROUPS" "list" .viewerGroups) }}
{{- include "crc.listEnv" (dict "name" "CODEREVIEW_CONSOLE_OIDC_VIEWER_SUBJECTS" "list" .viewerSubjects) }}
{{- with .groupsClaim }}
- name: CODEREVIEW_CONSOLE_OIDC_GROUPS_CLAIM
  value: {{ . | quote }}
{{- end }}
{{- with .subjectClaim }}
- name: CODEREVIEW_CONSOLE_OIDC_SUBJECT_CLAIM
  value: {{ . | quote }}
{{- end }}
{{- if not (kindIs "invalid" .requireEmailVerified) }}
- name: CODEREVIEW_CONSOLE_OIDC_REQUIRE_EMAIL_VERIFIED
  value: {{ .requireEmailVerified | quote }}
{{- end }}
{{- end }}
{{- if include "crc.configSecretName" . }}
- name: CODEREVIEW_CONSOLE_CONFIG
  value: /etc/code-review-console/console.yaml
{{- end }}
{{- range $k, $v := .Values.console.env }}
- name: {{ $k }}
  value: {{ $v | toString | quote }}
{{- end }}
{{- if .Values.postgresql.enabled }}
# Kubernetes expands $(CODEREVIEW_POSTGRES_PASSWORD) below. The CODEREVIEW_
# prefix keeps the password out of review jobs.
- name: CODEREVIEW_POSTGRES_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ include "crc.postgresql.secretName" . }}
      key: {{ include "crc.postgresql.secretKey" . }}
- name: DATABASE_URL
  value: {{ printf "postgres://%s:$(CODEREVIEW_POSTGRES_PASSWORD)@%s:5432/%s?sslmode=disable" .Values.postgresql.auth.username (include "crc.postgresql.fullname" .) .Values.postgresql.auth.database | quote }}
{{- end }}
{{- with .Values.extraEnv }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{- define "crc.envFrom" -}}
- secretRef:
    name: {{ include "crc.secretName" . }}
{{- with .Values.extraEnvFrom }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{- define "crc.volumeMounts" -}}
- name: tmp
  mountPath: /tmp
- name: home
  mountPath: /home/app
{{- if include "crc.configSecretName" . }}
- name: config
  mountPath: /etc/code-review-console
  readOnly: true
{{- end }}
{{- with .Values.extraVolumeMounts }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{- define "crc.volumes" -}}
- name: tmp
  emptyDir:
    sizeLimit: {{ .Values.tmpSizeLimit }}
- name: home
  emptyDir:
    sizeLimit: {{ .Values.tmpSizeLimit }}
{{- with include "crc.configSecretName" . }}
- name: config
  secret:
    secretName: {{ . }}
    items:
      - key: {{ include "crc.configSecretKey" $ }}
        path: console.yaml
{{- end }}
{{- with .Values.extraVolumes }}
{{ toYaml . }}
{{- end }}
{{- end }}
