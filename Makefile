.PHONY: build install test vet fmt check clean

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

build:
	go build -ldflags "$(LDFLAGS)" -o bin/slimulator ./cmd/slimulator

install: build
	install -m 0755 bin/slimulator $(HOME)/.local/bin/slimulator

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

check: fmt vet test build

clean:
	rm -rf bin
