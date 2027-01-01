# syntax=docker/dockerfile:1.7
# =============================================================================
# Standalone grok-hub image (Grok Build single-client gateway + Vue 3 console).
# Build context: next/ (sdk, runtime-contract, the shared Hub core subhub and the
# grok-cli Rust transport helper are siblings of this module).
#
#   docker build --build-arg REVISION=$(git rev-parse HEAD) \
#     -f next/hubs/grok/Dockerfile next/ -t grok-hub:latest
#
# REVISION is the commit the startup log, /healthz and the image label
# org.opencontainers.image.revision report; without it the Hub says "unknown".
#
# The Rust helper is embedded in grok-hub (build tag embedcli, linux/amd64
# only), so the image and a host deployment both ship one binary. Export it with:
#
#   docker build --build-arg REVISION=$(git rev-parse HEAD) \
#     -f next/hubs/grok/Dockerfile next/ \
#     --target grok-hub-bin --output type=local,dest=out
# =============================================================================

ARG NODE_IMAGE=node:24-alpine
# Same Debian release as RUNTIME_IMAGE: the helper links glibc dynamically and
# must not need a newer one than the runtime has.
ARG RUST_IMAGE=rust:1-bookworm
ARG GO_IMAGE=golang:1.27.5-bookworm
ARG RUNTIME_IMAGE=debian:bookworm-slim

# -----------------------------------------------------------------------------
# Stage 1: Build Vue 3 + Element Plus admin console -> internal/webui/dist
# -----------------------------------------------------------------------------
FROM ${NODE_IMAGE} AS web-builder
WORKDIR /src/hubs/grok/web
COPY hubs/grok/web/package.json hubs/grok/web/package-lock.json ./
RUN --mount=type=cache,id=grok-hub-npm,target=/root/.npm \
    npm ci
# Shared console sources, imported through the Vite alias @subhub/web-kit.
COPY subhub/web-kit /src/subhub/web-kit
COPY hubs/grok/web/ ./
RUN npm run build

# -----------------------------------------------------------------------------
# Stage 2: Build official-aligned Rust transport helper sub2api-grok-cli
# -----------------------------------------------------------------------------
FROM ${RUST_IMAGE} AS cli-builder
ARG TARGETARCH
# Path dependencies of grok-cli (../subhub/rust-bridge, ../subhub/rust-net-policy).
COPY subhub/rust-bridge /src/subhub/rust-bridge
COPY subhub/rust-net-policy /src/subhub/rust-net-policy
WORKDIR /src/grok-cli
COPY grok-cli/Cargo.toml grok-cli/Cargo.lock ./
COPY grok-cli/src ./src
RUN --mount=type=cache,id=grok-hub-cargo-reg,sharing=locked,target=/usr/local/cargo/registry \
    --mount=type=cache,id=grok-hub-cargo-git,sharing=locked,target=/usr/local/cargo/git \
    --mount=type=cache,id=grok-hub-cargo-target-${TARGETARCH},sharing=locked,target=/src/grok-cli/target \
    cargo build --release --locked \
 && install -Dm0755 target/release/sub2api-grok-cli /out/sub2api-grok-cli

# -----------------------------------------------------------------------------
# Stage 3: Build the single Go binary grok-hub, which embeds webui/dist and the
# Rust helper
# -----------------------------------------------------------------------------
FROM ${GO_IMAGE} AS go-builder
ARG TARGETOS
ARG TARGETARCH
ENV CGO_ENABLED=0 GOWORK=off GOFLAGS=-buildvcs=false
WORKDIR /src
COPY sdk ./sdk
COPY runtime-contract ./runtime-contract
COPY subhub ./subhub
COPY hubs/grok ./hubs/grok
COPY --from=web-builder /src/hubs/grok/internal/webui/dist ./hubs/grok/internal/webui/dist
COPY --from=cli-builder /out/sub2api-grok-cli ./hubs/grok/internal/clibin/bin/${TARGETOS}-${TARGETARCH}/sub2api-grok-cli
WORKDIR /src/hubs/grok
# Declared late: a new value invalidates every later step of a stage.
ARG REVISION
RUN --mount=type=cache,id=grok-hub-gomod,target=/go/pkg/mod \
    --mount=type=cache,id=grok-hub-gobuild,target=/root/.cache/go-build \
    GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -tags embedcli -trimpath -ldflags="-s -w -X github.com/Sub2API-Devs/sup2api/next/subhub/hubcore.Revision=${REVISION}" -o /out/grok-hub ./cmd/grok-hub

# -----------------------------------------------------------------------------
# Stage 4: Binary export for host deployments (--target grok-hub-bin)
# -----------------------------------------------------------------------------
FROM scratch AS grok-hub-bin
COPY --from=go-builder /out/grok-hub /grok-hub

# -----------------------------------------------------------------------------
# Stage 5: Minimal non-root runtime image
# -----------------------------------------------------------------------------
FROM ${RUNTIME_IMAGE}
LABEL org.opencontainers.image.title="grok-hub"

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd -g 10001 grokhub \
 && useradd -u 10001 -g grokhub -d /app -s /usr/sbin/nologin grokhub \
 && install -d -o grokhub -g grokhub /app \
 && install -d -m 0700 -o grokhub -g grokhub /app/state

COPY --from=go-builder --chmod=0755 /out/grok-hub /app/grok-hub

ENV GROK_HUB_LISTEN=:18910 \
    GROK_HUB_STATE_DIR=/app/state

USER grokhub
WORKDIR /app
EXPOSE 18910

HEALTHCHECK --interval=10s --timeout=5s --start-period=15s --retries=3 \
  CMD ["bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/18910 && printf 'GET /healthz HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n' >&3 && head -n1 <&3 | grep -q ' 200 '"]

ARG REVISION
LABEL org.opencontainers.image.revision="${REVISION}"

ENTRYPOINT ["/app/grok-hub"]
