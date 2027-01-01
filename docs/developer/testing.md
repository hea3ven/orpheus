# Testing

Orpheus prioritizes observable behavior over implementation details: CLI workflow tests are the default for application behavior, adapter-contract tests own real host boundaries, and unit tests are kept to a bare minimum of pure in-memory logic.

## Commands

- `make test-unit` runs the explicit unit lane (Go only).
- `make test` is a compatibility alias for `make test-unit`.
- `make test-workflow` runs the strictly in-memory CLI workflow lane (Go only; no `git`, `bd`, or `dolt` required).
- `make test-adapter` runs the adapter-contract and binary E2E lane (requires `git` and `bd` on `PATH`; some schema tests skip without `dolt`).
- `make quality` compiles and runs each of the three lanes once and enforces the repository-level coverage minimum (80%) on combined `workflow` + `adapter` coverage with `go-test-coverage` (no unit-lane coverage floor).
- `make coverage` is a compatibility alias for `make quality`.
- `make lint` runs `golangci-lint` directly with `.golangci.yml`.
- `make check` formats code, runs `make quality`, lints, and builds the CLI. Each test lane runs only once.

## Test value and ownership

**Start with what must be true. What could go wrong, and which assertion would catch it?**

For a behavior-preserving refactor, start with the existing suite. Before
adding or requesting a test, table row, or assertion, look across commands,
packages, and test lanes. Name a plausible regression the existing assertions
would miss. If they already catch it, no new test is needed. A mock that
bypasses the decision under test can reveal a real gap.

When there is a gap, extend the existing owner or choose the simplest test
that distinguishes the right outcome from that failure:

| If the question is about… | Test it by… |
|---|---|
| What happens when an operator runs a command (orchestration, phase transitions, locking, ownership, recovery, retries, or errors) | Running the in-process CLI (`TestIntegrationWorkflow…` in the `workflow` lane) with memory-backed stores and in-memory collaborators. Check what it reports, what persisted, what it passed across collaborator seams, or what happens on the next invocation. |
| Behavior that depends on a filesystem, SQLite, session logs, OS paths, Git, Beads, gh, terminal PTYs, or a child process | Calling the owning package's concrete adapter directly in an `adapter`-lane contract test (`TestIntegrationAdapterContract…` in `*_adapter_test.go`). To test task ID discovery, create filenames in a real directory; their contents need not be valid task records. |
| Compilation, startup, exit handling, or recursive CLI calls | Running the binary (`TestIntegrationBinaryE2E…` in the `adapter` lane). Otherwise use the in-process command. |
| Pure, self-contained in-memory logic with dense input variations (parsers, formatters, templates, calculations, or static validators) | Calling the owning package in a unit test only when driving each variation through the CLI would add pure noise. Keep unit tests to a bare minimum; never invoke production code that accesses the filesystem or OS/process boundaries. |

Prefer CLI workflow tests over unit tests whenever a behavior is observable
through commands. Workflow tests verify actual operator outcomes, are easier
for humans to review, and avoid locking tests to internal package structure
so refactors stay cheap. Test a branch only if it is reachable through normal
work or a real host boundary; if a defensive check or branch cannot be reached
that way, remove the unreachable code instead of writing a unit test to force
it.

Give each shared rule **one primary test owner**. For example, `procenv` owns
the edge cases of executable lookup. An adapter can prove it respects the
invocation's PATH by checking which executable runs when the host PATH offers
a different one. Repeat missing or empty PATH cases there only if the adapter
can treat them differently.

Choose cases by distinct failure or consequence. A failed PID checkpoint can
prevent delivery in one phase and require rollback in another. Keep both
outcomes, but don't multiply them by every presentation mode unless that
interaction matters. Use a table when the operation and checks are the same;
keep distinct journeys readable on their own.

When moving, removing, or consolidating tests, **preserve contracts, not
individual assertions**. Name the surviving test for each consequential behavior in the
change summary. Drop duplicate checks and details of removed collaborators.
Two tests can run the same code and catch different bugs: an unchanged task
does not prove the backend request excluded a nonexistent blocker.

Review new fixtures and repeated setup as part of the cost of a refactor.
Prefer reusing a simple fixture to copying it or building a configurable test
framework. Coverage, line counts, and test counts can guide inspection, but
they don't decide which tests to keep.

