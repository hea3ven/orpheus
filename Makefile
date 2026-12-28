.PHONY: build test test-unit test-workflow test-adapter \
	build-unit-tests run-unit-tests \
	build-workflow-tests run-workflow-tests \
	build-adapter-tests run-adapter-tests \
	check-coverage \
	quality coverage fmt lint check sandbox sandbox-reset sandbox-clean

GO_TEST_COVERAGE_VERSION := v2.23.1
COVERAGE_MIN := 80
WORKFLOW_BUILD_TAG := workflow
WORKFLOW_TEST_PATTERN := ^TestIntegrationWorkflow
WORKFLOW_TEST_ARGS := -tags=$(WORKFLOW_BUILD_TAG) -run '$(WORKFLOW_TEST_PATTERN)'
ADAPTER_BUILD_TAG := adapter
ADAPTER_TEST_PATTERN := ^TestIntegration(AdapterContract|BinaryE2E)
ADAPTER_TEST_ARGS := -tags=$(ADAPTER_BUILD_TAG) -run '$(ADAPTER_TEST_PATTERN)'

build:
	go build ./cmd/orpheus

sandbox sandbox-reset sandbox-clean:
	@./scripts/sandbox.sh $@

# Unit tests are package-owned and pure in-memory: no installed Git, Beads, gh,
# Codex, or Pi executable is needed.
test-unit:
	go test ./...

# Kept for callers that used the original routine test command.
test: test-unit

# Workflow tests are strictly in-memory CLI journeys: only Go is needed.
test-workflow:
	go test $(WORKFLOW_TEST_ARGS) ./...

# Adapter tests exercise concrete host boundaries and compiled binaries.
test-adapter:
	@command -v git >/dev/null 2>&1 || { echo "Adapter tests require git; install Git or ensure git is on PATH." >&2; exit 1; }
	@command -v bd >/dev/null 2>&1 || { echo "Beads adapter tests require bd; install Beads or ensure bd is on PATH." >&2; exit 1; }
	go test $(ADAPTER_TEST_ARGS) ./...

build-unit-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for build-unit-tests" >&2; exit 2; }
	./scripts/test-lane.sh build unit "$(COVERAGE_DIR)"

run-unit-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for run-unit-tests" >&2; exit 2; }
	./scripts/test-lane.sh run unit "$(COVERAGE_DIR)"

build-workflow-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for build-workflow-tests" >&2; exit 2; }
	WORKFLOW_BUILD_TAG="$(WORKFLOW_BUILD_TAG)" WORKFLOW_TEST_PATTERN="$(WORKFLOW_TEST_PATTERN)" \
		./scripts/test-lane.sh build workflow "$(COVERAGE_DIR)"

run-workflow-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for run-workflow-tests" >&2; exit 2; }
	WORKFLOW_TEST_PATTERN="$(WORKFLOW_TEST_PATTERN)" \
		./scripts/test-lane.sh run workflow "$(COVERAGE_DIR)"

build-adapter-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for build-adapter-tests" >&2; exit 2; }
	ADAPTER_BUILD_TAG="$(ADAPTER_BUILD_TAG)" ADAPTER_TEST_PATTERN="$(ADAPTER_TEST_PATTERN)" \
		./scripts/test-lane.sh build adapter "$(COVERAGE_DIR)"

run-adapter-tests:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for run-adapter-tests" >&2; exit 2; }
	ADAPTER_TEST_PATTERN="$(ADAPTER_TEST_PATTERN)" \
		./scripts/test-lane.sh run adapter "$(COVERAGE_DIR)"

check-coverage:
	@test -n "$(COVERAGE_DIR)" || { echo "Supply COVERAGE_DIR=<dir> for check-coverage" >&2; exit 2; }
	GO_TEST_COVERAGE_VERSION="$(GO_TEST_COVERAGE_VERSION)" \
		./scripts/test-lane.sh coverage "$(COVERAGE_DIR)" "$(COVERAGE_MIN)" workflow adapter

# quality compiles and runs each lane once and enforces the combined
# workflow + adapter repository coverage minimum.
quality:
	@dir="$$(mktemp -d)"; \
	trap 'rm -rf "$$dir"' EXIT; \
	status=0; \
	( $(MAKE) --no-print-directory build-unit-tests COVERAGE_DIR="$$dir" && \
	  $(MAKE) --no-print-directory run-unit-tests COVERAGE_DIR="$$dir" ) || status=1; \
	workflow_ok=0; \
	( $(MAKE) --no-print-directory build-workflow-tests COVERAGE_DIR="$$dir" && \
	  $(MAKE) --no-print-directory run-workflow-tests COVERAGE_DIR="$$dir" ) && workflow_ok=1 || status=1; \
	adapter_ok=0; \
	( $(MAKE) --no-print-directory build-adapter-tests COVERAGE_DIR="$$dir" && \
	  $(MAKE) --no-print-directory run-adapter-tests COVERAGE_DIR="$$dir" ) && adapter_ok=1 || status=1; \
	if [ "$$workflow_ok" -eq 1 ] && [ "$$adapter_ok" -eq 1 ]; then \
	  $(MAKE) --no-print-directory check-coverage COVERAGE_DIR="$$dir" || status=1; \
	fi; \
	exit $$status

# Kept for callers that used the original coverage command.
coverage: quality

fmt:
	go fmt ./...

lint:
	golangci-lint run ./...

check: fmt quality lint build
