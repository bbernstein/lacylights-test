# LacyLights Test Suite Makefile

GO := go
GOFLAGS := -v

# Server URLs
GO_SERVER_URL ?= http://localhost:4001/graphql

# Art-Net settings (standard port 6454, localhost for testing)
ARTNET_LISTEN_PORT ?= 6454

# Contract packages that need Art-Net output from the server (defined once, here).
ARTNET_CONTRACT_PKGS := ./contracts/dmx/... ./contracts/fade/... ./contracts/effects/...
# Every other contract package, found with go list, so a new package runs in test-ci automatically.
# Recursive (=) so go list runs only when a target uses it.
CI_CONTRACT_PKGS = $(filter-out $(shell $(GO) list $(ARTNET_CONTRACT_PKGS)),$(shell $(GO) list ./contracts/...))

.PHONY: all build clean test test-ci test-all test-workflows test-pkg check-workflow-drift test-contracts test-contracts-go \
        test-dmx test-fade test-effects test-artnet test-preview test-settings test-undo test-dataexport lint help deps \
        start-go-server stop-go-server wait-for-server test-load run-load-tests \
        e2e e2e-ui e2e-setup e2e-headed list-ci-contracts list-artnet-contracts

# =============================================================================
# DEFAULT TARGET
# =============================================================================

all: deps lint test

# =============================================================================
# DEPENDENCIES
# =============================================================================

## deps: Download and tidy dependencies
deps:
	@echo "Downloading dependencies..."
	$(GO) mod download
	$(GO) mod tidy

# =============================================================================
# BUILD
# =============================================================================

## build: Build test binaries
build:
	@echo "Building test binaries..."
	$(GO) build $(GOFLAGS) ./...

## clean: Remove build artifacts
clean:
	@echo "Cleaning..."
	$(GO) clean -testcache

# =============================================================================
# CONTRACT TESTS
# =============================================================================

## test-contracts: Run API contract tests against Go server
test-contracts: test-contracts-go

## test-contracts-go: Run API contract tests against Go server
test-contracts-go:
	@echo "Running contract tests against Go server..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) $(GO) test $(GOFLAGS) ./contracts/api/...

# =============================================================================
# DMX BEHAVIOR TESTS
# =============================================================================

## test-dmx: Run DMX behavior tests (requires Art-Net enabled)
test-dmx:
	@echo "Running DMX behavior tests..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) ARTNET_LISTEN_PORT=$(ARTNET_LISTEN_PORT) \
		$(GO) test $(GOFLAGS) ./contracts/dmx/...

# =============================================================================
# FADE TESTS
# =============================================================================

## test-fade: Run fade behavior tests
test-fade:
	@echo "Running fade behavior tests..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) ARTNET_LISTEN_PORT=$(ARTNET_LISTEN_PORT) ARTNET_BROADCAST=127.0.0.1 \
		$(GO) test $(GOFLAGS) ./contracts/fade/...

# =============================================================================
# EFFECTS TESTS
# =============================================================================

## test-effects: Run FX Engine effects contract tests
test-effects:
	@echo "Running effects contract tests..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) ARTNET_LISTEN_PORT=$(ARTNET_LISTEN_PORT) ARTNET_BROADCAST=127.0.0.1 \
		$(GO) test $(GOFLAGS) ./contracts/effects/...

# =============================================================================
# ART-NET CONTRACT TESTS (dmx, fade, effects together)
# =============================================================================

## test-artnet: Run ARTNET_CONTRACT_PKGS; needs a server with Art-Net on, broadcasting to 127.0.0.1; fails on any skipped test
test-artnet:
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) ARTNET_LISTEN_PORT=$(ARTNET_LISTEN_PORT) GO=$(GO) ./scripts/run-artnet-contracts.sh $(ARTNET_CONTRACT_PKGS)

# =============================================================================
# PREVIEW TESTS
# =============================================================================

## test-preview: Run preview mode tests
test-preview:
	@echo "Running preview mode tests..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) $(GO) test $(GOFLAGS) ./contracts/preview/...

# =============================================================================
# SETTINGS TESTS
# =============================================================================

## test-settings: Run settings contract tests
test-settings:
	@echo "Running settings contract tests..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) $(GO) test $(GOFLAGS) ./contracts/settings/...

# =============================================================================
# UNDO/REDO TESTS
# =============================================================================

## test-undo: Run undo/redo contract tests
test-undo:
	@echo "Running undo/redo contract tests..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) $(GO) test $(GOFLAGS) ./contracts/undo/...

# =============================================================================
# DATA EXPORT TESTS
# =============================================================================

## test-dataexport: Run CSV/XLSX data export contract tests
test-dataexport:
	@echo "Running data export contract tests..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) $(GO) test $(GOFLAGS) ./contracts/dataexport/...

# =============================================================================
# INTEGRATION TESTS
# =============================================================================

## test-integration: Run integration tests
test-integration:
	@echo "Running integration tests..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) $(GO) test $(GOFLAGS) ./integration/...