Test the [supported operating model](../../AGENTS.md#operator-responsibility-and-supported-workflows)
through normal CLI workflows (or concrete adapter contracts where a host
boundary is required): interruptions, retries, and [task ownership](workflow-state.md).
Verify that competing mutations cannot overlap and that an attached agent can
record its observations after the supervisor persists the child PID. Do not
assume two controllers can jointly advance a task, and do not add unit tests
to exercise concurrency or staleness guards that are unreachable under
single-controller operation.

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
Don't assert flags set unconditionally by the fake or count internal calls.
Check counts and order when they protect a real guarantee, such as retrying
without a second push or persisting a PID before accepting agent writes.

Assert operator-facing output, returned errors, persisted audit events, and usage
records when they are part of the contract. Do not test diagnostic logging,
including messages, levels, structured fields, correlation IDs, timing, or redaction.

## Unit lane

Keep the unit lane to a bare minimum of pure, package-owned logic (such as
parsers, formatters, templates, calculations, or static validators) whose edge
cases are cumbersome to express through CLI workflows. Do not add unit tests
for service/phase orchestration, internal collaborator wiring, or unreachable
defensive branches.

Unit tests require only Go and must stay strictly free of production host I/O:
they must **not** invoke production code that reads or writes the filesystem,
create temporary directories (`testutil.CanonicalTempDir` or `t.TempDir`), open
SQLite databases, inspect OS paths or session logs, or start Git, Beads, gh,
Codex, Pi, or any other child executable. At most, test code itself may read
static fixture or `testdata` files to construct in-memory inputs.

## Canonical temporary directories

This guidance applies **only** to adapter-contract (`*_adapter_test.go`) and
binary E2E (`*_binary_e2e_test.go`) tests that legitimately touch the host
filesystem. It does **not** apply to unit tests or CLI workflow tests
(`TestIntegrationWorkflow…` in `internal/cli/*_workflow_test.go`), neither of
which should create temporary directories or invoke production filesystem code;
use virtual `/fixture/...` roots instead.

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

## Workflow lane

The `workflow` lane (`//go:build workflow`, `make test-workflow`) runs fast,
strictly in-memory CLI journeys and requires only Go—no `git`, `bd`, `dolt`, or
other host tools on `PATH`. Like all three lanes, it is network-free,
credential-free, isolated from operator data, and must not run a real model
agent.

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

1. In `internal/cli/*_workflow_test.go` (`//go:build workflow`), use in-memory
   stores and collaborators to check the relevant command output, persisted
   state, or inputs and effects at the boundary.
2. In the owning package's `*_adapter_test.go` (`//go:build adapter`,
   `TestIntegrationAdapterContract…`), call the concrete boundary directly to
   assert the disk, SQLite, session-log, OS-path, Git, or process contract.

For an example, see [retaining an agent’s edits for manual review](../../internal/cli/implementation_capture_workflow_test.go).
See [CLI test isolation](../../internal/cli/TESTING.md) for setup and fixture choices.

## Adapter lane

The `adapter` lane (`//go:build adapter`, `make test-adapter`) exercises
concrete host boundaries and compiled binaries. It is network-free,
credential-free, isolated from operator data, and must not run a real model
agent. It requires `git` and `bd` on `PATH`; some schema tests skip without
`dolt`.

