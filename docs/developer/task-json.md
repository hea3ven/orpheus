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
details and epic progress remain available.

## Format definitions

The Go DTOs and their JSON tags define the fields, types, and omission rules:

- [Summary serializer](../../internal/cli/task_view_json.go):
  `taskViewJSONTaskSummary` and its conversion function are shared by list,
  status, and show. A summary uses `repository_name` and `issue_type`; `kind`
  belongs to `detail`, not the top level. Summaries retain projected status,
  priority, semantic detail, epic progress, and timestamps. Epic progress counts
  delivered children in `completed` and reports a separate `cancelled` count
  when nonzero. A childless epic has numeric zero completed and total counts.
  Timestamps are RFC 3339 strings or `null` if unknown.
- [Detailed serializer](../../internal/cli/task_show_json.go):
  `taskViewJSONTask` embeds the summary and adds `description`, `design`,
  `acceptance_criteria`, and `external_ref` strings, plus `labels`. It also
  extends `relationships` with arrays. `cancel_reason` is present when a cancelled
  task has a reason.
  Empty text is `""`; absent labels are `[]`. Execution and
  review history are excluded.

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

## Read failures

Show completes required task, relationship-context, and local-state reads before
writing JSON. A required read failure produces a nonzero exit, stderr diagnostics,
and no JSON. Confirmed missing references, blocked dependencies, and other
needs-attention projections are valid results, not read failures.

List and status retain valid JSON arrays containing only task summaries on partial
repository failures and exit nonzero with repository-attributed stderr diagnostics,
even without `--verbose`. Epic progress includes `incomplete: true` when child
context is unavailable; its counts may be partial and must not imply closure
eligibility.
