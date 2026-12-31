.PHONY: api build test vet image edge-image aw-image aw-tool aw-shim embed image-apple prices clean

build:
	go build -o bin/aw ./cmd/aw
	go build -o bin/aw-tool ./cmd/aw-tool
	go build -o bin/aw-shim ./cmd/aw-shim

test:
	go test ./...

vet:
	go vet ./...

image: edge-image aw-tool aw-shim
	docker build -t agent-workspace/claude-code:latest -f images/claude-code/Dockerfile images
	docker build -t agent-workspace/opencode:latest -f images/opencode/Dockerfile images
	docker build -t agent-workspace/pi:latest -f images/pi/Dockerfile images
	docker build -t agent-workspace/kodelet:latest -f images/kodelet/Dockerfile images
	docker build -t agent-workspace/goose:latest -f images/goose/Dockerfile images
	docker build -t agent-workspace/codex:latest -f images/codex/Dockerfile images

# The edge is this same binary, built for the Docker server's platform.
edge-image:
	CGO_ENABLED=0 GOOS=linux GOARCH=$$(docker version --format '{{.Server.Arch}}') go build -o images/edge/aw ./cmd/aw
	docker build -t agent-workspace/edge:latest images/edge

# aw in an image of its own, for a fleet on Kubernetes (docs/fleet.md).
aw-image:
	CGO_ENABLED=0 GOOS=linux GOARCH=$$(docker version --format '{{.Server.Arch}}') go build -trimpath -ldflags='-s -w' -o images/aw/aw ./cmd/aw
	docker build -t agent-workspace/aw:latest images/aw

# aw-tool goes into every sandbox image, built for the Docker server's platform.
aw-tool:
	CGO_ENABLED=0 GOOS=linux GOARCH=$$(docker version --format '{{.Server.Arch}}') go build -trimpath -ldflags='-s -w' -o images/shared/aw-tool ./cmd/aw-tool

# aw-shim too: it holds a shared session's terminal (RFC 0005).
aw-shim:
	CGO_ENABLED=0 GOOS=linux GOARCH=$$(docker version --format '{{.Server.Arch}}') go build -trimpath -ldflags='-s -w' -o images/shared/aw-shim ./cmd/aw-shim

# What is the same in every language: docs/openapi.json, and the types of the
# TypeScript and Python SDKs. They come from sdk/go/types.go.
api:
	go run ./internal/apigen

# The page of a shared session, compiled from TypeScript into the files aw
# serves. The result is committed, so building aw needs no Node.
embed:
	cd sdk/embed && npm ci --ignore-scripts && npm run build

# The same images in Apple's image store, for --sandbox=apple (macOS 26 on
# Apple silicon), built by Apple's own builder: its store is apart from
# Docker's, and Docker is not needed.
image-apple:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o images/edge/aw ./cmd/aw
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o images/shared/aw-tool ./cmd/aw-tool
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o images/shared/aw-shim ./cmd/aw-shim
	container build -t agent-workspace/edge:latest images/edge
	container build -t agent-workspace/claude-code:latest -f images/claude-code/Dockerfile images
	container build -t agent-workspace/opencode:latest -f images/opencode/Dockerfile images
	container build -t agent-workspace/pi:latest -f images/pi/Dockerfile images
	container build -t agent-workspace/kodelet:latest -f images/kodelet/Dockerfile images
	container build -t agent-workspace/goose:latest -f images/goose/Dockerfile images
	container build -t agent-workspace/codex:latest -f images/codex/Dockerfile images

# The price table is a copy of agent-top's. Refresh it from a checkout beside this one.
AGENT_TOP ?= ../agent-top
prices:
	cp $(AGENT_TOP)/crates/agent-top-core/prices.toml internal/gateway/prices.toml

clean:
	rm -rf bin
