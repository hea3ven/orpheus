.PHONY: build test test-unit test-integration \
	build-unit-tests run-unit-tests check-unit-coverage \
	build-integration-tests run-integration-tests check-integration-coverage \
	quality coverage fmt lint check sandbox sandbox-reset sandbox-clean

GO_TEST_COVERAGE_VERSION := v2.23.1
UNIT_COVERAGE_MIN := 41
INTEGRATION_COVERAGE_MIN := 75
INTEGRATION_BUILD_TAG := integration
INTEGRATION_TEST_PATTERN := ^TestIntegration
INTEGRATION_TEST_ARGS := -tags=$(INTEGRATION_BUILD_TAG) -run '$(INTEGRATION_TEST_PATTERN)'

build:
	go build ./cmd/orpheus

sandbox sandbox-reset sandbox-clean:
	@./scripts/sandbox.sh $@

# Unit tests are package-owned and hermetic: no installed Git, Beads, gh,
# Codex, or Pi executable is needed.
test-unit:
	go test ./...

# Kept for callers that used the original routine test command.
test: test-unit

test-integration:
	@command -v bd >/dev/null 2>&1 || { echo "Beads integration tests require bd; install Beads or ensure bd is on PATH." >&2; exit 1; }
	go test $(INTEGRATION_TEST_ARGS) ./...

build-unit-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for build-unit-tests" >&2; exit 2; }
	./scripts/test-lane.sh build unit "$(COVERAGE_DIR)"

run-unit-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for run-unit-tests" >&2; exit 2; }
	./scripts/test-lane.sh run unit "$(COVERAGE_DIR)"

check-unit-coverage:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for check-unit-coverage" >&2; exit 2; }
	GO_TEST_COVERAGE_VERSION="$(GO_TEST_COVERAGE_VERSION)" ./scripts/test-lane.sh coverage unit "$(COVERAGE_DIR)" "$(UNIT_COVERAGE_MIN)"

build-integration-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for build-integration-tests" >&2; exit 2; }
	INTEGRATION_BUILD_TAG="$(INTEGRATION_BUILD_TAG)" INTEGRATION_TEST_PATTERN="$(INTEGRATION_TEST_PATTERN)" \
		./scripts/test-lane.sh build integration "$(COVERAGE_DIR)"

run-integration-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for run-integration-tests" >&2; exit 2; }
	INTEGRATION_TEST_PATTERN="$(INTEGRATION_TEST_PATTERN)" \
		./scripts/test-lane.sh run integration "$(COVERAGE_DIR)"

check-integration-coverage:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for check-integration-coverage" >&2; exit 2; }
	GO_TEST_COVERAGE_VERSION="$(GO_TEST_COVERAGE_VERSION)" ./scripts/test-lane.sh coverage integration "$(COVERAGE_DIR)" "$(INTEGRATION_COVERAGE_MIN)"

# quality compiles and runs each lane once and enforces repository coverage minimums.
quality:
	@dir="$$(mktemp -d)"; \
	trap 'rm -rf "$$dir"' EXIT; \
	status=0; \
	( $(MAKE) --no-print-directory build-unit-tests COVERAGE_DIR="$$dir" && \
	  $(MAKE) --no-print-directory run-unit-tests COVERAGE_DIR="$$dir" && \
	  $(MAKE) --no-print-directory check-unit-coverage COVERAGE_DIR="$$dir" ) || status=1; \
	( $(MAKE) --no-print-directory build-integration-tests COVERAGE_DIR="$$dir" && \
	  $(MAKE) --no-print-directory run-integration-tests COVERAGE_DIR="$$dir" && \
	  $(MAKE) --no-print-directory check-integration-coverage COVERAGE_DIR="$$dir" ) || status=1; \
	exit $$status

# Kept for callers that used the original coverage command.
coverage: quality

fmt:
	go fmt ./...

lint:
	golangci-lint run ./...

check: fmt quality lint build
