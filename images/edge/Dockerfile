# The session edge: a sandbox's only way out. Build with: make edge-image
# The binary is `aw` built for Linux; it runs as `aw edge`.
FROM scratch
COPY aw /aw
# Non-root, with nothing else in the image.
USER 65532:65532
ENTRYPOINT ["/aw", "edge"]
