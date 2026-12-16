# Diagnostic logging

Application diagnostics are separate from normal command output, agent
transcripts, raw subprocess output, and persisted task events. By default, no
diagnostic log records go to stderr. `--verbose` / `-v` shows INFO, WARN, and
ERROR; `--debug` shows DEBUG and above and takes precedence if both flags are
set. Normal output, JSON, prompts, and actionable command errors are unchanged.

INFO identifies the Orpheus command by its canonical name, without logging its
arguments. For task runs it also records decisions such as the review pipeline
and fresh or resumed execution, and milestones such as activation, handoff to
review, review outcomes, confirmed publication, and task closure.

INFO also reports changes as they happen:
- Git: branch creation and checkout, worktree creation and removal, checkpoint,
  publication and conflict-resolution commits, merges, fast-forwards, pushes,
  resets, merge aborts and destructive cleanup.
- Beads and Gig: task and epic creation, status transitions (including the
  previous status when known), edits by field name, parent and dependency
  changes, and checkout and pull-request metadata updates.

A change can succeed even if a later step fails. For example, a local commit
does not mean a push succeeded. Reusing an existing result on resume is not a
new change. Commit messages, edited text, cancellation reasons, remote URLs and
pull-request URLs are not included. Use DEBUG for individual Git calls such as
fetching, staging, inspecting the checkout and maintaining internal refs.

For `status`, `task list`, and `task show`, INFO identifies the global
configuration file or defaults, the repository registry, and the task-source
workspaces queried. `status` and `task list` summarize the saved local state
used in projection. `task show`, `task show review`, and `task show workflow`
report whether the requested task has saved local state. The epic detail view
also summarizes local state used for child statuses.
Configuration values and task contents are not logged. For example,
`orpheus task show <task-id> --json -v` writes JSON to stdout and diagnostics
to stderr.

## File logging

File logging is disabled by default. To enable it, add this section to
`$XDG_CONFIG_HOME/orpheus/config.yaml` (normally `~/.config/orpheus/config.yaml`):

```yaml
logging:
  file:
    enabled: true
    level: debug
```

`level` selects the minimum severity: `debug`, `info`, `warn`, or `error`.
Omitting it defaults to `debug` (DEBUG and above). Unsupported values produce a
configuration error. Omitting the section or setting `enabled: false` creates no
log storage.

Orpheus appends diagnostics to `$XDG_STATE_HOME/orpheus/orpheus.log`, defaulting to
`~/.local/state/orpheus/orpheus.log`. `XDG_STATE_HOME`, when set, must be an
absolute path. Existing config and data locations do not change. Newly created
log directories are owner-only (`0700`) and the log file is owner-only (`0600`),
subject to a more restrictive umask. Existing permissions are not changed.
Storage is created on the first event meeting the file threshold.

File and terminal filtering are independent. A `debug` file captures DEBUG
events without either terminal flag. An `error` file does not limit what
`--verbose` or `--debug` shows on stderr. An event meeting both thresholds goes
to both destinations.

File events use UTC timestamps with milliseconds, aligned severity labels, the
process ID, optional `component/operation`, and trailing `key=value` details:

```text
2026-09-12 14:30:12.592Z DEBUG [18432] workflow/task_sync: task sync workflow finished | task_id=op-123 status=success duration_ms=247
```

Each event occupies one physical line. Strings are quoted and escaped when
needed; nested detail groups use dotted keys. There are no colors or source
locations. Parent and child Orpheus invocations append to the same file rather
than truncating it. If opening or writing the file fails, Orpheus warns once on
stderr and disables file output for that invocation without failing the command.

Cleanup is operator-managed: Orpheus does not rotate, retain, compress, or prune
this file. Remove or truncate it when no Orpheus command is active, or disable
file logging before cleanup. Diagnostic files can contain repository paths and
other operational context; inspect them before sharing.
