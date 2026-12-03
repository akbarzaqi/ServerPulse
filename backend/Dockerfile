# syntax=docker/dockerfile:1

FROM golang:1.24-alpine AS builder

WORKDIR /src

COPY backend/go.mod backend/go.sum ./
RUN go mod download

COPY backend/ ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/serverpulse-server ./cmd/server

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata && \
    adduser -D -u 10001 serverpulse

WORKDIR /app

COPY --from=builder /out/serverpulse-server /usr/local/bin/serverpulse-server
COPY --from=builder /src/migrations ./migrations

USER serverpulse

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/serverpulse-server"]
