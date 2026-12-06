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
- **INFO:** decisions or milestones that add to normal output, such as the
  selected review pipeline or whether implementation starts a fresh session or
  resumes an earlier one. Do not repeat progress headings or step output.
- **WARN:** one event at the point where work continues despite a consequential
  loss, such as leaving usage unknown when Pi or Codex sessions cannot be
  distinguished. Unsupported usage capture, expected absence, and recovered
  retries do not by themselves merit warnings.
- **ERROR:** an unexpected failure that prevents the requested work or a
  meaningful part of it from completing. For example, a review may stop because
  workflow state could not be saved. Report that impact once, not the underlying
  error at every layer. Findings, failed checks handled by the review workflow,
  deliberate pauses, and cancellation are not operational errors by themselves.

Return actionable errors so the CLI can display them once even when diagnostics
are off. Do not log the same text on the way up or add a diagnostic that merely
repeats a result, warning, or prompt already shown to the operator. During a
rolling review tail, the CLI holds terminal diagnostics until the tail is
cleared or retained; file records are written as they occur.

Use structured context such as component, operation, task, and attempt. Never
log whole environments, secrets, tokens, or credentials. Keep raw command
output and agent transcripts out of diagnostics.

Do not write logging-only tests or assert diagnostic text. Persisted task events
and usage records are application data and remain testable contracts. See
[testing](testing.md#behavioral-assertions).
