# Task JSON for agents and tooling

`task list --json` returns `TaskSummary[]`, or `[]` when no tasks match.
`task show <id> --json` returns one `Task`, including closed and cancelled tasks and epics.
`Task` extends the summary at the top level, not under a nested property.

`status --json` includes blocked items after active/ready epic trees as standalone
entries and excludes closed and cancelled items. `status --full --json` retains
epic ordering, including blocked children and terminal items. `task list --json` keeps inventory
grouping; date sorts keep their usual chronological ordering instead of placing
blocked items last. JSON order matches the corresponding text view.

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
  unresolved branch-sync operation.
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
indexes, and follow-up task IDs. A `review_follow_up_created` event uses the
public `finding_number`, or `review_step` for an audit-only report. To follow the
link with `task show review`, use `workflow_index + 1` as `--workflow` and
`review_step` as `--step` when no finding number is present. For `branch_sync_started`,
`branch_sync` also contains the checkpoint's `local_head`, `remote_head`, and
`merge_source` recorded before the sync. History does not expose
execution records, findings, review scope, completion explanations, or publication
bodies. Use `kind` and the semantic fields for tooling rather than parsing `summary`.

## Review inspection

`task show review <task-id> [review-attempt] [finding-number] --json` returns one
object with `task_id` and `repository_name`. The four shapes are defined by
[history and attempt DTOs](../../internal/cli/task_show_review_read.go), the
[step DTO](../../internal/cli/task_show_review_step.go), and the
[finding DTO](../../internal/cli/task_show_review_finding.go).

| Selection | Additional fields |
| --- | --- |
| History | `current_workflow` (omitted if none), optional `workflow` filter, and `attempts`. Each attempt includes `workflow`, `attempt`, `pipeline`, `status` (workflow-facing review state), `outcome` (evaluated contract result), and `findings`. |
| Attempt | The attempt summary, recorded times and policy facts, `scope`, `required_steps`, `steps`, `pending_requirements`, `follow_up_runs`, and `created_tasks`. |
| Attempt + `--step <id>` | The selected occurrence with identity, requirement, outcome, and `superseded`. Includes observed `result`, reviewer `execution`, manual `assessment`, and other execution observations when recorded. `findings` contains authoritative references; `audit_findings` contains separate report content with `audit_reason`, no public ID or status. |
| Attempt + finding number | The authoritative finding with owning `step`, full description, any suggested action and proposal, `status_reason`, `status_recorded_at`, optional `type_change`, and recorded follow-up links. |

Use the attempt's `workflow` as `--workflow` and its `attempt` as the first positional
number. Workflow numbers are one-based here (unlike `workflow_index` in task
events). Without `--workflow`, history lists all workflows, and numbered reads
select within the current workflow. `steps[].id` selects a recorded occurrence;
a requirement's `step` points to its latest occurrence and is omitted if unstarted.
`pending_requirements` lists required-step IDs whose latest result is pending or
unstarted. It does not imply the attempt can advance. `scope` contains captured
requirements, full-task `baseline` and reviewed `revision`, optional repair
`delta_from`, and the reviewed `destination`. Retained refs are historical evidence,
not a promise of current Git reachability.

Finding references contain exactly `id`, `title`, `type`, and `status`. IDs number
only authoritative findings within an attempt; use the ID as the second
positional number. Follow-up links use the same finding IDs. `waived` reflects a
recorded waiver or dismissal; `fixed` reflects an explicit addressed decision.
Other findings are `open` regardless of type, linked repair runs, created tasks,
or later reviews. A recorded promotion or downgrade is reported separately as
`type_change`. Unrecorded status reasons and timestamps are `""` and `null`.
Created-task receipts from audit-only reports are still recorded side effects:
`created_tasks` links them by `step` instead of `finding`, and the audit report
includes its own `created_task` receipt.

Core lists (`attempts`, `required_steps`, `steps`, `pending_requirements`,
`findings`, `audit_findings`, and follow-up lists) are `[]` when empty.

When a manual assessment requests changes, `assessment.targets` records links
to the earlier findings it targeted, separate from the step's own `findings`.
Use each target's `workflow`, `attempt`, and `finding` to read it. An audit-only
target instead links to its `step` and identifies the report by title and audit reason.

Optional observations are absent when not recorded. Reviewer `execution.model` is
the launch selection; `observed_model` is separate session evidence. An attempt's
`last_result_observed_at` reports the latest recorded result or assessment
boundary, even while the attempt is running or paused. It is not the time the
attempt completed: a waiver can be recorded after the last check exited. In a
step's `result`, `finished_at` records an observed exit; interruption or failed
start instead uses `observed_at`, with no exit code or duration. Step detail does not contain
process stdout or stderr. Invalid selectors, missing workflow/attempt/step/finding
selections, and required read failures exit nonzero without JSON. A failed review
or an empty history is valid data.

## Read failures

Show completes required task, relationship-context, and local-state reads before
writing details. A required read failure produces a nonzero exit, stderr diagnostics,
and no JSON. Confirmed missing and unresolved references, blocked dependencies,
and other needs-attention projections are valid results, not read failures.
On an epic, `epic_progress.incomplete` marks partial child information.

List and status retain valid JSON arrays containing only task summaries on partial
repository failures and exit nonzero with repository-attributed stderr diagnostics,
even without `--verbose`. Epic progress includes `incomplete: true` when child
context is unavailable; its counts may be partial and must not imply closure
eligibility.
