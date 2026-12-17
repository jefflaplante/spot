BINARY := spot
PKG    := ./cmd/spot

# Version metadata baked into the binary via -ldflags. Override on the
# command line if the git context isn't available (e.g. tarball build).
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

PREFIX := $(HOME)/.local
BINDIR := $(PREFIX)/bin

GOFLAGS  ?=
LDFLAGS  ?= -s -w \
            -X main.version=$(VERSION) \
            -X main.commit=$(COMMIT) \
            -X main.buildDate=$(BUILD_DATE)

.PHONY: all build install uninstall test test-race vet fmt fmt-check staticcheck ci tidy clean help

all: build

build: ## Build the spot binary
	go build $(GOFLAGS) -ldflags '$(LDFLAGS)' -o $(BINARY) $(PKG)

install: build ## Build and install to $(BINDIR) [default: ~/.local/bin]
	install -d $(BINDIR)
	install -m 755 $(BINARY) $(BINDIR)/$(BINARY)
	@echo "Installed $(BINARY) to $(BINDIR)/$(BINARY)"

uninstall: ## Remove the installed binary
	rm -f $(BINDIR)/$(BINARY)
	@echo "Removed $(BINDIR)/$(BINARY)"

test: ## Run all tests
	go test ./... -count=1

test-race: ## Run all tests with the race detector
	go test ./... -race -count=1

vet: ## Run go vet
	go vet ./...

fmt: ## Format the code
	gofmt -w .

fmt-check: ## Fail when any file is not gofmt-formatted
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

STATICCHECK_VERSION := v0.8.2

staticcheck: ## Run staticcheck (pinned version)
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

ci: build fmt-check vet staticcheck test-race ## Everything the CI workflow runs

tidy: ## Tidy go.mod
	go mod tidy

clean: ## Remove build artifacts
	rm -f $(BINARY)

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'
