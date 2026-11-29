# syntax=docker/dockerfile:1
# Runtime image for pvefleetctl. Besides the static Go binary it only needs
# proxmox-auto-install-assistant (and xorriso) to embed the answer file
# into the ISO. PVE 9 is Debian 13 (trixie) based, so the assistant comes
# from the trixie repository.
FROM golang:1.27.4-trixie@sha256:430985542100b871e108ccc00e8dcc5eef08ca14ee5825e98ebf563d8ffec4ee AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/pvefleetctl ./cmd/pvefleetctl

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

# Proxmox release key, pinned by checksum. Trusted by apt only for the
# Proxmox repository (Signed-By) and used by pvefleetctl to verify the
# signed ISO SHA256SUMS.
ADD --checksum=sha256:1bcd2d5bab556076c9ea756a84fe2b7445b13f4ef6e97b2e412b68778377ba6d \
    https://enterprise.proxmox.com/debian/proxmox-release-trixie.gpg \
    /usr/share/keyrings/proxmox-release-trixie.gpg

# ca-certificates: TLS to Azure Blob and Proxmox.
RUN chmod 0644 /usr/share/keyrings/proxmox-release-trixie.gpg \
    && printf '%s\n' \
         'Types: deb' \
         'URIs: http://download.proxmox.com/debian/pve' \
         'Suites: trixie' \
         'Components: pve-no-subscription' \
         'Signed-By: /usr/share/keyrings/proxmox-release-trixie.gpg' \
         > /etc/apt/sources.list.d/proxmox.sources \
    && apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
         ca-certificates xorriso proxmox-auto-install-assistant \
    && rm -rf /var/lib/apt/lists/*

COPY --from=build /out/pvefleetctl /usr/local/bin/pvefleetctl
# Runs unprivileged; the ISOs are built in a temporary directory.
USER 65532:65532
WORKDIR /tmp
