# Base sandbox image with Claude Code. Build with: make image
FROM node:22-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends git ripgrep ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*

RUN npm install -g @anthropic-ai/claude-code

# Run as the unprivileged node user; the workspace is mounted at /workspace.
USER node
WORKDIR /workspace
