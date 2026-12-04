# CLI test isolation

`internal/cli` is the composition root. New workflow integration tests belong in
`package cli_test` and construct commands through
`cli.NewRootCommandWithOptions`. Do not expose private helpers through
`export_test.go` or add `testpackage` suppressions for workflow fixtures.

`cli.CommandOptions` supplies state paths, an invocation environment, optional
working directories, and external collaborators. The CLI constructs the real
registry and task-state stores and uses the same command tree as
`cli.NewRootCommand`. Nil collaborators select production adapters, so memory
fixtures must explicitly replace the external effects their scenarios use.

The repository and task-run workflows use this public constructor. Their
fixtures own the memory storage, semantic task backend, and scripted agents.
Start with `newCommandWorkflow(t)` for memory paths, public command options,
registry access, captured command streams, and noninteractive terminal observations.
Memory paths resolve virtual checkout and state paths lexically, without consulting
the host. The fixture also supplies off-host PR and worktree observations.
Add setup through helpers such as `withRepoDiscovery` or
`withTaskRunner` instead of introducing another constructor for the same base.
The task-run helper wires the scripted agent; the scenario still chooses its
repository, tasks, and Git fake. The virtual registration fixture supplies checkout facts
to real Git inspection logic and runs `repo add` without a temporary checkout.

Setup and final-state reads use exported registry/task-state APIs. Scripted agents
execute `agent context` and `agent done` through fresh public commands, sharing
storage but supplying their own environment and working directory.

Construct a fresh command for each invocation. The constructor copies the supplied
environment map and paths value; storage and collaborator instances remain shared.
An explicit environment replaces the invocation's inherited environment. An empty
map does not fall back to the process environment, including for `NO_COLOR`.
The workflow fixture supplies terminal detection, width, and input flushing;
interactive scenarios override only the observations they need. Supplied paths
override XDG resolution and determine the state roots passed to children.

## Workflow file names

Group scenarios by the behavior they assert, not by the command they happen to
run or the fixture they use. Name scenario files
`<area>_<outcome>_workflow_test.go`, for example
`implementation_capture_workflow_test.go` or `review_admission_workflow_test.go`.
Use `<resource>_fixture_workflow_test.go` for shared helpers and
`<area>_<resource>_fixture_workflow_test.go` for helpers local to one area. Keep
small, scenario-specific assertions beside the tests. Apply this convention as
families are migrated rather than renaming untouched tests.

## Existing fixtures

Repo registration/configuration/lookup and initial task dispatch use public
workflow fixtures. Real Beads initialization, local detection, database usability,
and subprocess diagnostics belong in `internal/tasksource/beads`; process launch contracts
belong in `internal/agentexec`. Initial dispatch supplies usage-capture results
and verifies their persistence. Session-file parsing stays in `internal/agent`.

Review, repair, completion, publication, and sync workflows also use the public
constructor and memory-backed stores. They run the real review pipeline and
workflow services with semantic task, Git, PR, command, and agent collaborators.
Do not substitute a terminal pipeline outcome for the real review path.

Workflow setup composes real commands on fresh fixtures. Registration scenarios
supply virtual Git facts and call `repo add` explicitly. For Beads scenarios,
fixtures supply local-store facts and track successful managed initialization
in memory. Repository configuration and authoring use `withRegisteredGigRepos`,
which runs `repo add` and supplies a separate in-memory task backend per repo.
Checkout preparation and capture use `withOpenTask`, which builds on the same
registration setup, runs `task create`, and returns the created ID. The capture test does not
reassert registration or authoring behavior. The repository fake starts with
`main` and `origin/main` pointing at the seeded snapshot. Real preparation uses
typed Git and path operations to add a dedicated worktree or switch the
registered checkout to the task branch. The scripted agent finds its checkout
by launch directory. Real revision operations use its working files, index, and commit
snapshots to retain output and admit review. Arrange files or faults at that
boundary rather than supplying a finished worktree or capture result. Native
Git behavior (hooks, signing, object retention, and status rules) stays in Git
adapter contracts.

For scenarios that start before the first review, `withCapturedImplementation`
registers a repo, creates a task, and runs a real implementation and capture. It
returns the task ID and checkout. Since `task run` normally enters review
immediately, the fixture leaves an untracked file after the commit to stop
admission, then removes it. The scenario configures its own pipeline and calls
`task run` to enter review on the clean checkout. The fixture supports observing
unchanged reviewed output for publication planning, not delivery. Use
`withReviewCommands` to script check and manual-command observations (output,
exit status, or Hunk notes). The real pipeline owns findings and decisions.

For external review and closure, `withDeliveredPR` runs capture, approval,
separate publication consent, and verified delivery. Sync reuses that checkout
and the hosted PR. Supply later PR states or Git faults at their boundaries.
For direct merge, `withCapturedDirectInput` wires local synchronization and
fast-forward effects, but leaves review and consent to the scenario. Keep
native Git safety, PR command translation, XDG resolution, and evaluator
workdir retention in their owning tests.

Pure readers may take fixed historical snapshots when the dates, malformed
records, or combination of facts is the input under test. Use real command
setup for ordinary current workflows. For interrupted effects, replay normal
prerequisites and seed only the durable checkpoint and missing receipt that
distinguish the recovery case.

Use assertion helpers for named outcomes that require several checks, such as
pending manual review or captured files. Keep the expected files and task IDs
in the scenario; let helpers handle nested state and readback wiring.

Extend an existing command journey when a new assertion protects the same
behavior. A private-helper test must protect a distinct regression the journey
does not already detect; helper accessibility alone is not a reason to add it.
Keep these focused package-owned unit tests in `package cli` in
`*_internal_test.go` files. Assert the contract, not internal helper call order
or a duplicate of the command's successful outcome.

See [testing guidance](../../docs/developer/testing.md) for test value, behavioral
assertions, lane membership, and owner-local adapter contracts.

## Process-global boundaries

Quality retains `-parallel=1` until the remaining intra-package isolation work
is complete. When reviewing parallel safety, distinguish invocation-scoped values
from process-global changes:

- The shared workflow fixture supplies `PATH=/nonexistent` through
  `CommandOptions.Environment`; this is not a process-wide PATH change.
- Tests using `t.Setenv` or `t.Chdir` remain serial.
- Real process behavior belongs in adapter or binary contracts, not workflow
  fixtures.
