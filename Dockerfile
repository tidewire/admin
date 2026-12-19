FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /admin .

FROM alpine:latest
LABEL org.opencontainers.image.source="https://github.com/tidewire/admin" \
      org.opencontainers.image.description="Web admin UI for the provisioning database and Kamailio RPC" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /admin /usr/local/bin/admin
EXPOSE 8080
# healthy = database reachable and the TLS certificate of kamailio written,
# kamailio waits for it (depends_on: condition: service_healthy)
HEALTHCHECK --interval=5s --timeout=3s --start-period=30s --retries=3 \
    CMD ["/usr/local/bin/admin", "healthcheck"]
CMD ["/usr/local/bin/admin"]
