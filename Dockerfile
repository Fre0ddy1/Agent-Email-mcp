ARG GO_VERSION=1.27

# Stage 1: Build Vue 3 Admin UI
FROM node:22-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci
COPY web/ ./
RUN npm run build

# Stage 2: Build static Go single binary (CGO_ENABLED=0)
FROM golang:${GO_VERSION}-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . ./
COPY --from=web-builder /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/mailmcp ./cmd/mailmcp

# Stage 3: Minimal Alpine runtime (NAS-friendly PUID/PGID via su-exec)
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata su-exec \
    && mkdir -p /data

COPY --from=go-builder /out/mailmcp /mailmcp
COPY deploy/entrypoint.sh /entrypoint.sh
RUN sed -i 's/\r$//' /entrypoint.sh && chmod 0755 /entrypoint.sh

ENV PUID=1000 \
    PGID=1000 \
    MAILMCP_DATA_DIR=/data \
    MAILMCP_MCP_ADDR=:8080 \
    MAILMCP_ADMIN_ADDR=:8081 \
    GOMEMLIMIT=96MiB \
    TZ=Asia/Shanghai

VOLUME ["/data"]
EXPOSE 8080 8081

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/mailmcp", "healthcheck"]

ENTRYPOINT ["/entrypoint.sh"]
CMD ["serve"]
