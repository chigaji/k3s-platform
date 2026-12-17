GO ?= go
VERSION ?= dev
COMMIT ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null || printf unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(BUILD_DATE)

.PHONY: test build build-linux-amd64 build-linux-arm64 verify

test:
	GOMAXPROCS=2 $(GO) test -buildvcs=false ./...

build:
	CGO_ENABLED=0 $(GO) build -buildvcs=false -trimpath -ldflags '$(LDFLAGS)' -o bin/platform-cli ./cmd/platform-cli

build-linux-amd64:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GO) build -buildvcs=false -trimpath -ldflags '$(LDFLAGS)' -o dist/platform-cli-linux-amd64 ./cmd/platform-cli

build-linux-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -buildvcs=false -trimpath -ldflags '$(LDFLAGS)' -o dist/platform-cli-linux-arm64 ./cmd/platform-cli

verify: test build-linux-amd64 build-linux-arm64
	sha256sum dist/platform-cli-linux-amd64 dist/platform-cli-linux-arm64
