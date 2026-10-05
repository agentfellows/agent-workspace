# Base sandbox image with Claude Code. Build with: make image (the build context is images/)
FROM node:22-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends git ripgrep ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*

RUN npm install -g @anthropic-ai/claude-code

# aw-tool calls the application's tool services through the gateway (RFC 0013).
COPY shared/aw-tool /usr/local/bin/aw-tool
RUN chmod 755 /usr/local/bin/aw-tool

# Run as the unprivileged node user; the workspace is mounted at /workspace.
USER node
WORKDIR /workspace
