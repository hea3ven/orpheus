# Testing

Orpheus separates tests by behavioral scope, not by speed or whether a test writes to disk.

## Commands

- `make test-unit` runs the explicit unit lane.
- `make test` is a compatibility alias for `make test-unit`.
- `make test-integration` runs the integration lane only.
- `make quality` compiles and runs each lane once and enforces repository-level coverage minimums (41% unit, 75% integration) with `go-test-coverage`.
- `make coverage` is a compatibility alias for `make quality`.
- `make lint` runs `golangci-lint` directly with `.golangci.yml`.
- `make check` formats code, runs `make quality`, lints, and builds the CLI. Each test lane runs only once.

## Test value and ownership

**Start with what must be true. What could go wrong, and which assertion would catch it?**
Choose the simplest test that can distinguish the right outcome from that failure:

| If the question is about… | Test it by… |
|---|---|
| A rule, calculation, parser, or projection | Calling the owning package with inputs that distinguish the cases. For an interrupted reviewer, pass recorded history to the projection rather than launching a reviewer. |
| What happens when an operator runs a command | Running the in-process CLI with memory-backed stores and in-memory collaborators. Check what it reports, what persisted, what it passed across collaborator seams, or what happens on the next invocation. |
| Behavior that depends on a filesystem, SQLite, session logs, OS paths, Git, Beads, or a child process | Calling the owning package's unit test or concrete adapter directly. To test task ID discovery, create filenames in a real directory; their contents need not be valid task records. |
| Compilation, startup, exit handling, or recursive CLI calls | Running the binary. Otherwise use the in-process command. |

Extend the existing test when it owns the same behavior. Use a table for inputs
that share an operation and assertions; keep separate tests for distinct rules
or journeys. When requesting another test, name the regression the existing
assertions would miss. When consolidating, name the test that retains each
consequential assertion in the change summary.

Two tests can run the same code and catch different bugs. An unchanged task
does not show whether Orpheus asked the backend to remove a nonexistent blocker;
the request must exclude that ID. Coverage can point to a case worth inspecting,
but neither overlap nor test counts determine which tests to keep.

