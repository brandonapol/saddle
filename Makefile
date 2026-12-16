SHELL := bash
.SHELLFLAGS = -e -o pipefail -c
.DEFAULT_GOAL := help

# Every recipe is one shell line, so this works on the GNU Make 3.81 macOS
# ships as well as on newer ones.

# Saddle starts turns inside agent worktrees. Don't let git's per-invocation
# environment point the recipes' git calls at the wrong checkout.
unexport GIT_DIR
unexport GIT_INDEX_FILE
unexport GIT_WORK_TREE
unexport GIT_PREFIX

GO    := $(or $(GO),$(shell command -v go))
GOBIN := $(or $(GOBIN),$(shell $(GO) env GOBIN 2>/dev/null))
GOBIN := $(or $(GOBIN),$(shell $(GO) env GOPATH 2>/dev/null)/bin)

BIN        := saddle
ENTRYPOINT := ./cmd/saddle

# The version is the git description of HEAD: a tag when one points at it,
# otherwise the last tag, the commits since and the commit
# (v0.1.0-123-gabc1234), with -dirty for uncommitted changes. A dev build
# never claims a tagged version. Override with VERSION=X.Y.Z. It is the
# binary's build id: `saddle version` prints it and the engine records it.
VERSION    := $(or $(VERSION),$(shell git describe --tags --always --dirty 2>/dev/null),dev)
GO_LDFLAGS := -ldflags "-X main.version=$(VERSION)"

GOLANGCI_LINT_VERSION ?= v2.14.0
GOVULNCHECK_VERSION   ?= v1.8.0
GO_TOOLCHAIN          := go$(shell awk '/^go /{print $$2}' go.mod)+auto

# go test's -timeout for each package's test binary.
TEST_TIMEOUT := $(or $(TEST_TIMEOUT),20m)

##@ Setup

.PHONY: setup
setup: setup/golangci-lint setup/govulncheck ## Install the dev tools make check and CI use
	@echo "Setup done. Next: make install"

.PHONY: setup/golangci-lint
setup/golangci-lint: ## Install golangci-lint (pinned via GOLANGCI_LINT_VERSION), built with go.mod's Go
	GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.PHONY: setup/govulncheck
setup/govulncheck: ## Install govulncheck (pinned via GOVULNCHECK_VERSION)
	GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

##@ Development

.PHONY: build
build: ## Build ./build/saddle
	@mkdir -p build
	$(GO) build $(GO_LDFLAGS) -o build/$(BIN) $(ENTRYPOINT)
	@echo "Built build/$(BIN) ($(VERSION))"

.PHONY: install
install: ## Install saddle into $GOBIN and put it on PATH (NO_PATH=1 leaves your shell config alone)
	@mkdir -p '$(GOBIN)'
	$(GO) build $(GO_LDFLAGS) -o '$(GOBIN)/$(BIN)' $(ENTRYPOINT)
	@echo "Installed $(GOBIN)/$(BIN) ($(VERSION))"
	@NO_PATH='$(NO_PATH)' ./scripts/install-path.sh '$(GOBIN)'

.PHONY: upgrade
upgrade: ## Fast-forward main from origin and reinstall (off main, just reinstalls)
	@./scripts/upgrade.sh

.PHONY: run
run: ## Run saddle from source (ARGS="status --json")
	@$(GO) run $(GO_LDFLAGS) $(ENTRYPOINT) $(ARGS)

.PHONY: clean
clean: ## Remove build artifacts (never touches .saddle/ state)
	rm -rf build coverage.out coverage.html

##@ Testing

.PHONY: test
test: ## Race tests: every package, the short soak and the guards (PKGS=./internal/core to pick some)
	$(GO) test -race -timeout $(TEST_TIMEOUT) $(or $(PKGS),./...)

.PHONY: test/scripts
test/scripts: ## Test the shell scripts (upgrade, install PATH, changelog, conventional commits)
	bash scripts/upgrade_test.sh
	bash scripts/install-path_test.sh
	bash scripts/changelog_test.sh
	bash scripts/conventional_test.sh

.PHONY: test/plugin
test/plugin: ## Validate the Claude Code plugin and the marketplace file (needs the claude CLI; no sign-in)
	@command -v claude >/dev/null 2>&1 || { echo "claude CLI not installed"; exit 1; }
	claude plugin validate plugin
	claude plugin validate .

.PHONY: soak
soak: ## The long soak: five seeds of a hundred tickets, as the nightly runs it (SOAK_SEED=n replays one seed)
	SOAK_LONG=1 $(GO) test -race -count=1 -timeout 60m -run TestSoak ./internal/soak

.PHONY: canary
canary: ## One real turn per signed-in agent CLI, and real worker and orchestrator turns. Spends quota; not run in CI
	SADDLE_CANARY=1 $(GO) test -count=1 -v -timeout 60m -run 'TestCanary|TestReal' ./internal/driver/... ./internal/engine

.PHONY: test/cover
test/cover: ## Run tests and write coverage.html
	$(GO) test -coverprofile=coverage.out -covermode=atomic ./...
	$(GO) tool cover -html=coverage.out -o coverage.html
	$(GO) tool cover -func=coverage.out | tail -1

##@ Code quality

.PHONY: check
check: check/format check/tidy check/vet test test/scripts check/lint ## Everything CI runs, bar govulncheck and the plugin (both need the network or a CLI)

.PHONY: check/format
check/format: ## Fail if any Go file needs gofmt
	@unformatted="$$(gofmt -s -l $$(git ls-files '*.go'))"; \
	if [ -n "$$unformatted" ]; then echo "These files need formatting (run 'make format'):"; echo "$$unformatted" | sed 's/^/  /'; exit 1; fi

.PHONY: check/tidy
check/tidy: ## Fail if go.mod or go.sum is not tidy
	@$(GO) mod tidy -diff >/dev/null 2>&1 || { echo "go.mod/go.sum are not tidy. Run 'make tidy'. Diff:"; $(GO) mod tidy -diff || true; exit 1; }

.PHONY: check/vet
check/vet: ## Run go vet
	$(GO) vet ./...

.PHONY: check/lint
check/lint: ## Run golangci-lint
	@command -v golangci-lint >/dev/null 2>&1 || { echo "golangci-lint is not installed. Run 'make setup/golangci-lint' first."; exit 1; }
	golangci-lint run ./...

.PHONY: check/vuln
check/vuln: ## Fail on reachable known vulnerabilities (govulncheck; needs the network, so NOT part of make check)
	@command -v govulncheck >/dev/null 2>&1 || { echo "govulncheck is not installed. Run 'make setup/govulncheck' first."; exit 1; }
	govulncheck ./...

.PHONY: format
format: ## Format Go code
	gofmt -s -w $$(git ls-files '*.go')

.PHONY: tidy
tidy: ## Tidy go.mod and go.sum
	$(GO) mod tidy

.PHONY: fix
fix: tidy format ## Tidy modules, format code and apply golangci-lint's fixes
	golangci-lint run --fix ./... || true

##@ Changelog

.PHONY: changelog
changelog: ## Add VERSION's section to CHANGELOG.md from the PRs merged since the last tag (make changelog VERSION=0.2.0)
	@if [ "$(origin VERSION)" = file ]; then echo "usage: make changelog VERSION=X.Y.Z"; exit 1; fi
	./scripts/changelog.sh --version 'v$(VERSION:v%=%)' --write

##@ Helpers

.PHONY: version
version: ## Print the version a build would stamp
	@echo "$(VERSION)"

.PHONY: help
help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} \
	    /^[a-zA-Z0-9_\/-]+:.*?##/ { printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2 } \
	    /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)
	@echo
