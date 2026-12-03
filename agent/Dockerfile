FROM golang:1.24-alpine AS build
WORKDIR /src
COPY agent/go.mod agent/go.sum ./
RUN go mod download
COPY agent/ ./
ENV CGO_ENABLED=0 GOOS=linux
RUN go build -trimpath -ldflags="-s -w" -o /out/serverpulse-agent ./cmd/agent \
 && go build -trimpath -ldflags="-s -w" -o /out/simulator ./cmd/simulator

# Fleet simulator image (docker-compose `simulator` service: pgrep -x simulator).
FROM alpine:3.20 AS simulator
RUN apk add --no-cache procps && adduser -D -u 10001 serverpulse
COPY --from=build /out/simulator /usr/local/bin/simulator
USER serverpulse
ENTRYPOINT ["/usr/local/bin/simulator"]
CMD ["--mode", "demo"]

# Host agent image (default target).
FROM alpine:3.20 AS agent
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 serverpulse && mkdir -p /etc/serverpulse && chown serverpulse /etc/serverpulse
COPY --from=build /out/serverpulse-agent /usr/local/bin/serverpulse-agent
USER serverpulse
ENTRYPOINT ["/usr/local/bin/serverpulse-agent"]
CMD ["run"]
