# Image for the harshedge binary. On the cluster it runs as the collector.
#
# The binary is built on the host (standard library only, so a static build
# needs no toolchain in the image):
#
#   CGO_ENABLED=0 GOOS=linux GOARCH=<arch> go build -o bin/linux/harshedge ./cmd/harshedge
#   docker build -f deploy/Dockerfile -t harshedge/collector:0.2 .
#
# "make images" does both. busybox gives the pod a shell and the ip command
# the MTU init container needs.
FROM busybox:1.38
COPY bin/linux/harshedge /harshedge
ENTRYPOINT ["/harshedge"]
CMD ["collector", "-listen", "0.0.0.0:8080", "-out", "/data/records.jsonl"]
