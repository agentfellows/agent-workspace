# Sandbox image with goose (RFC 0030). Build with: make image (the build
# context is images/)
FROM debian:bookworm-slim

# python3 lets an agent run the Python scripts it writes, the language most
# agents reach for first when a task needs a script.
RUN apt-get update \
 && apt-get install -y --no-install-recommends git ripgrep ca-certificates curl iptables python3 \
 && rm -rf /var/lib/apt/lists/*

# goose's static (musl) Linux build, checked against the SHA-256 GitHub
# records for each release file; the release publishes no checksums of its
# own. A new version is taken only after the tool-list test passes on it.
ARG GOOSE_VERSION=1.63.0
ARG GOOSE_SHA256_ARM64=57a07d3ab07b18437fa2f85ad3a92157976564b6492f1e22bafcd494fa33bd77
ARG GOOSE_SHA256_AMD64=802eb4904901987f5e1729dcc71af9c40be4f4adc42c26d17b8f2551cb7d80f6
ARG TARGETARCH
RUN arch="${TARGETARCH:-$(dpkg --print-architecture)}" \
 && case "$arch" in \
      arm64) triple=aarch64; sum="$GOOSE_SHA256_ARM64" ;; \
      amd64) triple=x86_64; sum="$GOOSE_SHA256_AMD64" ;; \
      *) echo "no goose build for $arch" >&2; exit 1 ;; \
    esac \
 && file="goose-${triple}-unknown-linux-musl.tar.gz" \
 && cd /tmp \
 && curl -fsSLO "https://github.com/block/goose/releases/download/v${GOOSE_VERSION}/$file" \
 && echo "$sum  $file" | sha256sum -c - \
 && tar -xzf "$file" \
 && install -m 755 "$(find /tmp -maxdepth 2 -type f -name goose | head -1)" /usr/local/bin/goose \
 && rm -rf /tmp/* \
 && goose --version

# aw-goose writes goose's configuration for the session, then starts it.
COPY goose/aw-goose /usr/local/bin/aw-goose
RUN chmod 755 /usr/local/bin/aw-goose

# aw-tool calls the application's tool services (RFC 0013, RFC 0014), writes
# goose's configuration, and is goose's extension for read and a checked
# shell (RFC 0030). make image builds it from cmd/aw-tool.
COPY shared/aw-tool /usr/local/bin/aw-tool
RUN chmod 755 /usr/local/bin/aw-tool

# aw-shim holds the terminal of a shared session (RFC 0005).
COPY shared/aw-shim /usr/local/bin/aw-shim
RUN chmod 755 /usr/local/bin/aw-shim

# Run as an unprivileged user, as the other images do (uid 1000); the
# workspace is mounted at /workspace.
RUN useradd --create-home --uid 1000 agent
USER agent
WORKDIR /workspace
