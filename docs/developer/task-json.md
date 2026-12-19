# Task JSON for agents and tooling

`task list --json` returns `TaskSummary[]`, or `[]` when no tasks match.
`task show <id> --json` returns one `Task`, including closed and cancelled tasks and epics.
`Task` extends the summary at the top level, not under a nested property.

`status --json` excludes closed and cancelled items. Of items projected as
`blocked`, it includes only those explicitly marked `blocked` in the task source.
Needs attention diagnostics remain visible. Hidden children still count toward
epic progress. The default sort places explicit blocks after active/ready epic
trees as standalone entries; date sorts keep their usual epic grouping.

`status --full --json` includes all blocked and terminal items in epic order.
`task list --json` keeps inventory grouping and includes blocked items by
default. JSON selection and order match the corresponding text view.

Native task-source `blocked` projects as `status: "blocked"` with
`detail: {"kind": "none"}` unless a readiness gate provides an explanation or a
relationship, policy, or operational diagnostic takes precedence. Dependency
details and epic progress remain available. Retained work does not replace
blocked status with idle or working, even when blocking leaves an unrecorded
process exit in the run history. Task details still report recorded work facts.

## Format definitions

The Go DTOs and their JSON tags define the fields, types, and omission rules:

- [Summary serializer](../../internal/cli/task_view_json.go):
  `taskViewJSONTaskSummary` and its conversion function are shared by list,
  status, and show. A summary uses `repository_name` and `issue_type`; `kind`
  belongs to `detail`, not the top level. Summaries retain projected status,
  priority, semantic detail, epic progress, and timestamps. Epic progress counts
  delivered children in `completed` and reports a separate `cancelled` count
  when nonzero. A childless epic has numeric zero completed and total counts.
  Timestamps are RFC 3339 strings or `null` if unknown. `detail.kind` is
  `lifecycle_run_conflict` when retained implementation history conflicts with
  the task lifecycle; `detail.attempt` identifies the affected run. For
  `review_checkout_recovery`, `detail.attempt` identifies the review waiting
  for a checkout recovery decision. `sync_conflict_recovery` identifies an
  unresolved branch-sync operation. `unexpected_pr_url` identifies an unstarted
  task carrying `orpheus.pr_url` metadata without local workflow history.
- [Detailed serializer](../../internal/cli/task_show_json.go):
  `taskViewJSONTask` embeds the summary and adds `description`, `design`,
  `acceptance_criteria`, and `external_ref` strings, plus `labels`. It also
  extends `relationships` with arrays. `cancel_reason` is present when a cancelled
  task has a reason.
  Empty text is `""`; absent labels are `[]`. `work` contains the recorded
  `directory`, `branch`, and `baseline_commit`, or is `null` when no work facts
  are recorded. An unavailable member of `work` is `null`. The recorded directory
  may no longer exist after cleanup. `pull_request` contains a recorded `url` or
  is `null`. Workflow observations take precedence over source metadata.
  `next_action` is an informational workflow action or `null`, not a grant of
  approval or consent. It is `null` while the task source has blocked the task.

Use these definitions rather than maintaining a separate schema copy. The
[workflow contract](../../internal/cli/task_show_json_workflow_test.go) compares
all serialized summary fields with detailed output for the same task state.
[Serialization tests](../../internal/cli/task_show_json_internal_test.go) cover
empty values and relationship normalization.

## Relationship direction

`relationships` contains direct edges, not a transitive graph. Summaries contain
only `parent` regardless of whether the parent is selected. Show also includes
the three arrays:

| Field | Meaning |
| --- | --- |
| `parent` | Containing epic ID, or `null` when absent. |
| `children` | Direct child IDs, including closed and cancelled children. |
| `dependencies` | Prerequisite IDs. These tasks block this task while incomplete. |
| `dependents` | IDs of tasks that depend on this task. This task blocks them while incomplete. |

Parents, children, and dependencies may reference other registered repositories.
Children include cross-repository members discovered from their owning sources.
Dependents are native source-local incoming edges; no cross-repository reverse index is maintained.
Parent-child edges are not dependency edges; open children require their immediate
parent epic to be in progress. Relationship arrays contain sorted,
deduplicated IDs; `[]` means none. Completed and unresolved references retain
their IDs. Values contain IDs only, with no per-relationship repository IDs,
`complete`, or `issues` fields.

## Task history

