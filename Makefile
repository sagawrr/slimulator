.PHONY: build tiny debug install test bench vet fmt check clean

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

build:
	go build -trimpath -ldflags "-s -w $(LDFLAGS)" -o bin/slimulator ./cmd/slimulator

tiny:
	go build -trimpath -gcflags="all=-l" -ldflags "-s -w $(LDFLAGS)" -o bin/slimulator-tiny ./cmd/slimulator

debug:
	go build -ldflags "$(LDFLAGS)" -o bin/slimulator-debug ./cmd/slimulator

install: build
	mkdir -p "$(HOME)/.local/bin"
	install -m 0755 bin/slimulator "$(HOME)/.local/bin/slimulator"

test:
	go test ./...

bench: build
	wc -c bin/slimulator
	go test -run '^$$' -bench . -benchmem ./cmd/slimulator

vet:
	go vet ./...

fmt:
	gofmt -w .

check: fmt vet test build

clean:
	rm -rf bin
