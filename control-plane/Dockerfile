# syntax=docker/dockerfile:1

# Build context: repository root (see deploy/docker-compose.yml).

# 1. Web client: compiled into control-plane/internal/webui/dist and embedded
#    into the control-plane binary.
FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web ./
RUN mkdir -p /src/control-plane/internal/webui/dist && npm run check && npm run build

# 2. Control plane.
FROM golang:1.27 AS builder
WORKDIR /src
# The Go workspace needs every module's go.mod, but only the control plane's sources.
COPY go.work go.work.sum go.mod go.sum ./
COPY control-plane/go.mod control-plane/go.sum ./control-plane/
COPY gen ./gen
COPY control-plane ./control-plane
COPY --from=web /src/control-plane/internal/webui/dist ./control-plane/internal/webui/dist
ARG VERSION=dev
ARG TARGETOS=linux
ARG TARGETARCH=amd64
WORKDIR /src/control-plane
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/control-plane ./cmd/control-plane

FROM gcr.io/distroless/static-debian12
COPY --from=builder /out/control-plane /usr/local/bin/control-plane
WORKDIR /app
COPY control-plane/migrations ./migrations
ENV MIGRATIONS_DIR=/app/migrations \
    CONTROL_PLANE_HTTP_LISTEN=:8080
# 8443: agent gRPC (mTLS) and operator gRPC API. 8080: web client, REST/SSE API, health, metrics.
EXPOSE 8443 8080
ENTRYPOINT ["/usr/local/bin/control-plane"]
