.PHONY: build test vet image prices clean

build:
	go build -o bin/aw ./cmd/aw

test:
	go test ./...

vet:
	go vet ./...

image:
	docker build -t agent-workspace/claude-code:latest images/claude-code

# The price table is a copy of agent-top's. Refresh it from a checkout beside this one.
AGENT_TOP ?= ../agent-top
prices:
	cp $(AGENT_TOP)/crates/agent-top-core/prices.toml internal/gateway/prices.toml

clean:
	rm -rf bin