Default show output omits `history`. Use `task show <id> --json --history` for
chronological retained events, or `[]` if none are recorded. The
[history serializer](../../internal/cli/task_show_history.go) emits `at` (UTC RFC
3339), `kind`, `summary`, and a zero-based `workflow_index`. Run and review
attempt numbers are scoped to that workflow and can repeat after a reset.
Applicable facts include attempt/outcome, run launch provenance, branch sync
indexes, and follow-up task IDs. A historical `review_follow_up_created` event
records the created `follow_up_task_id`, the receipt time in `at`, and the owning
review. To inspect that review step, pass the event's `attempt` to
`task show review` with `workflow_index + 1` as `--workflow` and `review_step`
as `--step`. For `branch_sync_started`,
`branch_sync` also contains the checkpoint's `local_head`, `remote_head`, and
`merge_source` recorded before the sync. History does not expose
execution records, findings, review scope, completion explanations, or publication
bodies. Use `kind` and the semantic fields for tooling rather than parsing `summary`.

## Review inspection

`task show review <task-id> [review-attempt] --json` returns one object with
`task_id` and `repository_name`. See the [history and attempt DTOs](../../internal/cli/task_show_review_read.go)
and [step DTO](../../internal/cli/task_show_review_step.go).

| Selection | Additional fields |
| --- | --- |
| History | `current_workflow`, optional `workflow` filter, and `attempts` containing workflow, attempt, pipeline, status, and contract outcome. |
| Attempt | Captured `scope`, `required_steps`, `steps`, `pending_requirements`, and `follow_up_runs`. Steps include recorded outcomes, check commands and exit codes, and reviewer verdicts. A capped reviewer records `completed_repairs` and, once confirmed, `limit_route`. An override has outcome `overridden` and retains its `send-back` verdict. Skipped requirements have `outcome: "skipped"` and a `skip_reason`, but no step ID or process result; they are not listed as pending. Historical `created_tasks` receipts, when present, contain `task_id`, `recorded_at`, and the owning `step`. |
| Attempt + `--step <id>` | One occurrence with requirement, outcome, and `superseded`, plus applicable process result, execution, checkout verification, or manual assessment. `check_decisions` includes the effective disposition, recording time, and reason when provided. |

Workflow, attempt and step selectors are one-based. History defaults to all
workflows; numbered reads default to the current workflow. A requirement's
`step` points to its latest occurrence and is omitted if unstarted. The
`scope` contains captured requirements, full-task `baseline` and reviewed
`revision`, optional repair `delta_from`, and reviewed `destination`.

An interrupted check has `outcome: "interrupted"` and no `exit_code` or
process `result`. Its requirement stays pending until another occurrence
provides a result. The step detail records the interruption under `failure`.

A reviewer verdict is separate from process result and checkout verification.
`execution.model` is the selected model; `observed_model` is session evidence.
The exit records `finished_at`; interruption and start failure record
`observed_at` without an exit code. The last observed result can precede a later
check waiver. Raw stdout and stderr are not retained in these reads.

## Thread inspection

`task show thread <task-id> [thread-id] --json` defaults to the current workflow;
use `--workflow` for an earlier one. The list is an array of `id`, `status`
(`open` or `resolved`), and compact opening `preview`. Detail adds `revision`,
`opened_by`, ordered `comments` with full bodies, and separate `transitions`.
Actors include a role, pass, and the actual step occurrence or implementation
attempt. The [thread DTOs](../../internal/taskstate/thread.go) define all keys.

Empty lists are `[]`. Unknown workflows, attempts, steps, and thread IDs fail
without JSON. Terminal pre-cutover records remain inspectable without converting
or serializing their classified findings as threads.

## Workflow inspection

`task show workflow <task-id> --json` returns one object for the latest workflow
(or the unstarted task). It needs no active agent environment. It reads recorded
state and may probe local process liveness, but does not check the live checkout,
contact the PR provider, prompt, reconcile, or advance work. Closed and cancelled
tasks remain inspectable. A pending decision, interrupted execution, unsuccessful
review, or needs-attention route is data, not a read error. A required read or
projection failure returns a nonzero exit with stderr diagnostics and no JSON.

The [CLI serializer](../../internal/cli/task_workflow_json.go) defines all keys.
Keys are always present in their respective objects. Unavailable objects,
positions, observations, and optional scalar values are `null`. Empty lists are
`[]`, empty text is `""`, booleans are JSON booleans, and timestamps are UTC RFC 3339
strings with optional fractional seconds. All numbers used as positions, attempt
numbers, or selectors are one-based; only `workflow_count` can be zero. There is
no native task-source status, repository ID, or persistence version field.

### Identity and recorded work

