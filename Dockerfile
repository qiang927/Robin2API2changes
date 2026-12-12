# syntax=docker/dockerfile:1

# ---- build stage ----------------------------------------------------------
FROM golang:1.24-alpine AS build

WORKDIR /src
COPY go.mod ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath -ldflags="-s -w" \
    -o /out/robin2api ./cmd/robin2api

# ---- runtime stage --------------------------------------------------------
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 robin \
    && adduser -S -u 10001 -G robin -h /app robin

WORKDIR /app
COPY --from=build /out/robin2api /app/robin2api

RUN mkdir -p /data && chown robin:robin /data
USER robin

ENV ROBIN_HOST=0.0.0.0 \
    ROBIN_DATA_DIR=/data

VOLUME ["/data"]
EXPOSE 8787

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -q -O - "http://127.0.0.1:${ROBIN_PORT:-${PORT:-8787}}/healthz" >/dev/null || exit 1

ENTRYPOINT ["/app/robin2api"]
CMD ["serve"]