## test-distribution: Run S3 distribution tests
test-distribution:
	@echo "Running S3 distribution tests..."
	$(GO) test $(GOFLAGS) -run "TestLatestJSON|TestBinaryDownload|TestChecksum|TestBinaryExecutable|TestVersionConsistency|TestAllPlatformsAvailable|TestDistributionCDN" ./integration/...

# =============================================================================
# ALL TESTS
# =============================================================================

## test: Run all tests against Go server (serial to avoid resource contention)
## Requires: Server running with Art-Net enabled (ARTNET_BROADCAST=127.0.0.1)
test:
	@echo "Running all tests (requires server with Art-Net on 127.0.0.1:$(ARTNET_LISTEN_PORT))..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) ARTNET_LISTEN_PORT=$(ARTNET_LISTEN_PORT) ARTNET_BROADCAST=127.0.0.1 \
		$(GO) test $(GOFLAGS) -p 1 ./contracts/...

## test-ci: Run tests suitable for CI (no Art-Net, no S3 distribution)
## Runs every contract package except ARTNET_CONTRACT_PKGS (those need Art-Net packet capture)
test-ci:
	@echo "Running CI-safe tests (no Art-Net required)..."
	@# All suites always run, and the target fails if any does, so none can hide another.
	@# The workflow tests and the pkg/ unit tests need no server.
	@# GRAPHQL_ENDPOINT is cleared for the pkg/ tests: the pkg/graphql tests check the default endpoint.
	@# The pkg/ tests use -race, which needs cgo and a C compiler (Xcode command line tools on macOS); CI has both.
	@# If go list finds no contract packages, fail instead of passing with nothing run.
	status=0; \
	$(GO) test $(GOFLAGS) -count=1 ./integration/workflows/... || status=1; \
	GRAPHQL_ENDPOINT= $(GO) test $(GOFLAGS) -race -count=1 ./pkg/... || status=1; \
	$(if $(strip $(CI_CONTRACT_PKGS)),GRAPHQL_ENDPOINT=$(GO_SERVER_URL) SKIP_FADE_TESTS=1 \
		$(GO) test $(GOFLAGS) -p 1 $(CI_CONTRACT_PKGS) || status=1;,echo "test-ci: no contract packages found (go list failed?)" >&2; status=1;) \
	exit $$status

## list-ci-contracts: Print the contract packages test-ci runs, one import path per line
list-ci-contracts:
	@printf '%s\n' $(CI_CONTRACT_PKGS)

## list-artnet-contracts: Print the contract packages that need Art-Net, one import path per line
list-artnet-contracts:
	@$(GO) list $(ARTNET_CONTRACT_PKGS)

## test-workflows: Test CI workflow shell and tooling (inline review setup step, Art-Net job) — no server
test-workflows:
	$(GO) test $(GOFLAGS) -count=1 ./integration/workflows/...

## test-pkg: Unit tests for the shared pkg/ helpers (no server; -race, so it needs cgo and a C compiler)
test-pkg:
	@# GRAPHQL_ENDPOINT is cleared: the pkg/graphql tests check the default endpoint.
	@# -race needs cgo and a C compiler (Xcode command line tools on macOS); CI has both.
	GRAPHQL_ENDPOINT= $(GO) test $(GOFLAGS) -race -count=1 ./pkg/...

## check-workflow-drift: Local, strict check that sibling repos have an identical claude-inline-review.yml
# Compares origin/main copies with this repo's (fetch all repos first). The known repos (go, fe, mcp, rpi,
# terraform, mac) must have an identical copy if checked out. Other lacylights checkouts, including the docs
# repo, are compared only if they have a copy. Repos that aren't checked out are listed as not checked.
check-workflow-drift:
	@# -count=1: the check reads git, which go test's cache can't see.
	INLINE_REVIEW_DRIFT_CHECK=1 $(GO) test $(GOFLAGS) -count=1 -run TestWorkflowIdenticalAcrossRepos ./integration/workflows/...

## test-all: Run all tests including integration tests
test-all:
	@echo "Running all tests including integration..."
	@# The pkg/ unit tests run through test-pkg, which clears GRAPHQL_ENDPOINT (the pkg/graphql
	@# tests check the default endpoint). Only the module's top-level pkg/ tree is left out of the
	@# first part, because that is exactly what test-pkg runs. Both parts always run; the target
	@# fails if either does.
	status=0; \
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) ARTNET_LISTEN_PORT=$(ARTNET_LISTEN_PORT) \
		$(GO) test $(GOFLAGS) -p 1 $$($(GO) list ./... | grep -v '^github.com/bbernstein/lacylights-test/pkg/') || status=1; \
	$(MAKE) test-pkg || status=1; \
	exit $$status

# =============================================================================
# LINT
# =============================================================================

## lint: Run linters
lint:
	@echo "Running linters..."
	@if command -v golangci-lint > /dev/null; then \
		golangci-lint run ./...; \
	else \
		echo "golangci-lint not installed. Running go vet..."; \
		$(GO) vet ./...; \
	fi

