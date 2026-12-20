# MCP_CODER: build, check and release targets. Run `make` or `make help`.
#
# Needs GNU make and a POSIX shell: Linux, macOS, WSL, or Git Bash / w64devkit
# on Windows. Nothing else is required beyond Go.
#
#   make build                    binary for this machine in build/
#   make build VERSION=v1.2.0     the same, with the version stamped in
#   make release VERSION=v1.2.0   all four targets in build/<target>/
#   make check                    everything CI checks, plus lint

GO      ?= go
BIN     := mcp-coder
PKG     := ./cmd/mcp-coder
OUT     := build
VERSION ?=
LDFLAGS := -s -w $(if $(VERSION),-X mcp_coder/internal/version.Version=$(VERSION),)
EXT     := $(if $(filter windows,$(shell $(GO) env GOOS)),.exe,)
GOLANGCI_LINT ?= $(shell command -v golangci-lint 2>/dev/null || echo $(HOME)/go/bin/golangci-lint)
TARGETS := windows-amd64 linux-amd64 macos-amd64 macos-arm64

.DEFAULT_GOAL := help
.PHONY: help build release $(TARGETS) test race vet fmt fmt-fix lint check hooks clean

help: ## Show this list
	@awk -F':.*## ' '/^[a-zA-Z_-]+:.*## /{printf "  %-9s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build for this machine into build/
	@mkdir -p $(OUT)
	CGO_ENABLED=0 $(GO) build -ldflags "$(LDFLAGS)" -o $(OUT)/$(BIN)$(EXT) $(PKG)
	@echo "  $(OUT)/$(BIN)$(EXT)"

# xbuild <dir> <GOOS> <GOARCH> <extension>. Builds are pure Go, so any host
# can cross-compile for any target.
xbuild = mkdir -p $(OUT)/$(1) && CGO_ENABLED=0 GOOS=$(2) GOARCH=$(3) $(GO) build -ldflags "$(LDFLAGS)" -o $(OUT)/$(1)/$(BIN)$(4) $(PKG) && echo "  $(OUT)/$(1)/$(BIN)$(4)"

release: clean $(TARGETS) ## Cross-compile Windows, Linux and macOS (Intel, Apple silicon) into build/<target>/

windows-amd64:
	@$(call xbuild,windows-amd64,windows,amd64,.exe)
linux-amd64:
	@$(call xbuild,linux-amd64,linux,amd64,)
macos-amd64:
	@$(call xbuild,macos-amd64,darwin,amd64,)
macos-arm64:
	@$(call xbuild,macos-arm64,darwin,arm64,)

test: ## Run the tests
	$(GO) test -count=1 ./...

race: ## Run the tests with the race detector (needs a C compiler)
	$(GO) test -race -count=1 ./...

vet: ## Run go vet
	$(GO) vet ./...

fmt: ## Fail if any file needs gofmt
	@out=$$(gofmt -l cmd internal); \
	if [ -n "$$out" ]; then echo "gofmt needs to run on:"; echo "$$out"; exit 1; fi

fmt-fix: ## Rewrite files with gofmt
	gofmt -w cmd internal

lint: ## Run golangci-lint (GOLANGCI_LINT=path to override)
	"$(GOLANGCI_LINT)" run ./...

check: fmt vet lint race ## Formatting, vet, lint and race tests

hooks: ## Enable the git hook that refuses .skills/ in a commit
	git config core.hooksPath .githooks

clean: ## Remove build/
	rm -rf $(OUT)
