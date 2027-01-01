# CLI test isolation

Use the [test ownership heuristic](../../docs/developer/testing.md#test-value-and-ownership)
to decide whether a case belongs here. A CLI workflow (`//go:build workflow`,
`TestIntegrationWorkflow*` in `*_workflow_test.go`, runnable with
`make test-workflow` using Go alone) exercises what the operator can do through
public commands and must stay **strictly in memory**: no host filesystem reads
or writes, temporary directories, SQLite databases, child processes, or network
access. Keep routing, services, review pipelines, and memory-backed stores real;
replace all external effects, including the host filesystem and OS state path
resolution, task sources, Git operations, PR hosting, agent processes,
usage/session-log telemetry capture, canonical session comparison, and
resume-session inspection.

## Constructing a workflow

Start with `newCommandWorkflow(t)` in `package cli_test`. It provides memory
paths, registry access, captured command streams, and a noninteractive
terminal. Each invocation gets a fresh `cli.NewRootCommandWithOptions` with
the same storage and collaborators.

Nil collaborators and omitted `Paths` select production disk or process
adapters. **Never** clear fixture stubs back to `nil`, omit memory-backed
`Paths` to resolve real OS paths, create temporary directories or SQLite/log
files on disk, or wire production disk/process adapters into a workflow test.
Instead, supply and reuse the existing in-memory collaborator seams on
`cli.CommandOptions.Dependencies`—including `CaptureUsage`,
`InspectResumeSession`, `DoctorEffects.SameSession`,
`DoctorEffects.WorktreeExists`, `InspectWorktree`, `ReadAgentInputFile`,
`ProcessProbe`, `AgentLauncher`, `TaskBackendFactory`, `PRProvider`, and the
Git collaborators—alongside `state.NewMemoryPaths` and virtual `/fixture/...`
roots.

`cli.CommandOptions` sets the invocation's environment and working directories.
An explicit environment replaces the inherited one; even an empty map does
not inherit `NO_COLOR`. Supplied paths override XDG resolution and determine
the state roots passed to children. Memory paths resolve lexically without
consulting the host. Scripted agents can run `agent context` and `agent done`
through fresh commands with their own environment and working directory.

The fixture's `PATH=/nonexistent` is invocation-local. Prefer setting
`CommandOptions.Environment`, `AgentWorkingDirectory`, and
`TaskWorkingDirectory` over mutating process state; tests that must use
`t.Setenv` (without touching disk) must stay serial. Quality uses `-parallel=1`
within each package. For terminal behavior, set the relevant input, output,
width, or flush observation on the fixture.

## Choosing a fixture

Use the fixture that gets the operator to the starting point of the scenario.
Exercise ordinary prerequisites through commands without reasserting each one.

| Starting point | Fixture |
|---|---|
| Repository registration | Use `withRepoDiscovery` to provide virtual Git facts and run `repo add`. For configuration or authoring, `withRegisteredGigRepos` registers each repo with its own in-memory task backend. |
| Implementation | `withTaskRunner` wires the scripted agent; `withOpenTask` registers a repo, runs `task create`, and returns the ID. Arrange edits in the virtual checkout so real capture logic sees the working files, index, and commit. |
| First review | `withCapturedImplementation` returns the task ID and clean checkout before review admission. Set the pipeline and use `withReviewCommands` to supply command output, exit status, or Hunk notes. The pipeline decides what they mean. A passed review continues through in-memory PR delivery by default. |
| PR sync or closure | `withDeliveredPR` runs capture, review approval and automatic verified delivery. Change the PR or Git observations on that same fixture. |
| Direct merge | `withCapturedDirectInput` supplies synchronization and fast-forward effects but leaves review and automatic delivery to the scenario. |

For readers, seed the historical snapshot that distinguishes the case. For
recovery, establish normal prerequisites and seed the checkpoint the next
invocation would find. `internal/workfixture` can build synthetic history for
tests; production code must not import it. Keep expected task IDs and checkout
contents visible in the scenario even when a helper handles setup or readback.

## Asserting workflow outcomes

Choose the observation that would expose the regression: command output,
reloaded state, or an external effect. For example, a cancellation workflow can
check whose usage was saved without rechecking every launch option from the
profile selection workflow. Real session-file, SQLite, and OS-path behavior
belongs in the owning package's adapter contracts.

- **Attached agents:** While the in-memory launcher handles a failed PID
  checkpoint, try a competing edit and verify that Orpheus still holds task
  ownership. A flag set by the launcher itself cannot prove a child was reaped;
  the [launcher adapter test](../agentexec/launcher_adapter_test.go) checks the
  real process.
- **Interruption and retry:** Inject the fault at the fact being saved or
  reported, not at “the third save.” In [checkout recovery](review_checkout_workflow_test.go),
  a failed recovery receipt write leaves the checkout restored without recording
  the receipt or replaying restoration, and once persistence recovers the next
  invocation verifies restoration and persists the receipt cleanly.
- **Instructions:** If the destination matters, follow the command the operator
  or agent was given. The [repair context test](agent_context_workflow_test.go)
  runs the printed lookup after a reset and checks the finding it returns, not
  just whether the instructions contain `task show review`.

## Workflow file names

Name scenarios `<area>_<outcome>_workflow_test.go`, for example
`implementation_capture_workflow_test.go`. Group them by the outcome they
assert, not by the command or fixture they share. Use
`<resource>_fixture_workflow_test.go` for shared helpers or
`<area>_<resource>_fixture_workflow_test.go` for helpers local to one area.
Keep scenario-specific assertions beside the test.

For a distinct CLI-owned rule that needs a private helper, use `package cli`
in `*_internal_test.go`. Do not expose private helpers through `export_test.go`
or add `testpackage` suppressions to build a workflow fixture.