| Field | Type and meaning |
| --- | --- |
| `task_id`, `repository_name`, `title` | Strings from the resolved task and registered repository. |
| `workflow`, `workflow_count` | Latest workflow number (integer or null) and number of recorded workflows (integer). |
| `config` | Object or null (null before a workflow exists): `work_directory` (`worktree` or `repo_root`), `implementer` (profile string or null when using defaults), `interactive` (boolean for subsequent implementation and repair launches), `review_pipeline` (pipeline/alias string or null when using defaults), `integration_flow` (string or null), and `pr_draft` (boolean or null). Null delivery settings inherit; false is an explicit override. |
| `phase` | String: `preparation`, `implementation`, `review`, `publication`, `external_review`, or `finalization`. With no recorded phase, `preparation` is the initial workflow position, not a recorded attempt. |
| `phase_number`, `phase_attempt` | Integers or null. Phase occurrence within this workflow, and attempt among phases of the same kind. |
| `step` | Object or null: `name` and `kind` are strings; `attempt` is the integer attempt of that step. `number` is the recorded review step occurrence (integer), or null for a phase-owned operation. |
| `branch_sync` | Integer or null; latest branch sync occurrence in the current external review phase. |
| `experiments` | Object mapping recorded experiment names to selected variant strings. An empty object means no recorded selections. Retired experiment selections remain recorded but no longer affect behavior. |
| `work` | Object or null: recorded `directory`, task `branch`, and `checkpoint_ref` strings, and `baseline` code identity. A recorded directory need not still exist. |
| `execution` | Object or null: `profile` and `purpose` strings and the `interactive` boolean recorded at launch for the projected agent effort. This is execution context, not proof of liveness or success. |
| `revision`, `start_revision` | Revision objects or null. `revision` is retained output for the current phase (the **reviewed** revision during publication); `start_revision` identifies a selected implementation input. |
| `scope` | Object or null: full-task comparison endpoints during review, `baseline` and `head` (commit strings or null). |
| `findings` | Array of finding references targeted by the current repair, otherwise empty. |
| `reset_pending` | Boolean: a restart was scheduled but preparation has not consumed it. A new workflow does not inherit the previous workflow's work, review, or publication facts. |
| `closure_intent_at`, `closure` | Timestamp or null for local closure intent; object or null for recorded closure, with `at` (timestamp) and `reason` (string). Intent is not closure. A terminal source task need not have an Orpheus closure receipt. |

A code identity is `{"commit": "…", "tree": "…"}` (both strings). A revision
object contains `number` (integer within the workflow) and `code` (code identity).
Finding references in the failed-check flow contain integers `workflow`,
`attempt`, and `step`, plus `finding` and `report_number` (integers or null).
Inspect the check result and its recorded decision with
`task show review <task-id> <attempt> --workflow <workflow> --step <step>`.
Neither `finding` nor `report_number` is a CLI selector. Use
`task show thread <task-id> [thread-id] --workflow <workflow>` for conversations.

### Publication

- `publication_content` is null until initialized, then contains authored strings
  `commit_subject`, `commit_body`, and `pr_description`. The boolean
  `publication_content_locked` becomes true at first delivery authorization and
  stays true across retries.
- `publication` is null when no publication plan is projected for the phase.
  It refers to the plan in effect, including during external review and finalization.
- `published` is null until the workflow has a recorded PR delivery. Otherwise
  it contains `input` (delivered input's code identity), `revision` (reviewed
  revision), `public_commit` and `pr_url` (strings). It is separate from the
  current plan and is not populated for a direct merge.

| Field of `publication` | Type and meaning |
| --- | --- |
| `phase_number` | Integer identifying the publication plan in the current workflow. |
| `review`, `review_outcome` | Review reference with integer `workflow` and `attempt` (same selectors as review inspection), and the review's outcome string. |
| `reviewed_destination`, `destination` | Objects with string `remote`, `branch`, and `commit`. The first is captured by review; the second is selected for publication. Neither is the task baseline. |
| `input` | Actual selected input: `code` (code identity), `retained_ref` (string; historical evidence, not proof of reachability), and `provenance` (`reviewed_output`, `operator_selected`, or `direct_sync_not_reviewed`). |
| `comparison` | Object with `relationship` and `changes` strings describing input versus reviewed code. It does not extend review approval to different input. |
| `flow`, `pr_draft` | Flow string (`pull-request` or `direct-merge`); draft is a boolean for PRs, null for direct merge. |
| `operation`, `effects` | String (`create-pr` or `direct-merge`) and array of human-readable strings describing planned effects, not receipts. |
| `consented`, `delivery_observed_at` | Whether `task run` recorded automatic authorization for this plan, and timestamp or null for observed PR or destination delivery. Authorization alone is not delivery. |
| `public_commit`, `public_tree`, `pr_url` | Strings or null. Prepared public history can differ from the input (e.g. Git hooks) and the eventual integrated commit. PR URL is recorded only on observed PR delivery. |
| `delivered` | Code identity of the verified public PR head or integrated destination commit, null until observed. This is not a review claim. |
| `pr_outcome` | Object with `state` (`merged` or `closed_unmerged`) and `observed_at` (timestamp) for a terminal PR observation. Null means no terminal observation, not necessarily an open PR. |

