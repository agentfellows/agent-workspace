# Sandbox image with Claude Code. Build with: make image (the build context is images/)
#
# Its first part is images/base/Dockerfile, line for line, so that this file
# builds by itself. images_test.go fails when the two differ.
FROM node:22-slim AS base

# python3 lets an agent run the Python scripts it writes, the language most
# agents reach for first when a task needs a script.
RUN apt-get update \
 && apt-get install -y --no-install-recommends git ripgrep ca-certificates curl iptables python3 \
 && rm -rf /var/lib/apt/lists/*

# aw-tool calls the application's tool services, MCP servers, through the
# gateway (RFC 0013, RFC 0014). make image builds it from cmd/aw-tool.
COPY shared/aw-tool /usr/local/bin/aw-tool
RUN chmod 755 /usr/local/bin/aw-tool

# aw-shim holds the terminal of a shared session (RFC 0005).
COPY shared/aw-shim /usr/local/bin/aw-shim
RUN chmod 755 /usr/local/bin/aw-shim

# What starts pi, goose and Codex for a session, and OpenCode's checked shell
# (RFC 0028). They are small, and with them any agent we support can be added.
COPY pi/aw-pi /usr/local/bin/aw-pi
COPY goose/aw-goose /usr/local/bin/aw-goose
COPY codex/aw-codex /usr/local/bin/aw-codex
RUN chmod 755 /usr/local/bin/aw-pi /usr/local/bin/aw-goose /usr/local/bin/aw-codex
COPY opencode/opencode-shell.js /usr/local/lib/agent-workspace/opencode-shell.js
RUN chmod 644 /usr/local/lib/agent-workspace/opencode-shell.js

# Run as the unprivileged node user; the workspace is mounted at /workspace.
USER node
WORKDIR /workspace

# Up to here is the base, which is published. Claude Code is not open source,
# and Anthropic sets conditions on a product that preinstalls it, so no
# published image holds it. A released aw runs what follows on the user's
# machine, on the published base (RFC 0024, RFC 0039). It needs nothing from
# the build context. The install needs root; the agent runs as node.
FROM base
USER root
RUN npm install -g @anthropic-ai/claude-code@2.1.358
USER node
