# Agent profiles

Configure profiles in `$XDG_CONFIG_HOME/orpheus/config.yaml`, normally
`~/.config/orpheus/config.yaml`. Profiles select how to launch an agent, not which
task it should perform. Orpheus supplies a bootstrap instruction to read
`orpheus agent context` for the current task and execution constraints.

## Workflow context

`orpheus agent context` normally prints the full implementation, repair, or
review context. To opt in to compact Markdown for a new workflow:

```sh
ORPHEUS_EXPERIMENT_AGENT_CONTEXT=progressive orpheus task run op-123
```

`control` is the full presentation and the default when the variable is unset
or empty. Orpheus validates and records the choice when it first creates the
workflow. Repairs, retries, recovery, and fresh or resumed agent sessions use
that saved choice, not their current environment. A confirmed `task reset`
records its invocation’s choice on the new workflow, even if Preparation runs
later. Older workflows with no selection keep full context without enrollment.
Use `orpheus task show workflow op-123` (or `--json`) to inspect the recorded
selection. Sync conflict-resolution context is unchanged.

### Implementation and repair

Progressive context keeps the current assignment and handoff state. It directs
agents to `task show <id> --json` for the task description, design, and
acceptance criteria, and to exact review reads for assigned repairs. Before
reporting, read `repo config get <repo> summary-guidance --json` and
`agent done --help`. Read `task show workflow <id> --json` for cumulative
publication text only when needed. These reads are guidance, not workflow gates.

On a synthetic search-filter task, the initial context output went from 6,337
bytes (825 whitespace-separated words) in control to 1,803 bytes (258 words)
in progressive. A repair with one blocker, one advisory, and initialized
publication content went from 8,018 bytes (1,074 words) to 2,583 bytes (375
words). These figures measure only `agent context` output, not the cost of
subsequent reads or total session tokens.

### Review

Progressive review context gives code and architecture reviewers the same
read-only contract without replacing their configured focus or selected review
procedure. Before reviewing, run the exact `task show review` command in the
context. It identifies the workflow and attempt and returns the captured
requirements and full-task comparison; any repair delta supplements that
comparison. Original and latest-fix completion explanations stay inline.
Read historical findings only when relevant, and consult
`orpheus agent review add --help` before reporting. See [Reviews](reviews.md)
for finding authority and operator decisions.

On a synthetic repair review with two completions and one prior blocker,
`agent context` output went from 7,270 bytes (844 whitespace-separated words)
in control to 2,813 bytes (398 words) in progressive. The required scope read
was another 1,431 bytes of JSON. This measures output sizes, not model tokens
or the cost of optional reads or reporting help.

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
      interactive: true
    codex-reviewer:
      harness: codex
      model: gpt-5.4-mini
      interactive: false
    pi-implementer:
      harness: pi
      model: openai-codex/gpt-5.5
      thinking: high
      interactive: true
```

Choose models available through your installed harness and account. `model` is
required for structured profiles. `thinking` is optional. Override the implementer
for one task with `orpheus task run --agent pi-implementer <task-id>`.

Codex profiles launch `codex` interactively or `codex exec` non-interactively,
with `--model` and `--dangerously-bypass-approvals-and-sandbox`. These launches
bypass Codex approvals and sandboxing; use them only in a trusted environment.
When set, `thinking` becomes `-c model_reasoning_effort=<thinking>`.

Pi profiles launch `pi --model <model> --name <session_name> <prompt>`, add
`--thinking <thinking>` when configured, and use `--print` for non-interactive
execution. Orpheus formats session names as `(<task-id>) <task title>`, or just
`(<task-id>)` when no title exists.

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

Use raw profiles for a custom launch contract:

```yaml
agents:
  defaults:
    implementer: custom
  profiles:
    custom:
      command: pi
      args:
        - --name
        - "{{session_name}}"
        - "{{prompt}}"
```

Raw profiles run the configured executable and arguments without inferring a
harness, model, or telemetry support, even if the command is `pi` or `codex`.
`{{session_name}}` is available wherever `{{prompt}}` is supported. Put custom
instructions in the prompt argument; raw profiles cannot use `prompt_append` or
mix `command`/`args` with structured `harness`/`model` settings.

See [tasks](tasks.md#stats-and-usage) for usage reliability and cost estimates,
and [reviews](reviews.md#follow-up-session-resumption) for repair
session resumption.