### Next action and pending decision

`next` is always an object. Its `action` is a continuation key:
`start_implementation`, `targeted_repair`, `review_follow_up`, `finish_implementation`,
`start_review`, `resume_review`, `recover_review_checkout`,
`prepare_publication`, `publish`, `await_decision`, `retry_finalization`,
`implementation_active`, `review_active`, `open_pr`, `completed`, or
`needs_attention`. `advice` is human-readable explanation (possibly empty).
`attempt` (integer), `step` (name string), and `pr_url` (string, including a
source-only PR when applicable) describe route-specific context or are null.
`review_follow_up` covers both dispatch and retry of a generic Send back;
its `attempt` identifies the originating review, not the implementation attempt.
`recovery` is null unless attached execution recovery was inspected. It contains
`condition` (`live`, `recoverable`, or `unverifiable`) and `reason` (diagnostic
key string). Liveness does not establish a successful exit.

`pending` is null when no typed decision is projected. Otherwise it contains
`kind` (string), `id` (opaque string scoped to the observed decision),
`responses` (array of legal response strings), and `findings` (array of
`{ref, title}` objects where `ref` is a finding reference and `title` is a string).
Compare IDs for equality only: an unchanged decision has the same ID; a change
to the owning effort or recorded workflow version changes it. IDs and responses
are informational, not CLI arguments or authorization; decisions still happen in
interactive `task run`. In particular, inspection does not revalidate the checkout
for a paused check; continuing may select fresh review if the branch tip changed.

| `kind` | Responses projected at that boundary |
| --- | --- |
| `repair_limit` | `pause`, `repair`, `skip_sender` (only when the next step is automated), and `to_manual`. A route is not approval. |
| `manual_review` | `pause`, `abort`, `approve`, and `request_changes`, regardless of thread status. The built-in assessment for an already-kept failed check omits `approve`. |
| `finding_dispositions` | `keep`, `waive`, `downgrade`, `pause`. Non-pause responses apply to the referenced blockers. |
| `publication_recovery` | `pause`, `authorize`. Authorizing recovery is not a recorded delivery. |

For example, the following are excerpts from paused review and interrupted
implementation output, respectively (unrelated fields omitted and ID shortened):

```json
{
  "phase": "review",
  "next": {"action": "resume_review", "advice": "", "attempt": 1, "step": "inspect", "pr_url": null, "recovery": null},
  "pending": {"id": "3f4b…", "kind": "manual_review", "responses": ["pause", "abort", "approve", "request_changes"], "findings": []}
}
```

```json
{
  "phase": "implementation",
  "execution": {"profile": "implementer", "purpose": "implementation", "interactive": false},
  "revision": null,
  "next": {
    "action": "implementation_active",
    "advice": "Task op-123: implementation attempt 1 stopped and is recoverable (supervisor_and_child_pids_absent); run `orpheus task run op-123` to reconcile the interruption and continue unfinished work from the existing files. Recovery does not imply a successful exit.",
    "attempt": 1,
    "step": null,
    "pr_url": null,
    "recovery": {"condition": "recoverable", "reason": "supervisor_and_child_pids_absent"}
  },
  "pending": null
}
```

## Read failures

Show completes required task, relationship-context, and local-state reads before
writing details. A required read failure produces a nonzero exit, stderr diagnostics,
and no JSON. Confirmed missing and unresolved references, blocked dependencies,
and other needs-attention projections are valid results, not read failures.
On an epic, `epic_progress.incomplete` marks partial child information.

List and status retain valid JSON arrays containing only task summaries on partial
repository failures and exit nonzero with repository-attributed stderr errors,
regardless of diagnostic flags. Epic progress includes `incomplete: true` when
child context is unavailable; its counts may be partial and must not imply
closure eligibility.
