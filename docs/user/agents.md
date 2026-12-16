# Agent profiles

Configure profiles in `$XDG_CONFIG_HOME/orpheus/config.yaml`, normally
`~/.config/orpheus/config.yaml`. Profiles select how to launch an agent, not which
task it should perform. Orpheus supplies a bootstrap instruction to read
`orpheus agent context` for the current task and execution constraints.

Interaction mode belongs to the [task workflow](tasks.md#start-configure-and-run-a-task),
not the profile. Implementation and repair default to non-interactive. To use
the same profile interactively, pass `--interactive` to `task start` or
`task config`. Agent reviews and sync conflict resolution always run
non-interactively, even when they use the implementer profile.

## Workflow context

`orpheus agent context` prints compact Markdown for implementation, repair, and
review, including resumed workflows. `ORPHEUS_EXPERIMENT_AGENT_CONTEXT` is no
longer used. Historical selections remain visible in
`orpheus task show workflow <id>` (or `--json`) while that workflow is current.
Sync conflict-resolution context is unchanged.

### Implementation and repair

Context shows the current assignment and handoff state. It directs agents to
`task show <id> --json` for the task description, design, and acceptance criteria,
and to exact review reads for assigned repairs. Before reporting, read
`repo config get <repo> summary-guidance --json` and `agent done --help`.
Read `task show workflow <id> --json` for cumulative publication text only when
needed. These reads are guidance, not workflow gates.

### Review

Code and architecture reviewers get the same read-only contract without replacing
their configured focus. Before reviewing, run the exact `task show review`
command in the context. It identifies the workflow and attempt and returns the
captured requirements and full-task comparison; any repair delta supplements
that comparison. The [incremental review experiment](reviews.md#incremental-ai-review-experiment)
can focus a repeat review on changes since that reviewer last completed a review.
Original and latest-fix completion explanations stay inline.
Read review threads on demand with `orpheus task show thread`. Consult
`orpheus agent thread --help` before posting and finish with
`orpheus agent review verdict approve` or `orpheus agent review verdict send-back`. See [Reviews](reviews.md) for
finding authority and operator decisions.

## Structured profiles

Structured profiles let Orpheus construct the command and capture supported
session usage:

```yaml
agents:
  defaults:
    implementer: codex-implementer
    reviewer: codex-reviewer
    sync_conflict_resolver: codex-reviewer
  profiles:
    codex-implementer:
      harness: codex
      model: gpt-5.4
      thinking: high
    codex-reviewer:
      harness: codex
      model: gpt-5.4-mini
    pi-implementer:
      harness: pi
      model: openai-codex/gpt-5.5
      thinking: high
    antigravity-implementer:
      harness: antigravity
      model: gemini-2.5-pro
      thinking: high
```

Choose models available through your installed harness and account. `model` is
required for structured profiles. `thinking` is optional. Override the implementer
for one task with `orpheus task start --agent pi-implementer <task-id>`, update an
active workflow with `orpheus task config --agent pi-implementer <task-id>`, or
reconfigure it on restart with `orpheus task reset --agent pi-implementer <task-id>`.

Codex profiles launch `codex` interactively or `codex exec` non-interactively,
with `--model` and `--dangerously-bypass-approvals-and-sandbox`. These launches
bypass Codex approvals and sandboxing; use them only in a trusted environment.
When set, `thinking` becomes `-c model_reasoning_effort=<thinking>`.

Pi profiles launch `pi --session <path> --model <model> --name <session_name> <prompt>`,
adding `--thinking <thinking>` when configured and `--print` for non-interactive
execution. Orpheus formats session names as `(<task-id>) <task title>`, or just
`(<task-id>)` when no title exists. Each fresh structured Pi execution
(implementation, agent review, and sync-conflict resolution) gets a unique
`.jsonl` file under `$XDG_DATA_HOME/orpheus/repos/<repo-id>/sessions/<task-id>/`
(default `~/.local/share/orpheus/repos/<repo-id>/sessions/<task-id>/`), keeping
automated Orpheus transcripts out of `~/.pi/agent/sessions` and separate from
manual `pi --resume` history. Compatible follow-up repairs resume the
implementer's recorded session file with `--session <source-log-path>`, and
`orpheus repo remove` removes the repository's `sessions/` directory along with
the rest of `repos/<repo-id>`.

Antigravity profiles launch `agy` with `--model <model>`,
`--dangerously-skip-permissions`, optional `--effort <thinking>`, and
`--prompt-interactive <prompt>` for interactive execution or `--print <prompt>`
otherwise. These launches auto-approve all tool permission requests without
prompting; use them only in a trusted environment. Orpheus prefixes the
effective prompt with `<session_name> - `, matching Codex, detects the native
conversation for session attribution, and passes `--conversation <id>` on
compatible follow-up repairs.

`agents.defaults.sync_conflict_resolver` is optional. If unset, open-PR sync
conflict repair uses the implementer profile. The reviewer default applies to
`agent_review` pipeline steps.

## Supplemental instructions

Structured profiles accept literal `prompt_append` text after Orpheus' bootstrap
prompt. One-line and YAML multiline strings are supported; blank values are
ignored. For example, add this field to a structured reviewer profile:

```yaml
prompt_append: |
  Review module boundaries, dependency direction, and data ownership.
  Explain concrete implementation risks rather than style preferences.
```

The effective prompt also appears in `ORPHEUS_AGENT_PROMPT`. Supplemental text
does not replace the current task context or reporting contract.

## Raw commands

Use raw profiles for a custom launch contract. A command shared across roles can
read `ORPHEUS_AGENT_PURPOSE`: `implementation` (including repairs), `review`,
or `conflict_resolution`.

```yaml
agents:
  defaults:
    implementer: custom
  profiles:
    custom:
      command: pi
      args:
        - --print
        - --name
        - "{{session_name}}"
        - "{{prompt}}"
```

Raw profiles run the configured executable and arguments without inferring a
harness, model, or telemetry support, even if the command is `pi`, `codex`, or
`agy`. Orpheus does not add or remove mode flags for raw commands. It passes
operator stdin only for interactive launches. Choose arguments appropriate for
the intended mode.

`{{session_name}}` is available wherever `{{prompt}}` is supported. Put custom
instructions in the prompt argument; raw profiles cannot use `prompt_append` or
mix `command`/`args` with structured `harness`/`model` settings.

See [tasks](tasks.md#stats-and-usage) for usage reliability and cost estimates,
and [reviews](reviews.md#follow-up-session-resumption) for repair
session resumption.
