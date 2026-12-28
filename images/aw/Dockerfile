# `aw` itself, for a fleet's server and its workers (RFC 0035). It has the
# `docker` command, with which a worker makes sandboxes in the Docker beside it.
# Build with: make aw-image
FROM docker:29-cli
COPY aw /usr/local/bin/aw
ENV AW_HOME=/var/lib/agent-workspace
RUN install -d -o 1000 -g 1000 $AW_HOME
# The user the agents' images have too, so both can write to a workspace.
USER 1000:1000
ENTRYPOINT ["aw"]
