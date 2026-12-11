# syntax=docker/dockerfile:1
ARG GO_VERSION=1.27

# The web builds (flutter build web): the Monitoring Dashboard, served at /,
# and the Metrics Visualizer (built with --base-href /visualizer/), served at
# /visualizer/. CI supplies them with --build-context dashboard=<build/web>
# and --build-context visualizer=<build/web>; an image built without them
# serves the API only.
FROM scratch AS dashboard
FROM scratch AS visualizer

FROM golang:${GO_VERSION}-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./

RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

# *_test.go files are excluded by .dockerignore.
COPY *.go openapi.yaml ./

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/avsm-api .

# An empty, private TLS_DIR owned by the runtime user. A new named volume
# mounted there copies this ownership, so self-signed mode can write to it.
RUN mkdir -p /out/state/tls && chmod 0700 /out/state/tls

FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.source="https://github.com/mefranklin6/AV-System-Metrics"
LABEL org.opencontainers.image.description="AV-System-Metrics optional API server (history, live status, dashboard, visualizer)"

WORKDIR /app
COPY --from=build --chown=65532:65532 --chmod=0555 /out/avsm-api /app/avsm-api
COPY --from=build --chown=65532:65532 /out/state /var/lib/avsm-api
# Owned by root, so the runtime user can read but not change it.
COPY --from=dashboard / /app/web/
COPY --from=visualizer / /app/web/visualizer/
USER 65532:65532
EXPOSE 8443
HEALTHCHECK --interval=30s --timeout=3s --start-period=15s --retries=3 CMD ["/app/avsm-api", "healthcheck"]
ENTRYPOINT ["/app/avsm-api"]
