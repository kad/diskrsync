BINARY := bin/diskrsync

.PHONY: build test lint snapshot clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BINARY) ./diskrsync

test:
	go test ./...

lint:
	go vet ./...
	golangci-lint run

# Build all release archives into dist/ without publishing.
snapshot:
	goreleaser release --snapshot --clean

clean:
	rm -rf bin dist
