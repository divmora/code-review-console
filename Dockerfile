# syntax=docker/dockerfile:1

# The codereview CLI the local executor runs, pinned to a release that is at
# least config.MinCLIVersion. A plain FROM line (not an ARG) so Dependabot
# can bump it.
FROM ghcr.io/divmora/code-review-bot:0.17.0 AS bot

# The admin UI (web/) is built here and embedded by the Go build below.
# pnpm is the release package.json pins in packageManager (Node 25 and
# later no longer ship Corepack); pnpm-workspace.yaml allows esbuild's
# install script and nothing else.
FROM --platform=$BUILDPLATFORM node:26-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN npm install -g --no-audit --no-fund --allow-scripts=pnpm "$(node -p "require('./package.json').packageManager")" \
 && pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm run build

FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS builder
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=0.0.0-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/admin/ui ./internal/admin/ui
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-s -w -X github.com/divmora/code-review-console/internal/version.Version=${VERSION}" \
    -o /out/code-review-console ./cmd/console

# git fetches the pull request's head for each local review (checkout.sh);
# ca-certificates is for HTTPS to code hosts and providers.
# Ubuntu, like code-review-bot's image: it ships security fixes for git that
# Debian stable lacks (e.g. CVE-2026-105437). `apt-get upgrade` pulls in fixes
# published after the base image was built.
# The base image also ships Canonical's pebble service manager outside any
# package, so apt can't patch it: unused here, it is removed because scanners
# flag the Go release it is built with (CVE-2026-97048, CVE-2026-97050).
FROM ubuntu:26.04
ARG VERSION=0.0.0-dev
LABEL org.opencontainers.image.title="code-review-console" \
      org.opencontainers.image.description="Divmora Code Review Console: webhooks, queue, executors and admin UI for code-review-bot" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.source="https://github.com/divmora/code-review-console" \
      org.opencontainers.image.licenses="Elastic-2.0" \
      org.opencontainers.image.vendor="DIVMORA Technologies"
RUN apt-get update && apt-get upgrade -y --no-install-recommends \
    && apt-get install -y --no-install-recommends ca-certificates git \
    && rm -rf /var/lib/apt/lists/* /usr/bin/pebble /var/lib/pebble \
    && useradd --system --uid 10001 --home /home/app --create-home app
COPY --from=builder /out/code-review-console /usr/local/bin/code-review-console
# The local executor runs this CLI for each review.
COPY --from=bot /usr/local/bin/codereview /usr/local/bin/codereview
USER 10001
WORKDIR /home/app
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/code-review-console"]
CMD ["serve"]