# =============================================================================
# HELP
# =============================================================================

## help: Show this help message
help:
	@echo "LacyLights Test Suite"
	@echo ""
	@echo "Usage: make [target]"
	@echo ""
	@echo "Targets:"
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## /  /'
	@echo ""
	@echo "Environment Variables:"
	@echo "  GO_SERVER_URL      Go server endpoint (default: http://localhost:4001/graphql)"
	@echo "  ARTNET_LISTEN_PORT Art-Net UDP port (default: 6454)"
	@echo "  GO_SERVER_DIR      Path to lacylights-go repo (default: ../lacylights-go)"
	@echo ""
	@echo "Test targets:"
	@echo "  test      - Run all contract tests (requires server with Art-Net on localhost)"
	@echo "  test-ci   - Run CI-safe tests (no Art-Net capture required)"
	@echo "  test-artnet - Run Art-Net contract tests (server broadcasting to 127.0.0.1); fails on any skip"
	@echo "  test-all  - Run all tests including integration tests"

# =============================================================================
# GO SERVER MANAGEMENT
# =============================================================================

GO_SERVER_DIR ?= ../lacylights-go
GO_SERVER_PORT ?= 4001
GO_SERVER_DB ?= file:./test.db

## start-go-server: Start the Go server in background with fresh test database
start-go-server:
	@echo "Starting Go server on port $(GO_SERVER_PORT)..."
	@lsof -ti:$(GO_SERVER_PORT) | xargs kill -9 2>/dev/null || true
	@rm -f $(GO_SERVER_DIR)/test.db 2>/dev/null || true
	@cd $(GO_SERVER_DIR) && \
		DATABASE_URL="$(GO_SERVER_DB)" PORT=$(GO_SERVER_PORT) ARTNET_BROADCAST=127.0.0.1 ARTNET_PORT=$(ARTNET_LISTEN_PORT) go run ./cmd/server > /tmp/lacylights-go-server.log 2>&1 &
	@sleep 1
	@$(MAKE) wait-for-server
	@echo "Go server started. Logs at /tmp/lacylights-go-server.log"

## stop-go-server: Stop the Go server
stop-go-server:
	@echo "Stopping Go server on port $(GO_SERVER_PORT)..."
	@lsof -ti:$(GO_SERVER_PORT) | xargs kill -9 2>/dev/null || true
	@echo "Server stopped."

## wait-for-server: Wait for Go server to be ready (max 30 seconds)
wait-for-server:
	@echo "Waiting for server to be ready..."
	@for i in $$(seq 1 30); do \
		if curl -sf http://localhost:$(GO_SERVER_PORT)/graphql -X POST \
			-H "Content-Type: application/json" \
			-d '{"query":"{ __typename }"}' > /dev/null 2>&1; then \
			echo "Server ready!"; \
			exit 0; \
		fi; \
		sleep 1; \
	done; \
	echo "Server not ready after 30 seconds"; \
	exit 1

# =============================================================================
# LOAD TESTS
# =============================================================================

## test-load: Run 4-universe load tests (2048 channels)
test-load:
	@echo "Running 4-universe load tests..."
	GRAPHQL_ENDPOINT=$(GO_SERVER_URL) $(GO) test $(GOFLAGS) -timeout 180s \
		-run "TestFadeAllChannels4Universes|TestFadeUpAllChannels4Universes" ./contracts/fade/...

## run-load-tests: Start server, run load tests, then stop server
run-load-tests: start-go-server
	@echo ""
	@echo "Running load tests..."
	@GRAPHQL_ENDPOINT=$(GO_SERVER_URL) $(GO) test $(GOFLAGS) -timeout 180s \
		-run "TestFadeAllChannels4Universes|TestFadeUpAllChannels4Universes" ./contracts/fade/... || \
		($(MAKE) stop-go-server && exit 1)
	@$(MAKE) stop-go-server
	@echo ""
	@echo "Load tests completed successfully!"

# =============================================================================
# E2E TESTS (Playwright)
# =============================================================================

## e2e-setup: Install Playwright dependencies
e2e-setup:
	@echo "Setting up Playwright E2E tests..."
	@cd e2e && npm install && npx playwright install chromium
	@echo "E2E setup complete!"

## e2e: Run Playwright E2E tests (starts backend and frontend automatically)
e2e: e2e-setup
	@echo "Running Playwright E2E tests..."
	@cd e2e && npm test

## e2e-ui: Run E2E tests with Playwright UI (for debugging)
e2e-ui: e2e-setup
	@echo "Running E2E tests with Playwright UI..."
	@cd e2e && npm run test:ui

## e2e-headed: Run E2E tests in headed browser mode
e2e-headed: e2e-setup
	@echo "Running E2E tests in headed mode..."
	@cd e2e && npm run test:headed

## e2e-debug: Run E2E tests in debug mode
e2e-debug: e2e-setup
	@echo "Running E2E tests in debug mode..."
	@cd e2e && npm run test:debug
