# CLI test isolation

Use the [test ownership heuristic](../../docs/developer/testing.md#test-value-and-ownership)
to decide whether a case belongs here. A CLI workflow exercises what the
operator can do through public commands. Keep routing, services, review
pipelines, and stores real; replace external effects such as task sources,
Git operations, PR hosting, and agent processes.

## Constructing a workflow

Start with `newCommandWorkflow(t)` in `package cli_test`. It provides memory
paths, registry access, captured command streams, and a noninteractive
terminal. Each invocation gets a fresh `cli.NewRootCommandWithOptions` with
the same storage and collaborators. Nil collaborators can select production
adapters, so supply the external effects your scenario needs.

`cli.CommandOptions` sets the invocation's environment and working directories.
An explicit environment replaces the inherited one; even an empty map does
not inherit `NO_COLOR`. Supplied paths override XDG resolution and determine
the state roots passed to children. Memory paths resolve lexically without
consulting the host. Scripted agents can run `agent context` and `agent done`
through fresh commands with their own environment and working directory.

The fixture's `PATH=/nonexistent` is invocation-local. Tests that change the
process environment or working directory with `t.Setenv` or `t.Chdir` must stay
serial. Quality uses `-parallel=1` within each package. For terminal behavior,
set the relevant input, output, width, or flush observation on the fixture.

## Choosing a fixture

Use the fixture that gets the operator to the starting point of the scenario.
Exercise ordinary prerequisites through commands without reasserting each one.

| Starting point | Fixture |
|---|---|
| Repository registration | Use `withRepoDiscovery` to provide virtual Git facts and run `repo add`. For configuration or authoring, `withRegisteredGigRepos` registers each repo with its own in-memory task backend. |
| Implementation | `withTaskRunner` wires the scripted agent; `withOpenTask` registers a repo, runs `task create`, and returns the ID. Arrange edits in the virtual checkout so real capture logic sees the working files, index, and commit. |
| First review | `withCapturedImplementation` returns the task ID and clean checkout before review admission. Set the pipeline and use `withReviewCommands` to supply command output, exit status, or Hunk notes. The pipeline decides what they mean. This fixture supports publication planning for unchanged reviewed output, not delivery. |
| PR sync or closure | `withDeliveredPR` runs capture, review approval, separate publication consent, and verified delivery. Change the PR or Git observations on that same fixture. |
| Direct merge | `withCapturedDirectInput` supplies synchronization and fast-forward effects but leaves review and consent to the scenario. |

For readers, seed the historical snapshot that distinguishes the case. For
recovery, establish normal prerequisites and seed the checkpoint the next
invocation would find. `internal/workfixture` can build synthetic history for
tests; production code must not import it. Keep expected task IDs and checkout
contents visible in the scenario even when a helper handles setup or readback.

## Asserting workflow outcomes

Look at command output, state reloaded from the store, or an effect at the
collaborator. For example, a launch workflow can check whose usage was saved;
session-file parsing belongs in `internal/agent`. Two other useful patterns:

- **Interruption and retry:** Inject the fault at the fact being saved or
  reported, not at “the third save.” In [follow-up creation](review_manual_follow_up_workflow_test.go),
  a failed receipt write leaves a backend task but no recorded or printed ID.
  A failure printing the ID *after* the save leaves the receipt intact: the
  next invocation must offer only the uncreated proposal.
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
