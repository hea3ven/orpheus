# Diagnostic logging

Application diagnostics troubleshoot Orpheus operations, paths, durations, and
exit codes. They are separate from agent output, harness session logs, and
persisted task audit events.

The root CLI configures a standard-library `*slog.Logger`. Terminal diagnostics
are off by default; `--verbose` (`-v`) enables INFO and above, and `--debug`
enables DEBUG and above. [File logging](../user/logging.md) independently
filters events and appends to the XDG state directory. The logging package does
not provide stored agent transcripts or a `task logs` command.

`internal/logging` constructs loggers and provides operation spans, status fields,
and exit-code helpers. Other packages accept `*slog.Logger` directly rather than
parsing CLI flags. The CLI reads the shared global logging section and resolves
the file destination only when enabled. The file handler renders one escaped
line per event and uses one append write, opening and closing around each event
so command failures need no shutdown hook. File failures disable that sink and
warn once without changing the terminal setting. Use `logging.Discard()` when a
logger is required in tests.

## Severity and ownership

Choose the level at the boundary that knows the operator impact. An exit code,
error return, or stored status is evidence, not a severity. Operation spans are
always DEBUG, including their failure records.

- **DEBUG:** subprocess calls, polling, path resolution, routine timings, and
  intermediate failures or retries. Leave Hunk note polls silent on both sinks
  so they do not disturb the live review screen.
- **INFO:** the canonical command at startup, decisions such as pipeline and
  session selection, sources consulted for reads, and meaningful milestones.
  Report transitions after their state is committed or their external effect is
  confirmed. Do not report a previously recorded outcome as a new transition
  on resume.
- **WARN:** one event at the point where work continues despite a consequential
  loss, such as leaving usage unknown when Pi or Codex sessions cannot be
  distinguished. Unsupported usage capture, expected absence, and recovered
  retries do not by themselves merit warnings.
- **ERROR:** an unexpected failure that prevents the requested work or a
  meaningful part of it from completing. For example, a review may stop because
  workflow state could not be saved. Report that impact once, not the underlying
  error at every layer. Findings, failed checks handled by the review workflow,
  deliberate pauses, and cancellation are not operational errors by themselves.

Cobra emits one INFO start record per executing Orpheus command, using its
canonical command path, not its arguments. Child Orpheus commands, including
those run by agents, report their own startup; parents do not report it for
them. Do not attach the command field to later records or add a correlation
ID. File records already include a PID. Other executables retain DEBUG
subprocess tracing, not INFO start records.

Normal output and diagnostics may report the same fact for different
audiences. Keep INFO useful on its own without copying headings, prompts,
step output, or transcripts. Emit a diagnostic at the layer that knows what
happened, not again at its callers. Return actionable errors so the CLI can
display them even when diagnostics are off. Use existing read outcomes to
report source provenance; do not probe for logging alone. Summarize local state
for bulk reads rather than emitting a record per file. During a rolling review
tail, the CLI holds terminal diagnostics until the tail is cleared or retained;
file records are written as they occur.

Report Git changes inside `internal/git`, not in workflow callers. Use command
results and existing readbacks for confirmation, not extra probes. Staging,
fetching, inspections and internal ref bookkeeping stay at DEBUG. Task-source
adapters share mutation diagnostics and own activation and closure; do not
repeat those milestones when the workflow records a receipt. Report each
confirmed part of a multi-write operation, not a blanket success. Omit no-ops
and retries that only observe earlier changes.

Use structured context such as component, operation, task, and attempt. Never
log whole environments, secrets, tokens, or credentials. Keep raw command
output, agent transcripts, commit messages, task content and URLs out of
diagnostics. Identify edits by field name, not value.

Do not write logging-only tests or assert diagnostic text. Persisted task events
and usage records are application data and remain testable contracts. See
[testing](testing.md#behavioral-assertions).