The `adapter` lane contains two review categories whose prefixes let you select
a family with `-run`; the `//go:build adapter` build tag determines
[lane membership](#structural-membership).

### Adapter contract

Use `TestIntegrationAdapterContract…` in `*_adapter_test.go` (`//go:build adapter`) in the owning
package for any test that exercises production code against concrete host
boundaries: real filesystem reads/writes, SQLite, session logs, OS XDG path
resolution, Git, Beads, gh, terminal PTYs, or child processes. Ask which
assertion would stop proving its claim if the real boundary were replaced by a
fake. A recording runner can prove command translation; it cannot prove that
Git preserved a staged edit or that a canceled child was reaped. Call the
owning package's concrete boundary directly, not an unrelated CLI command or
higher-level service to retest a downstream adapter. For example, test linked
checkout creation and refusal against real Git; test which checkout Orpheus
chooses through the CLI.
Keep multi-step safety guarantees together at the boundary that owns them,
rather than asserting an internal command sequence. The
[attached launcher contract](../../internal/agentexec/launcher_cancellation_adapter_test.go)
illustrates this for process streaming and reaping.

### Binary E2E

Use `TestIntegrationBinaryE2E…` in `*_binary_e2e_test.go` (`//go:build adapter`) when the binary
itself matters. In the [reviewer reporting test](../../internal/cli/task_binary_e2e_test.go),
the implementer and reviewer call back into the compiled CLI. A command that
does not need that process boundary belongs in a workflow test.

## Real Beads relationship contracts

Beads adapter-contract tests (and any minimal pure parsing unit tests) live
with the implementation in `internal/tasksource/beads`. Cross-package workflows
remain in `internal/cli`.

`TestIntegrationAdapterContractBeadsRelationshipContracts` shares one initialized workspace
across independent cases. Each case creates and checks its own task IDs, with
subtest-prefixed titles and no whole-database assertions. Cases run serially in
map iteration order. The destructive schema-repair contract owns a separate
workspace. Keep environment sanitization and command translation in their
focused contracts rather than adding more database initializations.

To run one case alone:

```bash
go test -tags=adapter ./internal/tasksource/beads -run '^TestIntegrationAdapterContractBeadsRelationshipContracts$/^TaskBackendCreateRecordsBlockingDependencies$'
```

## Structural membership

Every top-level test body belongs to exactly one of the three lanes:

- **`unit`**: untagged test sources (or OS-only tags without a lane tag) whose top-level names do not begin `TestIntegration`.
- **`workflow`**: `//go:build workflow` sources whose top-level names begin `TestIntegrationWorkflow`.
- **`adapter`**: `//go:build adapter` sources whose top-level names begin `TestIntegrationAdapterContract` or `TestIntegrationBinaryE2E`.

`internal/testlane` validates both test-source lane membership and alignment with `Makefile` and `.github/workflows/quality-gate.yml` so every top-level body is selected by exactly one lane. The build constraint is the membership mechanism; category prefixes keep `-run` selection aligned with structural membership.

## Quality and coverage checks

`make quality` (aliased as `make coverage`) uses [`scripts/test-lane.sh`](../../scripts/test-lane.sh) to compile and execute the `unit`, `workflow`, and `adapter` lanes once each in a temporary directory cleaned up on exit:

- **Build step** (`make build-unit-tests`, `make build-workflow-tests`, `make build-adapter-tests`): compiles test binaries with `-count=1`. The `workflow` and `adapter` lanes compile with `-covermode=set` and `-coverpkg=./...`, recording zero-coverage statement blocks for packages without tests so uncovered packages remain accounted for; the `unit` lane compiles without coverage instrumentation.
- **Run step** (`make run-unit-tests`, `make run-workflow-tests`, `make run-adapter-tests`): executes compiled binaries across packages concurrently (respecting `GOMAXPROCS` or available CPUs) with `-test.parallel=1` within each package and `ORPHEUS_COVERAGE_RUN=1` to avoid incidental `watch` ancestry detection. The `workflow` and `adapter` lanes collect `-test.gocoverdir` data merged through `go tool covdata textfmt` into `workflow.cover` and `adapter.cover`.
- **Coverage step** (`make check-coverage`): merges `workflow.cover` and `adapter.cover` into `combined.cover` and runs a pinned `go-test-coverage` version (configured in `Makefile`, falling back to `go run` if the pinned binary is not on `PATH`) against [`.testcoverage.yml`](../../.testcoverage.yml) with a single repository-level minimum of **80%**. There is no unit-lane coverage floor.

[`.testcoverage.yml`](../../.testcoverage.yml) excludes `internal/testutil`, `internal/testlane`, and `internal/testguard` from coverage thresholds. Excluded packages still compile and run their selected tests. Coverage improvements and package structure changes require no policy refresh.

### Linting and wired collaborators

`make lint` runs `golangci-lint run ./...` directly with [`.golangci.yml`](../../.golangci.yml), which excludes findings in `internal/testutil`, `internal/testlane`, and `internal/testguard` while still type-checking those packages.

`make lint` uses [Ruleguard](../../lint/collaborators.go) to check construction of covered Git adapters and launchers and qualified references to covered probe, review-viewer, and usage functions. Choose defaults in invocation setup or options normalization, then use the wired collaborator in execution code. Nil checks for optional inputs and missing observations still pass.

When editing only the rules file, run `golangci-lint cache clean` before verifying the changes with `make lint`; cached diagnostics can otherwise outlive the rule change.

## Pull-request CI

[The workflow](../../.github/workflows/quality-gate.yml) runs sequential steps in a single job sharing Go build and dependency caches and pinned tools (`bd`, `dolt`, `golangci-lint`, `go-test-coverage`) using the Go version in `.go-version`:

1. **Setup**: checkout, Go toolchain, cached pinned tools, and `go mod download`.
2. **Build unit tests** -> **Run unit tests** (pass/fail, no coverage floor).
3. **Build workflow tests** -> **Run workflow tests**.
4. **Build adapter tests** -> **Run adapter tests**.
5. **Combined coverage**: `make check-coverage` (80% minimum on combined `workflow` + `adapter` coverage).
6. **Lint**: `make lint`.
7. **Build**: `make build`.

CI calls the same Make targets and coverage configuration as local `make quality`. Separate build and run steps expose compilation and execution durations for each lane. Independent checks continue after failures whenever their prerequisites succeeded (for example, a unit failure still runs the workflow and adapter lanes, combined coverage, lint, and build; a workflow or adapter failure skips combined coverage while still running the other lanes, lint, and build), and any failure blocks the workflow.
