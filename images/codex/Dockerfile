# Sandbox image with Codex (RFC 0038). Build with: make image (the build
# context is images/)
FROM node:22-slim

# python3 lets an agent run the Python scripts it writes, the language most
# agents reach for first when a task needs a script.
RUN apt-get update \
 && apt-get install -y --no-install-recommends git ripgrep ca-certificates curl iptables python3 \
 && rm -rf /var/lib/apt/lists/*

RUN npm install -g @openai/codex@0.180.0

# aw-codex writes Codex's settings for the session, then starts it.
COPY codex/aw-codex /usr/local/bin/aw-codex
RUN chmod 755 /usr/local/bin/aw-codex

# aw-tool calls the application's tool services (RFC 0013, RFC 0014), and
# writes Codex's settings. make image builds it from cmd/aw-tool.
COPY shared/aw-tool /usr/local/bin/aw-tool
RUN chmod 755 /usr/local/bin/aw-tool

# aw-shim holds the terminal of a shared session (RFC 0005).
COPY shared/aw-shim /usr/local/bin/aw-shim
RUN chmod 755 /usr/local/bin/aw-shim

# Run as the unprivileged node user; the workspace is mounted at /workspace.
USER node
WORKDIR /workspace
