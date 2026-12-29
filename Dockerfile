# For disconnected builds, supply a dedicated offline-deps named context.
# The normal build has no access to host package caches.
ARG OFFLINE=0
FROM scratch AS offline-deps

# Digest-pinned multi-platform builder images. Updating them requires a reviewed rebuild.
FROM --platform=$BUILDPLATFORM node:26.15.0-bookworm-slim@sha256:4a5807762790d6e489c993634938788d597859e636be4c5219f4f3690119ba2f AS web-build
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
# Audit separately before release rather than submitting build-context metadata.
ARG OFFLINE
RUN --mount=from=offline-deps,target=/deps,rw \
    case "$OFFLINE" in \
      0) ;; \
      1) test -d /deps/npm || exit 1; export npm_config_offline=true npm_config_cache=/deps/npm ;; \
      *) exit 1 ;; \
    esac && npm ci --ignore-scripts --engine-strict --no-audit --no-fund
COPY web/ ./
RUN --network=none npm run build

FROM --platform=$BUILDPLATFORM golang:1.26.2-bookworm@sha256:47ce5636e9936b2c5cbf708925578ef386b4f8872aec74a67bd13a627d242b19 AS go-build
WORKDIR /src/server
ENV GOTOOLCHAIN=local GOMAXPROCS=2
COPY server/go.mod server/go.sum ./
ARG OFFLINE
RUN --mount=from=offline-deps,target=/deps \
    case "$OFFLINE" in \
      0) ;; \
      1) test -d /deps/go || exit 1; export GOPROXY=file:///deps/go ;; \
      *) exit 1 ;; \
    esac && sha256sum go.mod go.sum > /tmp/locked \
    && go mod download && go mod verify && sha256sum -c /tmp/locked
COPY server/ ./
ARG TARGETOS
ARG TARGETARCH
RUN --network=none CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -mod=readonly -o /out/homebox ./cmd/homebox \
    && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -mod=readonly -o /out/healthcheck ./cmd/healthcheck

FROM scratch
COPY --from=go-build /out/homebox /homebox
COPY --from=go-build /out/healthcheck /healthcheck
COPY --from=go-build /src/server/licenses/ /licenses/
COPY --from=web-build /src/web/dist/ /web/
USER 65532:65532
ENTRYPOINT ["/homebox"]
CMD ["--help"]
