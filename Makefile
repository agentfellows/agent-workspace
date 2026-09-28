.PHONY: build test vet image clean

build:
	go build -o bin/aw ./cmd/aw

test:
	go test ./...

vet:
	go vet ./...

image:
	docker build -t agent-workspace/claude-code:latest images/claude-code

clean:
	rm -rf bin
