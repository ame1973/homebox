# Digest-pinned multi-platform builder images. Updating them requires a reviewed rebuild.
FROM --platform=$BUILDPLATFORM node:26.15.0-bookworm-slim@sha256:4a5807762790d6e489c993634938788d597859e636be4c5219f4f3690119ba2f AS web-build
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
# Audit separately before release rather than submitting build-context metadata.
RUN npm ci --ignore-scripts --engine-strict --no-audit
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26.2-bookworm@sha256:47ce5636e9936b2c5cbf708925578ef386b4f8872aec74a67bd13a627d242b19 AS go-build
WORKDIR /src/server
ENV GOTOOLCHAIN=local
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -mod=readonly -o /out/homebox ./cmd/homebox \
    && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -mod=readonly -o /out/healthcheck ./cmd/healthcheck

FROM scratch
COPY --from=go-build /out/homebox /homebox
COPY --from=go-build /out/healthcheck /healthcheck
COPY --from=go-build /src/server/licenses/ /licenses/
COPY --from=web-build /src/web/dist/ /web/
USER 65532:65532
ENTRYPOINT ["/homebox"]
CMD ["--help"]
