# Task ownership and workflow state

Resolve the repository and task IDs from the registry or dispatched agent
environment, then acquire ownership **before** querying mutable task state.
`internal/cli/task_ownership.go` scopes both the workflow writer and the
task-state projections to one session. Do not construct another store for
progress, recovery, or checkpoints inside it.

- Run holds ownership through operator decisions. Start, close, edit,
  config, cancel (including confirmation and cleanup), reset, block and
  unblock also own the task, even without a workflow file.
- Sync and doctor with `--fix` own one task at a time. Read-only commands
  and sync discovery need no ownership. Before advancing each candidate,
  sync checks the owned task and workflow for external review or pending
  finalization. A reset scheduled since discovery stays pending for `task run`.
- The task lock is an exclusive file lock under the data root
  at `locks/tasks/<repo-id>/<task-id>.lock`. Close or process death releases
  it. Never unlink the file: another process may already have it open.
  Different tasks have independent locks. Acquire shared mutation protection
  inside task ownership where needed for repository or cross-task effects.
  Ordinary acquisition of either lock retries only contention for up to
  three seconds, interruptible by the operation context. Never retry a
  callback or release. Neither lock makes external operations transactional.

## Attached execution

A proposed review or conflict resolver reservation is still cancellable.
When returning from an unlocked operation, use `phaseexec.BeforeEffect` for
a reservation, not for observed exits or recovery facts that must survive
cancellation.

Reserve the execution with the supervisor PID before launch. The shared
mutation lock can be released for an effect without yielding task ownership.
Only after the synchronous child PID write succeeds does the launcher
drop the session and release ownership for the wait. PID failure keeps
ownership through termination and reaping.

Agent completion, thread writes and verdicts acquire their own sessions.
Edit and config can also operate during the wait. Process-liveness checks
still prevent progression or cancellation of live or unverifiable executions.

The returning supervisor waits without a timeout for a competing owner
to release the task, even after cancellation. It reads the new committed
state before recording results. Preserve each phase's independent
checkpoint order; one failed write must not suppress the next attempt.

## Persistence

`workstate.Store.Acquire` binds a store copy to one synchronous owner.
The first access reads and validates the document, or records absence as
version zero. Loads return independent copies of the committed tree. Saves
check identity, version and successor rules against that tree, normalize
times to UTC, and encode one format-3 document. Only successful atomic
replacement advances the committed snapshot. Closing discards it; edits
and failed saves cannot leak through later projections or retries.

For performance comparisons, warm the session, then measure an editable
load, one configuration change and save, and a progress load. Count
workflow file reads and document marshal/unmarshal calls, excluding setup.
With one or twelve retained five-phase workflows, the previous path used
three reads, four decodes and two encodes per iteration. Continuous
ownership uses zero reads, zero decodes and one encode in both cases.
Full-document writes still scale with retained history.
