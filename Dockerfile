# Arch Linux pinned to a snapshot of the Arch Linux Archive
ARG ARCH_SNAPSHOT=2026/12/20

FROM archlinux:base AS build
ARG ARCH_SNAPSHOT
RUN echo "Server=https://archive.archlinux.org/repos/${ARCH_SNAPSHOT}/\$repo/os/\$arch" > /etc/pacman.d/mirrorlist \
 && pacman-key --init \
 && pacman -Sy --noconfirm --needed archlinux-keyring \
 && pacman -Su --noconfirm --needed go ca-certificates \
 && pacman -Scc --noconfirm
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /admin .

# distroless rootfs: the static binary, CA bundle, passwd/group and the
# directories of the shared volumes, owned by tidewire (10060, shared with
# kamailio), so new named volumes get that owner
RUN install -D -m 0755 /admin /rootfs/usr/local/bin/admin \
 && install -D -m 0644 /etc/ssl/certs/ca-certificates.crt /rootfs/etc/ssl/certs/ca-certificates.crt \
 && printf 'root:x:0:0:root:/root:/sbin/nologin\ntidewire:x:10060:10060:tidewire:/nonexistent:/sbin/nologin\n' > /rootfs/etc/passwd \
 && printf 'root:x:0:\ntidewire:x:10060:\n' > /rootfs/etc/group \
 && install -d -m 0700 -o 10060 -g 10060 /rootfs/tls \
 && install -d -m 0755 /rootfs/var/run \
 && install -d -m 0755 -o 10060 -g 10060 /rootfs/var/run/kamailio

FROM scratch
LABEL org.opencontainers.image.source="https://github.com/tidewire/admin" \
      org.opencontainers.image.description="Web admin UI for the provisioning database and Kamailio RPC" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /rootfs /
EXPOSE 8080
USER 10060:10060
# healthy = database reachable and the TLS certificate of kamailio written,
# kamailio waits for it (depends_on: condition: service_healthy)
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --start-interval=2s --retries=3 \
    CMD ["/usr/local/bin/admin", "healthcheck"]
CMD ["/usr/local/bin/admin"]
