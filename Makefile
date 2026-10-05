.PHONY: build test vet image edge-image prices clean

build:
	go build -o bin/aw ./cmd/aw

test:
	go test ./...

vet:
	go vet ./...

image: edge-image
	docker build -t agent-workspace/claude-code:latest -f images/claude-code/Dockerfile images
	docker build -t agent-workspace/opencode:latest -f images/opencode/Dockerfile images
	docker build -t agent-workspace/pi:latest -f images/pi/Dockerfile images

# The edge is this same binary, built for the Docker server's platform.
edge-image:
	CGO_ENABLED=0 GOOS=linux GOARCH=$$(docker version --format '{{.Server.Arch}}') go build -o images/edge/aw ./cmd/aw
	docker build -t agent-workspace/edge:latest images/edge

# The price table is a copy of agent-top's. Refresh it from a checkout beside this one.
AGENT_TOP ?= ../agent-top
prices:
	cp $(AGENT_TOP)/crates/agent-top-core/prices.toml internal/gateway/prices.toml

clean:
	rm -rf bin
