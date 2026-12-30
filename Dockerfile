FROM --platform=$BUILDPLATFORM node:22-alpine AS admin-web-builder

WORKDIR /src/web/admin

COPY web/admin/package.json web/admin/package-lock.json ./
RUN npm ci --no-audit --no-fund

COPY web/admin/index.html web/admin/tsconfig.json web/admin/vite.config.ts ./
COPY web/admin/src ./src

RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH=amd64

WORKDIR /src

# Copy module manifests first for better layer caching.
# Skip root go.work and desktop/ because server/go.mod replaces shared locally via ../shared.
COPY shared/go.mod /src/shared/go.mod
COPY server/go.mod server/go.sum /src/server/

WORKDIR /src/server
RUN GOWORK=off go mod download

COPY shared /src/shared
COPY server /src/server
RUN rm -rf /src/server/internal/adminweb/dist
COPY --from=admin-web-builder /src/server/internal/adminweb/dist /src/server/internal/adminweb/dist

RUN GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/fairy-server ./cmd/fairy-server

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 fairy \
    && adduser -S -D -H -u 10001 -G fairy fairy

WORKDIR /app
COPY --from=builder /out/fairy-server /usr/local/bin/fairy-server

USER fairy:fairy

ENV FAIRY_ADDR=:8080

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/usr/local/bin/fairy-server"]
