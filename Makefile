VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null)
LDFLAGS := -s -w -X github.com/jdqniel/hook-replay/internal/cli.Version=$(VERSION)

.PHONY: build test lint check

build: ## Build bin/hook-replay
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/hook-replay ./cmd/hook-replay

test: ## Run all tests, including end-to-end, with the race detector
	go test -race ./...

lint: ## Check formatting and run static analysis
	@test -z "$$(gofmt -l .)" || { echo "run gofmt on:"; gofmt -l .; exit 1; }
	go vet ./...
	@if command -v golangci-lint >/dev/null; then golangci-lint run; \
	else echo "golangci-lint not installed, skipped (CI runs it)"; fi

check: lint test build ## Run before every commit

