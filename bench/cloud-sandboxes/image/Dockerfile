# The machine of the trial: OpenCode, as images/opencode has it, with the
# trial's own helper as the first process. No secret goes in here: every
# sandbox is a copy of the one that AWS starts from this and freezes.
FROM public.ecr.aws/docker/library/node:22-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends git ripgrep ca-certificates curl iptables iproute2 python3 python3-pip \
 && rm -rf /var/lib/apt/lists/*
RUN npm install -g opencode-ai@1.18.34
COPY trial /usr/local/bin/trial
RUN chmod 755 /usr/local/bin/trial && mkdir -p /workspace && chown node:node /workspace
WORKDIR /workspace
# Root, so that it can run the agent as another user, who can neither stop it
# nor speak as it.
CMD ["trial", "helper"]
