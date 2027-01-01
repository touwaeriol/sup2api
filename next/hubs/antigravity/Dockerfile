# syntax=docker/dockerfile:1.7
# =============================================================================
# Standalone antigravity-hub image (Antigravity runtime on the official agy CLI + Vue 3 console).
# Build context: next/ (sdk, runtime-contract, and the shared Hub core subhub are
# siblings of this module).
#
#   docker build --build-arg REVISION=$(git rev-parse HEAD) \
#     -f next/hubs/antigravity/Dockerfile next/ -t antigravity-hub:latest
#
# REVISION is the commit the startup log, /healthz and the image label
# org.opencontainers.image.revision report; without it the Hub says "unknown".
#
# Export the standalone single binary for host deployments with:
#
#   docker build --build-arg REVISION=$(git rev-parse HEAD) \
#     -f next/hubs/antigravity/Dockerfile next/ \
#     --target antigravity-hub-bin --output type=local,dest=out
#
# The image carries Google's official `agy` CLI. The installer always fetches the current release; pin it with
#   --build-arg AGY_SHA256=<sha256 of /usr/local/bin/agy>
# =============================================================================

ARG NODE_IMAGE=node:24-alpine
ARG GO_IMAGE=golang:1.27.5-bookworm
ARG RUNTIME_IMAGE=debian:bookworm-slim

# -----------------------------------------------------------------------------
# Stage 1: Build Vue 3 + Element Plus admin console -> internal/webui/dist
# -----------------------------------------------------------------------------
FROM ${NODE_IMAGE} AS web-builder
WORKDIR /src/hubs/antigravity/web
COPY hubs/antigravity/web/package.json hubs/antigravity/web/package-lock.json ./
RUN --mount=type=cache,id=antigravity-hub-npm,target=/root/.npm \
    npm ci
# Shared console sources, imported through the Vite alias @subhub/web-kit.
COPY subhub/web-kit /src/subhub/web-kit
COPY hubs/antigravity/web/ ./
RUN npm run build

# -----------------------------------------------------------------------------
# Stage 2: Build the single Go binary antigravity-hub, which embeds webui/dist
# -----------------------------------------------------------------------------
FROM ${GO_IMAGE} AS go-builder
ARG TARGETOS
ARG TARGETARCH
ENV CGO_ENABLED=0 GOWORK=off GOFLAGS=-buildvcs=false
WORKDIR /src
COPY sdk ./sdk
COPY runtime-contract ./runtime-contract
COPY subhub ./subhub
COPY hubs/antigravity ./hubs/antigravity
COPY --from=web-builder /src/hubs/antigravity/internal/webui/dist ./hubs/antigravity/internal/webui/dist
WORKDIR /src/hubs/antigravity
# Declared late: a new value invalidates every later step of a stage.
ARG REVISION
RUN --mount=type=cache,id=antigravity-hub-gomod,target=/go/pkg/mod \
    --mount=type=cache,id=antigravity-hub-gobuild,target=/root/.cache/go-build \
    GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w -X github.com/Sub2API-Devs/sup2api/next/subhub/hubcore.Revision=${REVISION}" -o /out/antigravity-hub ./cmd/antigravity-hub

# -----------------------------------------------------------------------------
# Stage 3: Binary export for host deployments (--target antigravity-hub-bin)
# -----------------------------------------------------------------------------
FROM scratch AS antigravity-hub-bin
COPY --from=go-builder /out/antigravity-hub /antigravity-hub

# -----------------------------------------------------------------------------
# Stage 4: Install and verify the official agy CLI (the ACP engine runs it as a subprocess)
# -----------------------------------------------------------------------------
FROM ${RUNTIME_IMAGE} AS agy-installer
ARG AGY_SHA256=""
ENV AGY_CLI_DISABLE_AUTO_UPDATE=1
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl bash \
 && rm -rf /var/lib/apt/lists/*
# Saved to a file first so that a truncated download is never executed.
RUN curl -fsSL -o /tmp/agy-install.sh https://antigravity.google/cli/install.sh \
 && bash /tmp/agy-install.sh --dir /usr/local/bin \
 && rm /tmp/agy-install.sh
RUN test -x /usr/local/bin/agy; \
    if [ -n "${AGY_SHA256}" ]; then echo "${AGY_SHA256}  /usr/local/bin/agy" | sha256sum -c -; fi; \
    version="$(/usr/local/bin/agy --version 2>&1)"; \
    echo "agy ${version}"; sha256sum /usr/local/bin/agy; \
    case "${version}" in \
      *1.5.17*|*1.5.18*) echo "Refusing broken agy release ${version}" >&2; exit 1 ;; \
    esac

# -----------------------------------------------------------------------------
# Stage 5: Minimal non-root runtime image
# -----------------------------------------------------------------------------
FROM ${RUNTIME_IMAGE}
LABEL org.opencontainers.image.title="antigravity-hub"

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd -g 10001 antigravityhub \
 && useradd -u 10001 -g antigravityhub -d /app -s /usr/sbin/nologin antigravityhub \
 && install -d -o antigravityhub -g antigravityhub /app \
 && install -d -m 0700 -o antigravityhub -g antigravityhub /app/state

COPY --from=go-builder --chmod=0755 /out/antigravity-hub /app/antigravity-hub
COPY --from=agy-installer --chmod=0755 /usr/local/bin/agy /usr/local/bin/agy

ENV ANTIGRAVITY_HUB_LISTEN=:18920 \
    ANTIGRAVITY_HUB_STATE_DIR=/app/state \
    AGY_CLI_DISABLE_AUTO_UPDATE=1

USER antigravityhub
WORKDIR /app
# Fails the build when agy misses a shared library or cannot run as the service user.
RUN /usr/local/bin/agy --version
EXPOSE 18920

HEALTHCHECK --interval=10s --timeout=5s --start-period=15s --retries=3 \
  CMD ["bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/18920 && printf 'GET /healthz HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n' >&3 && head -n1 <&3 | grep -q ' 200 '"]

ARG REVISION
LABEL org.opencontainers.image.revision="${REVISION}"

ENTRYPOINT ["/app/antigravity-hub"]
