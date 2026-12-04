# harshedge: build, test and the end-to-end run on a local kind cluster.
#
#   make build test vet     the CLI and its tests, no cluster needed
#   make cluster-up         kind cluster "harshedge" with Chaos Mesh
#   make images             build both images and load them into the cluster
#   make e2e                baseline, naive and resilient runs of the
#                           model-update example, scored and compared
#   make cluster-down       delete the cluster

CLUSTER         ?= harshedge
COLLECTOR_IMAGE ?= harshedge/collector:0.2
EXAMPLE_IMAGE   ?= harshedge/model-update:0.1
AGENT_IMAGE     ?= harshedge/agent-loop:0.1
RIVA_IMAGE      ?= harshedge/riva:0.5.0
# The images run inside the Docker VM, whose CPU type may differ from make's.
IMAGE_ARCH      ?= $(shell docker version --format '{{.Server.Arch}}' 2>/dev/null)

.PHONY: build test test-example vet images images-agent cluster-up cluster-down e2e e2e-agent

build:
	go build -o bin/harshedge ./cmd/harshedge

test:
	go test ./...

# The example's own tests (Python 3.9 or later, standard library only).
test-example:
	cd examples/model-update && python3 -m unittest test_example

vet:
	go vet ./...

images:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(IMAGE_ARCH) go build -o bin/linux/harshedge ./cmd/harshedge
	docker build -q -f deploy/Dockerfile -t $(COLLECTOR_IMAGE) .
	docker build -q -t $(EXAMPLE_IMAGE) examples/model-update
	kind load docker-image $(COLLECTOR_IMAGE) $(EXAMPLE_IMAGE) --name $(CLUSTER)

cluster-up:
	CLUSTER=$(CLUSTER) deploy/cluster-up.sh

cluster-down:
	CLUSTER=$(CLUSTER) deploy/cluster-down.sh

e2e: build images
	CLUSTER=$(CLUSTER) COLLECTOR_IMAGE=$(COLLECTOR_IMAGE) EXAMPLE_IMAGE=$(EXAMPLE_IMAGE) deploy/e2e.sh

# The agent-loop example: the agent image and Riva from PyPI.
images-agent:
	docker build -q -t $(AGENT_IMAGE) examples/agent-loop
	docker build -q -f examples/agent-loop/Dockerfile.riva -t $(RIVA_IMAGE) examples/agent-loop
	kind load docker-image $(AGENT_IMAGE) $(RIVA_IMAGE) --name $(CLUSTER)

e2e-agent: build images images-agent
	CLUSTER=$(CLUSTER) COLLECTOR_IMAGE=$(COLLECTOR_IMAGE) AGENT_IMAGE=$(AGENT_IMAGE) RIVA_IMAGE=$(RIVA_IMAGE) examples/agent-loop/e2e.sh
