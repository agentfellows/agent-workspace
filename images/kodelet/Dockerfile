# Sandbox image with Kodelet (RFC 0021). Build with: make image (the build
# context is images/)
FROM debian:bookworm-slim

# python3 lets an agent run the Python scripts it writes, the language most
# agents reach for first when a task needs a script.
RUN apt-get update \
 && apt-get install -y --no-install-recommends git ripgrep ca-certificates curl iptables jq python3 \
 && rm -rf /var/lib/apt/lists/*

# Kodelet from its Debian package, checked against the release's own
# checksums. The package carries the ripgrep and fd Kodelet's search tools
# use, in /usr/libexec/kodelet; without them Kodelet fetches its own from
# GitHub at start, a call the edge refuses.
ARG KODELET_VERSION=0.8.33-beta
ARG TARGETARCH
RUN arch="${TARGETARCH:-$(dpkg --print-architecture)}" \
 && deb="kodelet_${KODELET_VERSION}_linux_${arch}.deb" \
 && base="https://github.com/jingkaihe/kodelet/releases/download/v${KODELET_VERSION}" \
 && cd /tmp \
 && curl -fsSLO "$base/$deb" \
 && curl -fsSLO "$base/checksums.txt" \
 && grep " $deb\$" checksums.txt | sha256sum -c - \
 && dpkg -i "$deb" \
 && rm -f "$deb" checksums.txt

# aw-kodelet writes Kodelet's model profile for the session, then starts it.
COPY kodelet/aw-kodelet /usr/local/bin/aw-kodelet
RUN chmod 755 /usr/local/bin/aw-kodelet

# aw-tool calls the application's tool services, MCP servers, through the
# gateway (RFC 0013, RFC 0014). make image builds it from cmd/aw-tool.
COPY shared/aw-tool /usr/local/bin/aw-tool
RUN chmod 755 /usr/local/bin/aw-tool

# aw-shim holds the terminal of a shared session (RFC 0005).
COPY shared/aw-shim /usr/local/bin/aw-shim
RUN chmod 755 /usr/local/bin/aw-shim

# The checked shell, the one extension allowed when a session checks its
# commands (RFC 0028).
COPY kodelet/extensions /usr/local/lib/agent-workspace/kodelet-extensions
RUN chmod -R a+rX,go-w /usr/local/lib/agent-workspace

# Run as an unprivileged user, as the other images do (uid 1000); the
# workspace is mounted at /workspace.
RUN useradd --create-home --uid 1000 agent
USER agent
WORKDIR /workspace
