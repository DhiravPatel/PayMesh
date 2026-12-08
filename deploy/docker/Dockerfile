# syntax=docker/dockerfile:1.7@sha256:a57df69d0ea827fb7266491f2813635de6f17269be881f696fbfdf2d83dda33e
#
# PayMesh container image (spec 15.4): static Go binary on distroless, non-root, read-only-root-FS friendly.
#
# Build from the repository root:
#   docker build -f deploy/docker/Dockerfile -t ghcr.io/paymesh/paymesh:dev \
#     --build-arg VERSION=$(git describe --tags --always) --build-arg COMMIT=$(git rev-parse HEAD) .
# Enterprise build (ee/, separate licence):
#   docker build -f deploy/docker/Dockerfile --build-arg BUILD_TAGS=enterprise -t paymesh-ee:dev .
#
# Runtime contract:
#   * binary: /usr/local/bin/paymesh (on PATH, so `docker compose exec paymesh paymesh init` works),
#     symlinked as /paymesh;
#   * user 65532:65532 (distroless "nonroot");
#   * writable paths: /tmp (mount a tmpfs) and PAYMESH_DATA_DIR=/var/lib/paymesh (mount a volume);
#     everything else can be read-only (`docker run --read-only`, Kubernetes readOnlyRootFilesystem);
#   * listens on PAYMESH_HTTP_ADDR=:8080; health: /health/live, /health/ready; metrics: /metrics.
#
# Base images are pinned by digest (multi-arch index) as well as tag: a re-pushed tag cannot change the build.
# Dependabot (.github/dependabot.yml, ecosystem docker) proposes new tags and digests. To change the Go or Node
# version, edit the tag and the digest together (`docker buildx imagetools inspect golang:<tag>`).

# ---------------------------------------------------------------------------------------------
# Stage 1: web assets (dashboard SPA and checkout.js), built only when their package.json exists.
# The resulting dist/ directories are embedded into the Go binary by the core.
# ---------------------------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM node:26-bookworm-slim@sha256:c54438ba7af5c051f986abcbd084d07111a0c442343f3c27941806a4dddcb57c AS web
WORKDIR /src
COPY web/ web/
RUN --mount=type=cache,target=/root/.npm \
    set -eu; \
    for app in dashboard checkout; do \
      if [ -f "web/$app/package.json" ]; then \
        echo "building web/$app"; \
        (cd "web/$app" && npm ci --no-audit --no-fund && npm run build); \
      else \
        echo "web/$app has no package.json; skipping"; \
      fi; \
      mkdir -p "web/$app/dist"; \
      touch "web/$app/dist/.gitkeep"; \
    done

# ---------------------------------------------------------------------------------------------
# Stage 2: Go build (cross-compiled for the target platform, no cgo).
# ---------------------------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
ARG BUILD_TAGS=""
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
COPY --from=web /src/web/dashboard/dist/ web/dashboard/dist/
COPY --from=web /src/web/checkout/dist/ web/checkout/dist/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    mkdir -p /out/usr/local/bin /out/var/lib/paymesh; \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" \
      go build -trimpath -tags "${BUILD_TAGS}" \
        -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
        -o /out/usr/local/bin/paymesh ./cmd/paymesh; \
    ln -s /usr/local/bin/paymesh /out/paymesh

# ---------------------------------------------------------------------------------------------
# Stage 3: runtime.
# ---------------------------------------------------------------------------------------------
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
ARG VERSION=dev
ARG COMMIT=unknown
LABEL org.opencontainers.image.title="PayMesh" \
      org.opencontainers.image.description="Payment orchestration platform (Community Edition)" \
      org.opencontainers.image.source="https://github.com/paymesh/paymesh" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}"

COPY --from=build /out/usr/local/bin/paymesh /usr/local/bin/paymesh
COPY --from=build /out/paymesh /paymesh
COPY --from=build --chown=65532:65532 /out/var/lib/paymesh /var/lib/paymesh

ENV PAYMESH_HTTP_ADDR=:8080 \
    PAYMESH_DATA_DIR=/var/lib/paymesh

USER 65532:65532
EXPOSE 8080

# distroless has no shell or curl: the binary probes its own /health/live endpoint.
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
  CMD ["/paymesh", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/paymesh"]
CMD ["serve", "all"]
