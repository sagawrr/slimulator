.PHONY: build test vet fmt check clean

build:
	go build -o bin/slimulator ./cmd/slimulator

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

check: fmt vet test build

clean:
	rm -rf bin
