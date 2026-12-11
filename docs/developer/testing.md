# Testing

Orpheus separates tests by behavioral scope, not by speed or whether a test writes to disk.

## Commands

- `make test-unit` runs the explicit unit lane.
- `make test` is a compatibility alias for `make test-unit`.
- `make test-integration` runs the integration lane only.
- `make quality` runs both lanes once with coverage policy; timing is **not evaluated** locally.
- `make quality-policy-update` explicitly collects both lanes once and updates materially stale coverage floors; timing remains **not evaluated**.
- `make lint` runs GolangCI-Lint with package exclusions from `.quality.yml`.
- `make check` formats code, runs the single-pass quality report, lints, and builds the CLI. Each test lane still runs only once.
- `make timing-check BASE=<ref>` explicitly compares a working-tree snapshot with a fresh measurement of that exact base on the local host. It is never part of routine checks.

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
but neither overlap nor test counts determine which tests to keep. Coverage
floors still apply: investigate missing protection and explain any intentional
trade-off before an [explicit policy update](#updating-coverage-policy).

Test the [supported operating model](../../AGENTS.md#operator-responsibility-and-supported-workflows):
interruptions, retries, and concurrency Orpheus initiates, such as a reviewer
reporting a finding while its parent records the child PID. Two controllers
mutating the same task at once are not a supported workflow.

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
`git` and `bd` on `PATH`; some schema tests skip without `dolt`. The lint
contracts also need `golangci-lint` and the Go 1.26.3 toolchain; the
import-boundary contract uses `make`. These contracts do not download modules
or toolchains.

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

## Single-pass local quality report

`make quality` reads candidate `.quality.yml` without writing it. It selects the
exact Go version in `.go-version`, shared with CI and policy refreshes, regardless
of the caller's `GOTOOLCHAIN`. It runs unit, then integration once, with
`-count=1`, `-parallel=1`, `-covermode=set`, and
`-coverpkg=./...`. Go uses its default package concurrency (no `-p` override).
`ORPHEUS_COVERAGE_RUN=1` fixes incidental launcher-ancestry detection so coverage
instrumentation is consistent. `make check` adds formatting, lint, and build
without rerunning either lane.

Reports distinguish command wall time (developer wait, diagnostic only) from
selected package work (the sum of elapsed times for packages that ran selected
tests, including overlapping packages). Packages without selected tests do not
contribute work. Timings are reported, but local timing is **not evaluated**;
there are no tracked machine-specific timing ceilings.

Coverage floors and refresh thresholds remain blocking. Guarded package coverage
additions/removals require an explicit policy update. JSON and Markdown reports
are written to `artifacts/test-coverage/report.json` and `report.md`. A failed
lane does not prevent the other lane from running; failure reports retain raw
JSON, stderr, and decoded failing-test evidence. Human summaries include raw stdout
alongside stderr when decoded failure output is unavailable.

Terminal and Markdown/CI summaries show one overall verdict with independent
results for tests, coverage, and timing. Findings identify the lane and scope,
using module-relative package paths (for example, `internal/tasksource/beads`);
JSON identities and raw diagnostics remain unchanged. Routine findings show only
the measurement and relevant boundary:

```text
unit/internal/tasksource/beads: Coverage decreased significantly to 61.2%, min is 63.0%.
unit/repository: Coverage improved significantly to 54.2%, refresh at 54.1%.
integration/suite: Timing increased significantly to 3.44s, max is 1.38s.
unit: Test failed: internal/tasksource/beads/TestName.
Timing unevaluated: measurement environments differ.
```

Refresh percentages are actual coverage boundaries, not proposed floors or
refresh deltas. Downward refreshes say “decreased,” even above the minimum.
Findings use one decimal for percentages and two for seconds, adding precision
when rounding would conceal a boundary crossing. Only confirmed timing failures
say “increased significantly”; unavailable evidence stays unevaluated. Proposed
floor changes appear only in explicit `make quality-policy-update` output.

### Shared coverage and lint exclusions

`.quality.yml` owns `package_exclusions`, a list of exact module-relative package
paths. It excludes `internal/testutil`, `internal/testlane`,
`internal/testguard`, and `cmd/testcoverage`. Paths must be canonical and unique;
absolute paths, import paths, wildcards, and traversal are rejected. An entry does
not match descendants or similarly named packages. Removed packages may remain
listed without triggering a coverage structure finding.

Excluded packages still compile, are instrumented with `-coverpkg=./...`, and run
their selected tests. Their coverage floors, refresh checks, and coverage package
addition/removal checks are ignored. Guarded aggregate coverage removes their
covered statements **and** total statements. Reports identify exclusions and show
guarded coverage separately from raw coverage; JSON retains the original
`coverage` and `packages` measurements alongside `guarded_coverage` and
`package_exclusions`. Policy-free measurement samples remain raw.

`make lint` derives a temporary GolangCI-Lint configuration from `.golangci.yml`
and the same policy list; CI calls this target too. It suppresses findings only
for files directly in each excluded package, without skipping package loading or
type checking. Do not maintain a separate `linters.exclusions.paths` list or run
GolangCI-Lint directly when validating policy exclusions. Formatting, AST safety
checks, test failures, and package and aggregate timing guards are unchanged.

After changing exclusions, run the explicit single-pass policy update and review
the diff. It preserves the exclusion list, removes excluded floors, never
recreates them, and refreshes materially stale aggregate floors using guarded
coverage. Excluded packages still run; their failures prevent policy writes.

### Wired collaborator lint

`make lint` uses [Ruleguard](../../lint/collaborators.go) to check construction
of covered Git adapters and launchers and qualified references to covered probe,
review, and usage functions. A [supplemental typed check](../../cmd/testcoverage/lint_collaborators.go)
handles only bare function references, which Ruleguard's walker does not visit.
Choose defaults in invocation setup or options normalization, then use the wired
collaborator in execution code. Nil checks for optional inputs and missing
observations still pass.

When editing only the rules file, run `golangci-lint cache clean` before
verifying the changes with `make lint`; cached diagnostics can otherwise
outlive the rule change.

## Explicit local timing comparison

Run from the repository root with an explicit locally available revision:

```sh
make timing-check BASE=main   # Or a tag, full commit ID, or HEAD.
```

The supplied base is resolved once to an exact commit; there is no merge-base
lookup, remote fetch, or substitution of main. The candidate captures raw on-disk
bytes, executable modes, and symlinks for paths tracked in HEAD or the index,
plus non-ignored untracked files. Missing paths are deletions; disk contents win
over staged versions, even for staged additions/deletions. Repository, local,
and global ignore rules exclude only untracked paths. Avoid editing during
capture: files are read in turn, not atomically across the checkout. Later edits
cannot change the snapshot. Submodules, nested repositories, special files, and
symlinked tracked parent directories are unsupported and fail clearly.

The checkout, index, refs, and worktree registrations remain read-only. A private
repository holds both detached measurement checkouts, with Git filters and
line-ending/encoding conversions disabled. One collector is built from the
immutable candidate and its `.quality.yml` supplies policy; base policy is never
loaded. The CI engine handles sampling, coverage, environment validation,
thresholds, and reporting. Source, test, package, and policy differences are
allowed across subjects, while tools, Go configuration, and resources must match.

Prerequisites: Go, Git, Beads, Dolt, sufficient temporary disk, and Linux with
fully observable cgroup v2 ancestry. Unsupported hosts/containers leave timing
**unevaluated**, not passed. Tools are not provisioned; module downloads may need
network access, as in CI, but tests remain network- and credential-free. Each
invocation has fresh independent build/fixture-binary caches, a shared module
cache, and fresh base evidence; no persistent baseline is reused. Two excluded
warm-ups and one measured pair cost eight lane runs. Suspected violations add
four alternating pairs (twenty-four lane runs total), with five-sample medians.
Setup and collection have a sixteen-minute deadline. A busy host can produce
noisy results; never weaken policy for that machine.

Evidence is retained in a new `orpheus-timing-report-*` system temporary directory,
printed before setup. `snapshot.json` identifies source HEAD, raw tree, deterministic
snapshot commit, and the self-contained `candidate.bundle`. To restore raw bytes
elsewhere without repository filters:

```sh
git clone --no-checkout --branch candidate /path/to/candidate.bundle /path/to/new-checkout
printf '* -filter -text -ident -working-tree-encoding\n' > /path/to/new-checkout/.git/info/attributes
git -C /path/to/new-checkout checkout --detach candidate
```

Private checkouts/caches are removed on normal exit, failure, and handled
interruption; reports, streams, available samples, and the bundle remain.
SIGINT/SIGTERM cancel the active process group. Forced termination may leave
private temporary state, never operator changes. Comparisons exit zero only when
execution, candidate coverage, and timing all pass. Confirmed timing violations,
coverage violations/refresh needs, failed tests, and execution/evidence failures
exit nonzero. Invalid evidence leaves timing **unevaluated**, not a regression;
confirmation never replaces first-sample candidate coverage. Failed-sample
summaries identify the comparison subject and lane and retain named failures and
diagnostics independently of that coverage evidence.

For custom output, run the collector with `-compare-worktree -compare-base <ref>
-output /outside/new-directory/report.json`. The containing directory must be new
and outside the checkout and its Git metadata; the system temporary directory
must also be outside those roots.
Remove retained reports explicitly when no longer needed; later runs never read them.

## Updating coverage policy

`make quality-policy-update` runs unit once, then integration once, using the same
instrumentation and pinned toolchain as `make quality` and CI. Single-pass
collection is fixed behavior, not configurable. Failed or incomplete collection
prevents writes and is reported without retries. A failed lane does not prevent
the other lane from running. Reports retain that collection's coverage and
diagnostic timings; timing is **not evaluated**, and there are no warm-ups,
medians, or timing-confirmation runs for policy updates.

Coverage statement accounting can change between toolchains. Change the shared
`.go-version` pin deliberately, then rerun the single-pass update and review any
coverage changes before accepting new floors. Only materially stale coverage
floors and package structure are updated, retaining the headroom configured in
`.quality.yml` (2 percentage points per lane and 4 per package). No-op updates
leave policy bytes unchanged. Review the `.quality.yml` diff. The updater never
rewrites timing tolerances or produces absolute timing bounds. CI and
`make timing-check` retain their independent timing-regression confirmation
with warm-ups, one initial pair, and four more alternating pairs when needed.

## Pull-request quality gate

[The workflow](../../.github/workflows/quality-gate.yml) is bounded to twenty
minutes. It builds one collector from GitHub's exact tested synthetic merge,
validates that it has exactly two parents and its second parent is the event's
expected PR head, then compares its first parent against that exact merge.
Both parents must be available commits. The event's base SHA is not used: it can
be stale when a PR is behind main, and no branch update is required. Later changes
to main cannot change either selected commit. Detached checkouts are isolated,
source IDs and cleanliness are checked before and after each collection, and
reports identify the actual comparison commits. Invalid merge identities or
missing commits block comparison with timing **unevaluated**. The historical
base policy is never loaded for measurement or comparison.

Both revisions use the same tools, selectors, coverage instrumentation,
scheduling, and cache regime: fresh independent Go build and fixture-binary
caches, one shared module cache, and one excluded full warm-up per revision.
The compiled cross-package fixture uses `ORPHEUS_TEST_BINARY_CACHE` only when
supplied by the comparator; otherwise its binary remains test-owned temporary
state. Go validates build inputs on every sample, while the revision-local
output path avoids relinking unchanged inputs after warm-up. Each sample still
executes the binary and checks a fresh coverage profile.
The first measured pair runs
base then merge. If any suite or common package exceeds its allowance, four
additional pairs alternate order (merge/base, base/merge, merge/base,
base/merge), and five-sample medians determine timing. Any failed measurement
aborts; there are no selective retries. Counts and package structure must agree
within each revision, but legitimate differences across revisions are allowed.

Whole-lane work includes new packages; common packages are compared separately.
Added/removed selected-test packages are reported. Ceilings retain three-decimal
rounding and strict `measured > ceiling` boundaries:

- Lane: base median + `max(50%, 0.5 seconds)`.
- Package: base median + `max(75%, 0.25 seconds)`.

Source identity is distinct from environment compatibility. Per-sample metadata
records tool/collector hashes and versions, effective Go configuration, CPU
identity/affinity, kernel boot identity, process limits, host memory, and all visible cgroup v2 ancestor
CPU, cpuset, memory, and PID constraints. An absent controller needs affirmative
parent-delegation evidence. Missing required files, hidden cgroup ancestors,
non-v2 resource layouts, or incompatible configurations leave timing
**unevaluated**, blocking CI without claiming a regression.

Sample metadata is published before tests start, command streams are written as
they arrive, and atomic report replacement preserves the last complete report.
In-progress comparison reports retain first-pair coverage even if confirmation is
interrupted. Candidate coverage is assessed against candidate policy from the first complete
post-warm-up candidate sample. Confirmation cannot replace those findings with
later coverage. Tests/execution, coverage, and timing have independent report
statuses. Coverage regression and refresh requirements still block even when
timing passes. Timing is `pass`, `timing_budget_exceeded` only after confirmation,
or `unevaluated` when evidence is missing, failed, incomplete, or incompatible.
Routine local timing instead reports `not_evaluated` and is non-blocking.

Lint and build run on the tested merge without rerunning tests. The workflow
retains available warm-up/sample reports, metadata, profiles, raw command streams,
setup/command diagnostics, and failure evidence as short-lived artifacts, including
on failure or cancellation. No artifact is input to a later run. The comparator
also has a sixteen-minute process deadline, with process-group cancellation, to
leave time for enforcement and upload. CI never edits coverage policy.

Comparator decision/resource tests are hermetic units. Focused local Git and
controlled-process adapter contracts prove detached checkout identity, isolation,
collector invocation, partial-report retention, workflow enforcement, and cancellation without real
model agents, credentials, networks, or operator state.

`make coverage-audit` remains an on-demand command. With no selectors, it explicitly profiles every integration top-level scenario and reports runtime, containment in the full integration profile, similarity to other selected scenarios, and exclusive statements. It is too expensive for routine pull requests and is never part of `make quality` or CI.

Reviewers can select packages and a Go test-name regular expression before any per-scenario profiles start:

```bash
make coverage-audit COVERAGE_AUDIT_ARGS="-audit-package ./internal/git -audit-run '^TestIntegrationAdapterContract'"
```

Repeat `-audit-package` for more than one package. For example:

```bash
make coverage-audit COVERAGE_AUDIT_ARGS="-audit-package ./internal/git -audit-package ./internal/tasksource/beads -audit-run 'Publication|BeadsRelationship'"
```

The unfiltered full-suite audit remains explicit:

```bash
make coverage-audit
```