Test the [supported operating model](../../AGENTS.md#operator-responsibility-and-supported-workflows):
interruptions, retries, and [task ownership](workflow-state.md). Test that
competing mutations cannot overlap and an attached agent can record its
observations after the supervisor persists the child PID. Do not assume
two controllers can jointly advance a task.

## Behavioral assertions

Call the production operation and assert its observable results against
independent expectations. Do not generate expected output with the production
renderer or repeat the implementation's algorithm in the assertion. Prefer
semantic output checks over full snapshots of incidental wording, colors, or
column positions. Exact output and arguments are appropriate when their format
is itself a documented command or adapter protocol contract.

Use these checks when designing assertions:

- For parsers, assert returned values, not only a nil error. For lists and output,
  assert expected items and exclusions independently before comparing two views;
  two empty results can agree while both are wrong.
- For copying and ownership, mutate a copied pointee, slice, or map and verify the
  original is unchanged. Replacing a pointer does not prove a deep copy.
- For refusal, rollback, or retry, assert the error or outcome and the state whose
  preservation or recovery is part of the contract. Relevant checks include file
  bytes, reloaded persisted state, local and remote refs, and the Git index. File
  existence or an unchanged HEAD alone does not prove preservation.
- For selection, include an adversarial candidate that defeats a shortcut. A
  newer incompatible run after the expected run makes "choose the last run"
  fail when compatibility is required.
- For injected failures, check error identity with `errors.Is` where applicable
  and the absence of unintended effects. Several opaque error strings through
  the same fake do not exercise distinct provider states or parsing behavior.
- For process identity, ordering, and cancellation, use controlled handshakes,
  the child's reported PID, and bounded waits. A sleep or a positive PID alone
  does not prove the claimed lifecycle behavior.

Fakes replace external effects, not the production decision under test. A fake
that returns a terminal workflow outcome cannot prove that workflow, and a no-op
collaborator cannot prove a concrete filesystem or process isolation boundary.

Assert operator-facing output, returned errors, persisted audit events, and usage
records when they are part of the contract. Do not test diagnostic logging,
including messages, levels, structured fields, correlation IDs, timing, or redaction.

## Unit lane

Units exercise package-owned logic, injecting collaborators as needed. They require
only Go and may use isolated temporary files. They must not start Git, Beads,
gh, Codex, Pi, or any other child executable.

## Canonical temporary directories

This guidance applies only to unit, adapter-contract, and binary E2E tests that
legitimately touch the host filesystem. It does **not** apply to CLI workflow
tests (`TestIntegrationWorkflow…` in `internal/cli/*_workflow_test.go`), which
must remain purely in memory and use virtual `/fixture/...` roots instead of
temporary directories.

Use `testutil.CanonicalTempDir(t)` for per-test directories. It returns a clean
absolute path after resolving
all existing symlink components, so a path created through macOS `/tmp` compares
consistently with paths reported through `/private/tmp`.

GolangCI-Lint and the repository AST validator check direct calls to `t.TempDir()`
during `make check`.

Use stable non-temporary fixture roots such as `/fixture/...` for fake paths.
An absolute `/tmp/...` path token anywhere in a test fixture string needs a
same-line, specific explanation because its path identity must be intentionally
irrelevant:

```go
const fixturePath = "/tmp/example" // orpheus:allow-absolute-tmp-path -- Path identity is intentionally irrelevant to this isolated fixture.
```

A direct `t.TempDir()` call is only permitted when path identity is intentionally
irrelevant and must be suppressed on the same line for both enforcement layers:

```go
_ = t.TempDir() //nolint:forbidigo // Path identity is intentionally irrelevant to this isolated fixture.
```

## Integration lane

Integration tests run cross-package workflows or exercise concrete adapters or
binaries. Both lanes are network-free, credential-free, isolated from operator
data, and must not run a real model agent. The integration lane requires
`git` and `bd` on `PATH`; some schema tests skip without `dolt`.

## Integration review categories

These three categories share one measured lane. Their prefixes let you select a
family with `-run`; the build tag determines [lane membership](#structural-membership).

### Workflow integration

Use `TestIntegrationWorkflow…` in `internal/cli/*_workflow_test.go`,
`package cli_test`. Exercise real routing, services, review decisions, and
memory-backed stores. Replace external effects, not the decision under test.
Keep the journey in one place rather than replaying it at the service layer.

CLI workflow tests must remain **purely in memory**. Never read or write the
host filesystem, create temporary directories (`testutil.CanonicalTempDir` or
`t.TempDir`), open or seed SQLite databases, spawn child processes, access the
network, clear fixture stubs, or wire production disk/process adapters—including
usage/session-log capture, canonical session comparison, resume session
inspection, OS state path resolution, Git, PR hosting, task backends, and agent
launchers.

When behavior spans CLI orchestration and a concrete host boundary (filesystem,
SQLite, session logs, OS paths, Git, or child processes), split it rather than
letting a workflow test touch the host:

1. In `internal/cli/*_workflow_test.go`, use in-memory stores and collaborator
   seams to assert CLI orchestration, command output, persisted workflow state,
   and the exact inputs and outputs exchanged across the seam.
2. In the owning package's unit tests or `*_adapter_test.go`, call the concrete
   boundary directly to assert the disk, SQLite, session-log, OS-path, Git, or
   process contract.

For an example, see [retaining an agent’s edits for manual review](../../internal/cli/implementation_capture_workflow_test.go).
See [CLI test isolation](../../internal/cli/TESTING.md) for setup and fixture choices.

### Adapter contract

Use `TestIntegrationAdapterContract…` in `*_adapter_test.go` in the owning
package for concrete host boundaries (real filesystem, SQLite, session logs, OS
XDG path resolution, Git, Beads, gh, terminal PTYs, or child processes) when a
hermetic unit test cannot prove the contract. Ask which assertion would stop
proving its claim if the real boundary were replaced by a fake. A recording
runner can prove command translation; it cannot prove that Git preserved a
staged edit or that a canceled child was reaped. Call the owning package's
concrete boundary directly, not an unrelated CLI command or higher-level service
to retest a downstream adapter. For example, test linked checkout creation and
refusal against real Git; test which checkout Orpheus chooses through the CLI.
Keep multi-step safety guarantees together at the boundary that owns them,
rather than asserting an internal command sequence. The
[attached launcher contract](../../internal/agentexec/launcher_cancellation_adapter_test.go)
illustrates this for process streaming and reaping.

### Binary E2E

Use `TestIntegrationBinaryE2E…` in `*_binary_e2e_test.go` when the binary
itself matters. In the [reviewer reporting test](../../internal/cli/task_binary_e2e_test.go),
the implementer and reviewer call back into the compiled CLI. A command that
does not need that process boundary belongs in a workflow test.

## Real Beads relationship contracts

Beads unit and adapter-contract tests live with the implementation in
`internal/tasksource/beads`. Cross-package workflows remain in `internal/cli`.

`TestIntegrationAdapterContractBeadsRelationshipContracts` shares one initialized workspace
across independent cases. Each case creates and checks its own task IDs, with
subtest-prefixed titles and no whole-database assertions. Cases run serially in
map iteration order. The destructive schema-repair contract owns a separate
workspace. Keep environment sanitization and command translation in their
focused contracts rather than adding more database initializations.

To run one case alone:

```bash
go test -tags=integration ./internal/tasksource/beads -run '^TestIntegrationAdapterContractBeadsRelationshipContracts$/^TaskBackendCreateRecordsBlockingDependencies$'
```

## Structural membership

Integration source files use `//go:build integration`, and their top-level test bodies begin with one of the three `TestIntegration...` category prefixes above. Untagged test bodies whose names do not begin `TestIntegration` are unit tests. `internal/testlane` validates the lane convention so every top-level body is selected by exactly one lane. The build constraint is the membership mechanism; category names support review and focused runs but do not create new lanes.

## Quality and coverage checks

`make quality` (aliased as `make coverage`) uses [`scripts/test-lane.sh`](../../scripts/test-lane.sh) to compile and execute the unit lane once and the integration lane once in a temporary directory cleaned up on exit:

- **Build step** (`make build-unit-tests`, `make build-integration-tests`): compiles instrumented test binaries with `-count=1`, `-covermode=set`, and `-coverpkg=./...`, while recording zero-coverage statement blocks for packages without tests so uncovered packages remain accounted for.
- **Run step** (`make run-unit-tests`, `make run-integration-tests`): executes the compiled binaries across packages concurrently (respecting `GOMAXPROCS` or available CPUs) with `-test.parallel=1` within each package, `ORPHEUS_COVERAGE_RUN=1` to avoid incidental `watch` ancestry detection, and `-test.gocoverdir` merged through `go tool covdata textfmt` into a lane profile.
- **Coverage step** (`make check-unit-coverage`, `make check-integration-coverage`): runs a pinned `go-test-coverage` version (configured in `Makefile`, falling back to `go run` if the pinned binary is not on `PATH`) against [`.testcoverage.yml`](../../.testcoverage.yml) with repository-level minimums of **41%** for unit tests and **75%** for integration tests.

[`.testcoverage.yml`](../../.testcoverage.yml) excludes `internal/testutil`, `internal/testlane`, and `internal/testguard` from coverage thresholds. Excluded packages still compile and run their selected tests. Coverage improvements and package structure changes require no policy refresh.

### Linting and wired collaborators

`make lint` runs `golangci-lint run ./...` directly with [`.golangci.yml`](../../.golangci.yml), which excludes findings in `internal/testutil`, `internal/testlane`, and `internal/testguard` while still type-checking those packages.

`make lint` uses [Ruleguard](../../lint/collaborators.go) to check construction of covered Git adapters and launchers and qualified references to covered probe, review, and usage functions. Choose defaults in invocation setup or options normalization, then use the wired collaborator in execution code. Nil checks for optional inputs and missing observations still pass.

When editing only the rules file, run `golangci-lint cache clean` before verifying the changes with `make lint`; cached diagnostics can otherwise outlive the rule change.

## Pull-request CI

[The workflow](../../.github/workflows/quality-gate.yml) runs sequential steps in a single job sharing Go build and dependency caches and pinned tools (`bd`, `dolt`, `golangci-lint`, `go-test-coverage`) using the Go version in `.go-version`:

1. **Setup**: checkout, Go toolchain, cached pinned tools, and `go mod download`.
2. **Build unit tests** -> **Run unit tests** -> **Unit coverage** (41% minimum).
3. **Build integration tests** -> **Run integration tests** -> **Integration coverage** (75% minimum).
4. **Lint**: `make lint`.
5. **Build**: `make build`.

CI calls the same Make targets and coverage configuration as local `make quality`. Separate build and run steps expose compilation and execution durations for each lane. Independent checks continue after failures whenever their prerequisites succeeded (for example, a unit failure skips unit coverage while still running the integration lane, lint, and build), and any failure blocks the workflow.
