# Tasks

Tasks and epics belong to registered repositories. Each task source owns their lifecycle;
Orpheus records execution, review, and publication history. Operators choose
which work to run. Epics are planning containers, not executable tasks.

## Register and inspect work

```sh
orpheus repo add /path/to/repository
orpheus repo list
orpheus status
orpheus task list --repo my-repo
orpheus task show op-123
```

Registration defaults to gig, even when the repository contains local Beads state.
Use `orpheus repo add /path/to/repository --task-source beads` to select Beads,
or `--task-source gig` to select gig explicitly. Source selection is fixed at
registration.

`orpheus repo list` shows registration details in a human-readable table. For
agents and tooling, `orpheus repo list --json` returns an array in registration
order (`[]` when empty). Each object contains `id`, `name`, `path` (the registered
root), `remote`, `default_branch`, and a `task_source` object with `kind`
(`gig` or `beads`), `mode` (`managed` or `local`), and `prefix` (the task ID
prefix). These fields are always present; an unset value such as a missing
remote is an empty string.

Listing reads the registry without opening task sources or counting tasks. A
registry read failure reports an error on stderr, exits nonzero, and emits no
JSON.

For new managed Gig or Beads storage, choose a task prefix with
`orpheus repo add /path/to/repository --prefix op` (add `--task-source beads`
for Beads). The flag skips the prefix prompt. Without it, interactive registration
prompts with the repository ID as the default; noninteractive registration uses
that default. Existing repository-local Beads storage keeps its stored prefix
without prompting. An explicit matching prefix is accepted; a conflicting one
is rejected without changing storage or registration.

Prefixes cannot be empty, start with a hyphen, or contain whitespace, control
characters, or path separators. Managed Beads prefixes additionally use at most
64 ASCII letters, digits, underscores, or hyphens, start with a letter or
underscore, and cannot end with a hyphen. Values Beads would silently rewrite
(such as dotted prefixes) are rejected so stored and registered prefixes agree.
Prefixes must not collide with another registered repository's ID, name, or
prefix. Prefix selection applies only to new registrations; it does not rename
existing task IDs or import previous tasks.

Gig supports managed storage only. Orpheus creates and owns
`$XDG_DATA_HOME/orpheus/repos/<repo-id>/gig/tasks.db`, with the usual
`~/.local/share` fallback when `XDG_DATA_HOME` is unset. The database is local
SQLite state, not Git-synchronized task storage. No gig executable, daemon,
or manual database setup is needed. Repository-local gig stores are never
adopted. Back up the Orpheus data root, including gig databases, alongside your
repository backups. Do not remove a managed database to repair a read failure.
Missing or empty databases and physical storage failures produce errors rather
than empty inventories. Gig may tolerate malformed optional fields as empty
values. Its SDK applies schema upgrades when opening storage, including reads.
Managed paths cannot contain `%`, `?`, or `#`.

Existing registrations without a source field remain Beads registrations.
Explicit Beads registration uses an existing local Beads store or initializes
managed Beads storage. `orpheus repo beads-dir <repo>` prints that location and
reports an error for gig repositories. No task data is rewritten or imported.
There is no source-switching, migration, or import/export command.

Gig and Beads repositories can share one workspace. Task IDs resolve through
registered repository prefixes using the longest matching registered prefix
followed by `-`, independently of registration order. When overlapping prefixes
such as `luma` and `luma-core` are registered, `luma-core-a1b2c3` resolves to
`luma-core` while `luma-d4e5f6` resolves to `luma`. This precedence applies
consistently across task commands, parent and blocking dependency relationships,
and shell completion. `task show` includes direct relationships and recorded
work; add `--history` for retained events.

### Inspect effective repository configuration

`orpheus repo config get <repo>` shows a table of repository overrides, effective
values, their origins, and what each setting controls. When the terminal is
narrow, descriptions appear beneath the corresponding rows. Use
`orpheus repo config get <repo> summary-guidance` to read one setting, including
the full instructions given to agents.

Use `--json` on either form for scripts; see the
[repository configuration JSON format](../developer/repo-config-json.md).
These commands read current defaults and overrides, not choices already recorded
for a workflow. For available settings, run `orpheus repo config get --help`.

## Local workflow state

Before switching to format 4, finish active workflows (including any pending
publication or finalization) and stop older Orpheus processes before upgrading.
Existing format-3 and format-2 workflow files remain readable read-only for
inspection and statistics, without automatic migration or active continuation.
Leave historical workflow files in place for inspection. This upgrade does not
change task-source data, checkouts, or Git branches.

When another command holds a task or shared mutation lock, Orpheus waits
up to three seconds for that lock. If it becomes available, the command
continues. Otherwise the error names the operation and lock path. Check for
another running command and inspect any work already done before retrying.
Orpheus retries lock acquisition only, not the work itself. Do not delete
lock files to force a retry.

A supervisor returning from an attached agent waits without a timeout to
regain task ownership so it can record the result, even after cancellation.

## Remove a repository

```sh
orpheus repo remove <repo-id-name-or-prefix>
```

Removal is destructive and does not prompt. First ensure no task is running in
that repository and no other command is mutating it. Orpheus holds the existing
global mutation lock, but does not check active executions or coordinate with
other processes. Back up any managed tasks or history you need before removal.

Cross-repository dependencies and epic membership, incoming or outgoing, prevent
removal even for closed tasks. The error lists the repositories, task IDs, and
relationships to remove manually. An incomplete task-source relationship read
also refuses removal; repair the read failure first. Orpheus never detaches or
rewrites these relationships for you.

All owned worktrees, including unfinished tasks and worktrees without task
records, are removed through Git without force before any history, managed task
storage, or registration is deleted. Unsafe ownership, dirty or locked
worktrees, and missing directories still registered in Git require manual
repair. Errors identify affected paths. Inspect `git worktree list`, preserve or
commit changes, unlock only when appropriate, and repair registrations with Git;
use `git worktree prune --dry-run` to inspect stale entries before pruning.
Do not blindly delete directories. Retry `repo remove` after repair: worktrees
already removed stay removed, while task history, managed storage, and the
registration remain until all worktree cleanup succeeds.

After worktree cleanup, Orpheus deletes `repos/<repo-id>` under its data root
(task state, execution/review history, usage, Pi session logs, and managed Gig
or Beads storage), then saves the registry without that repository. Later deletion failures may
leave only some data; inspect the reported directory and repair permissions
before retrying. A registry-save failure leaves the registration but no owned
data. Local Beads can still be checked on retry. If managed storage was deleted,
the relationship check cannot complete: recover from your own backup or finish
cleanup manually and remove only the affected entry from
`$XDG_DATA_HOME/orpheus/registry.yaml` (default
`~/.local/share/orpheus/registry.yaml`). Do not initialize an empty replacement
source merely to bypass the check. Success is reported only after cleanup and
unregistration complete.

The original checkout, Git branches and remotes, unrelated worktrees,
repository-local Beads, and other repositories' data are preserved. Register the
same checkout again to start fresh; new managed storage can use a different
`--prefix`. Deleted managed tasks and history are not restored or migrated.

## Task views

`status` is the cross-repository action queue. It hides closed and cancelled
items and work blocked only by unfinished dependencies or an inactive parent
epic. Tasks and epics explicitly marked `blocked` in the task source stay
visible even under those conditions. With the default sort, they appear as
standalone rows after the active and ready epic trees.

Use `status --full` to see all blocked and terminal items in their epic trees.
`task list` includes all blocked items by default and keeps its epic grouping.
Epic progress counts hidden children too. A childless epic shows `no child tasks`.

`status` defaults to `--sort status`; `task list` defaults to `--sort created`.
Explicit `--sort created` or `--sort updated` uses newest-first ordering within
the usual epic grouping, without forcing blocked items to the end.

Both commands show projected statuses, not task-source lifecycle statuses.
A native `blocked` status adds no explanation to DETAIL, but applicable
dependency or parent explanations still appear. Relationship, policy, and
operational problems remain visible as Needs attention.

Useful inventory filters:

```sh
orpheus task list --query parser --type task --status ready
orpheus task list --created-after 2026-07-01 --updated-before 2026-08-01
```

`--type task|epic` and
`--status needs-attention|reviewing|working|idle|ready|blocked|closed|cancelled` are repeatable.
Select `closed` or `cancelled` explicitly to include terminal items in the list.
Values within one filter are alternatives; different filters intersect.
`--query` matches IDs and titles without case sensitivity. Date filters accept
`YYYY-MM-DD`; created/updated each support `--*-after` and `--*-before`.

For scripts, use JSON rather than parsing tables:

```sh
orpheus status --full --json
orpheus task list --repo my-repo --type task --json
orpheus task show op-123 --json
orpheus task show op-123 --history
```

List and status return arrays of task summaries with repository names and direct
parent IDs, even if a parent is not selected. Summaries omit requirements, work
paths, and histories.

Show returns one task, including closed and cancelled items, with projected status
and its explanation, task content, and direct relationships. Prerequisites block
the task; dependents are blocked by it. For epics, text includes direct child
summaries and progress. Show also includes recorded location, branch, baseline,
and PR facts when available. A recorded path may no longer exist, and the workflow
next action is informational.

Add `--history` to either format for chronological retained task events. Use
`task show review` for outcomes, `task show thread` for conversations, and
`task show workflow` for workflow decisions.

On partial repository failures, list and status retain successful task rows,
report repository-attributed errors to stderr regardless of diagnostic flags,
and exit nonzero. Show writes no JSON on required read failures. Blocked and
needs-attention tasks remain valid results.

Agents and tooling can use the [task JSON reference](../developer/task-json.md).

## Create and edit plans

```sh
orpheus task create --repo my-repo --title 'Add parser validation' \
  --description-file /tmp/task.md --acceptance-file /tmp/acceptance.md
orpheus task edit op-123 --external-ref TREX-1234
orpheus task edit op-123 --priority P1
```

Creation defaults to `--type task`; use `--type epic` for a planning container,
`--parent <epic-id>` for a child, and repeat `--blocked-by <id>` for prerequisites.
Without `--repo`, selection uses active Orpheus repository context, then an
unambiguous registered repository containing the current directory. Use `--help`
for editing fields and dependency flags.

Both `task create` and `task edit` accept `--priority` (`-p`) for tasks and epics.
Use `0`–`4` or `P0`–`P4`: critical, high, medium, low, backlog. Creation defaults
to P2 (medium); editing without the flag preserves the current priority. Explicit
P0 sets critical priority. Priority-only edits leave content, relationships,
ownership, and lifecycle unchanged; closed and cancelled items cannot be edited. The owning
task source stores priority, and existing task views and JSON show it using the
usual ordering.

Prerequisites can be tasks or epics in any registered repository. Add them with
`--blocked-by` on creation or `task edit <id> --add-block <id>`. They remain
unsatisfied until closed; filters such as `task list --repo` do not hide their
effect on readiness. Missing, ambiguous, or unreadable references require
attention and prevent initial task dispatch and epic activation. Parent and
dependency cycles, including circular waits between epic activation and child
completion, are rejected before editing.

Parents may be open or in-progress epics in any registered repository. Creation
with `--parent` and edits with `--parent <epic-id>` preserve the child's repository
ownership; `task edit <id> --parent ''` detaches it, even when its old parent is
unavailable. An open task or nested epic waits for its immediate parent to enter
progress, not for every ancestor to do so.

Epic progress and closure include every direct child across registered sources,
including terminal children and children excluded by repository or content filters.
Unavailable child inventories are reported as incomplete and prevent closure.
Epic views query registered sources for membership even when output is filtered.

Use `task edit <id> --remove-block <id>` to repair an unavailable prerequisite,
even after its repository is unregistered. Repeated additions and removals are
safe. These edges belong to the consuming task source; native source commands do
not enforce cross-repository readiness or show incoming cross-repository links.

`orpheus task start <epic-id>` activates an eligible epic;
`orpheus task close <epic-id>` requires every direct child across registered
repositories to be verified as done or cancelled. `orpheus task run` rejects
epics; activate an epic with `task start <epic-id>` and run its children with
`task run <child-task-id>`. Task-only workflow flags
(`--repo-root`, `--agent`, `--interactive`, `--pipeline`, `--integration-flow`, `--pr-draft`) are rejected on epics.
Task completion instead goes through review and publication. When working on the
Orpheus repository itself, agents must also follow the task-management restrictions
in [AGENTS.md](../../AGENTS.md).

## Cancel a task

```sh
orpheus task cancel op-123 --reason "Superseded by another plan"
```

Cancellation retires an ordinary task without marking it done. An unstarted
task cancels immediately. If the task has a dedicated worktree, Orpheus shows its
path and asks for interactive confirmation, defaulting to no. Repository-root
changes and local branches are left for you to handle.

An open PR, unresolved publication, or live or unverifiable execution blocks
cancellation. For a PR closed without merging, first run `orpheus task run
<task-id>` (or `orpheus task sync`) to record that outcome. Merged PRs go through normal finalization.

`task show` displays the outcome and optional reason. Use `task list --status
cancelled` to find retired tasks. A cancelled prerequisite still blocks its
dependents until you remove or replace the dependency with `task edit`.

## Block and unblock work

```sh
orpheus task block op-123
orpheus task unblock op-123
```

Both commands resolve the owning repository from the ID and support tasks and
epics in Beads and Gig. Blocking accepts open work and safely inactive
in-progress work, retaining content, relationships, Git facts, and all execution
and review history. Active or unverifiable executions, completion handoffs,
review decisions, and publication boundaries are refused without changes.
Wait for active work to finish; inspect `orpheus doctor` for unverifiable history,
or continue review/publication through `task run` as directed.
Blocking does not take a reason or stop a running process.

Blocking an epic prevents new child starts. Waiting children appear as Blocked
in `status --full` and `task list`. Existing child executions and in-progress
retries are not stopped.
Explicit unblocking restores the recorded open or in-progress lifecycle; items
blocked outside Orpheus without restoration information return to open. Repeated
commands are safe. Unblocking removes no dependencies and bypasses no readiness,
review, or publication gates.

This uses the source's native blocked status, **not a persistent manual hold**.
In particular, Gig can automatically reopen blocked work when prerequisites
finish. A later `task unblock` does not restore an obsolete in-progress lifecycle,
even after a subsequent native block. Native reopening may leave an open item
with execution history; existing history-consistency checks still apply. Inspect
the item and diagnostics rather than discarding history to restart it.

## Gig behavior and recovery

Gig uses its native SDK behavior. Starting a child can advance its immediate open
parent, but Orpheus initial dispatch and epic-start checks already require that
parent to be in progress. Closing a prerequisite can reopen native blocked
dependents, including items blocked with `task block`. Dependency and parent
blocking alone remains a projection rather than a native lifecycle mutation. Gig
may reopen native blocked dependents after cancellation, but Orpheus still blocks
work on a cancelled prerequisite as long as the dependency remains.

Managed storage is for Orpheus to mutate. Direct external writes bypass its
protection and are unsupported unless you accept responsibility. Independent tasks
can record progress while other commands change shared repository resources.
Avoid simultaneous uncoordinated edits. A lock cannot undo completed SDK calls
after an error or crash. Lists and task details assembled across calls are not a single snapshot.

If creation reports a created ID with an error, inspect that task and repair its
dependencies with `task edit`. Do not repeat `task create`. Failed edits may have
saved content or some relationships. A failed dispatch can leave branch/worktree
facts and a start-attempt timestamp on an open task; retry the same dispatch.
Closure can succeed even if subsequent unblocking fails. Inspect the task and its
dependents, since retrying an already closed task does not replay unblocking.

Follow-up creation and review-history recording are separate writes. After a crash
or recording failure, inspect existing source tasks before repeating creation to
avoid duplicates. SDK calls cannot be interrupted directly while in flight.
See [task sources](../developer/task-sources.md) for mapping and storage limits.

## Start, configure, and run a task

```sh
orpheus task start op-123 [--repo-root[=false]] [--agent <profile>] [--pipeline <name>] [--interactive[=false]] [--integration-flow <flow>] [--pr-draft true|false]
orpheus task config op-123 [--agent <profile>] [--pipeline <name>] [--repo-root[=false]] [--interactive[=false]] [--integration-flow <flow>] [--pr-draft true|false]
orpheus task run op-123
orpheus task dir op-123
```

`task start <task-id>` initializes an intent-only workflow for an open task
with optional durable workflow settings: `--repo-root` or `--repo-root=false`
(override the default [work directory](#default-work-directory) to use the
registered repository checkout or a dedicated worktree), `--agent <profile>`
(implementer profile override), `--interactive` (enable operator input for
implementation and repair), and `--pipeline <name>` (review pipeline name
or repository alias override). It validates task eligibility and configured
profile/pipeline names, captures experiment selections, and persists the
workflow without running Git commands or changing task-source status from
`open`. Started-but-unprepared tasks remain `Ready to run` in `status` and
`task list`, and their recorded configuration is visible in
`task show workflow <task-id>` (text and `--json`).

Set `--integration-flow pull-request` or `--integration-flow direct-merge` and
`--pr-draft true|false` to override [delivery defaults](publication.md).

`task config <task-id>` edits durable workflow configuration on an active
workflow. Pass an empty string (`""`) to `--agent`, `--pipeline`, `--integration-flow` or `--pr-draft` to clear an
override back to repository/global defaults. `--repo-root` and
`--repo-root=false` are permitted only before Preparation establishes a
checkout; once Preparation has established the work directory, work-directory
mode is fixed while other options remain editable. In-progress publication keeps its selected delivery options.

Implementation and repair agents run non-interactively by default. Use
`orpheus task config op-123 --interactive` to enable interaction or
`orpheus task config op-123 --interactive=false` to disable it. The choice
applies to subsequent launches, including resumed repairs. It does not change
running agents or past execution records. Agent reviews and sync conflict
resolution always run non-interactively. Manual review and destructive recovery
still require operator input.

When both stdout and stderr are terminals, non-interactive agents (implementation,
repair, agent review, and sync conflict resolution) and automated checks render
live output in a rolling display on stderr; when either stream is redirected,
child stdout and stderr pass through separately without rolling redraws.
Interactive implementation and repair sessions (`--interactive`) are an exception:
they attach operator stdin and connect directly to the terminal's stdout and
stderr streams instead of using the rolling display, while deferring terminal
diagnostics until the session exits.

Running `task run <task-id>` directly on an unstarted eligible task auto-starts
a workflow with default settings (the resolved [work directory](#default-work-directory),
non-interactive default implementer, repository/global review pipeline) and
advances in one command.
`task run` accepts no setup or override flags; it always reads the persisted
workflow configuration.

Before an open task starts or prepares, Orpheus checks its initial eligibility
(parent epic, dependencies, required external reference, and absence of
unexpected PR metadata). Blocked and needs-attention tasks are rejected before
work directory setup, lifecycle changes, or a new execution record. Fix the
reported problem and retry. In-progress tasks skip this eligibility gate,
including dependency and parent checks, so later relationship changes do not
prevent retries, reviews, or repairs. Run-state and target protections still
apply.

Preparation establishes the task checkout in the recorded work-directory mode
(and handles interrupted initial setup or authorized resets), activates the task
in the task source, prepares the selected task branch from
`origin/<default-branch>`, and records its starting commit as the task baseline.
Implementation then launches the selected [agent profile](agents.md). Inspect
the baseline with text `orpheus task show <task-id>`.
The baseline does not change when a different integration destination is selected.
If prior runs exist without a recorded baseline, dispatch stops before preparation.
Preserve the checkout and explicitly repair the baseline using verified starting
context; Orpheus does not guess it from current HEAD or the default branch.

Initial repository-root setup requires a clean checkout on the registered default
branch or the matching task branch. Unrelated branches and divergent existing task
branches are refused rather than reset. Another non-closed task cannot own the
same repository root; branch names also cannot belong to another task.

Once Preparation establishes the workflow context (work directory, task branch,
baseline, and checkpoint reference), it stays authoritative across retries,
repairs, and publication. Rerunning `task run` advances the existing workflow
rather than repeating Preparation or blindly launching another implementer. It
can retry incomplete implementation, resume [review](reviews.md), dispatch
repairs from a saved send-back, or automatically [publish](publication.md) all
committed output after review passes. The last recorded phase selects
continuation: a PR URL does not prevent an already selected implementation or
repair. After PR delivery stops for external review, rerun
`task run <task-id>` to poll PR state, merge the integration branch into an open
PR branch, finalize a merged PR, or retry pending closure and worktree cleanup
(including on already-closed tasks). Verified direct delivery skips external
review: the same `task run` closes the task and attempts safe cleanup. Use
`task sync` to batch-reconcile published PRs and pending finalization across all
registered repositories.

Retrying an incomplete, failed, or recoverably interrupted implementation—or
resuming a previously saved review send-back—transitions directly to
Implementation without repeating Preparation, repository-wide ownership checks,
remote or branch-name validation, baseline verification, or task-source metadata
reconciliation. Before launching a resumed implementation effort, Orpheus
confirms only that the recorded work directory exists as a Git checkout on the
expected task branch (skipping duplicate verification when Review already
checked the checkout in the same invocation). If the directory is missing or the
checkout is on another branch or detached HEAD, `task run` stops with an
actionable error rather than recreating the worktree or switching branches;
restore or repair the checkout manually before retrying. Continuation in both
dedicated worktrees and repository-root workflows preserves staged, unstaged,
and untracked changes without fetching, merging, switching branches, stashing,
resetting, or committing. Live or unverifiable processes still block a new
attempt. Initial retries start a fresh agent session from the existing files;
repairs follow the [follow-up session resumption](reviews.md#follow-up-session-resumption)
rules. Missing local history does not authorize dirty repository-root setup.

## Restart a workflow

```sh
orpheus task reset op-123 [--repo-root[=false]] [--agent <profile>] [--pipeline <name>] [--interactive[=false]] [--integration-flow <flow>] [--pr-draft true|false]
orpheus task run op-123
```

`task reset` requires interactive confirmation showing the task, existing directory
(and destination directory when changing work-directory mode), branch, and current
changes. It schedules a restart without fetching, changing the checkout, or launching
an agent. Cancellation or unavailable input schedules nothing. Inspect pending
restarts and scheduled workflow configuration with `task show workflow <task-id>`.

Configuration flags follow the same semantics as `task start` and `task config`:
omitted flags preserve the previous workflow's settings. Pass `--interactive`
or `--interactive=false` to change the agent interaction mode, `--repo-root` or
`--repo-root=false` to switch work-directory mode on reset, and `--agent`,
`--pipeline`, `--integration-flow` or `--pr-draft` to override or clear individual
settings. Overrides are validated before confirmation, and
prior workflow history remains immutable. Task branch names do not change during
a reset.

The next `task run` fetches the registered repository's default branch and restarts
from its latest remote commit, discarding staged and unstaged tracked edits and
non-ignored untracked files/directories in the existing checkout, **including edits
made after confirmation**. No stash, backup, or WIP commit is made. Preparation
always performs the uniform reset/clean on the existing checkout first (`git reset
--hard` followed by `git clean -fd`):

- **Same mode:** restores the baseline in the existing task branch and directory.
  Git may overwrite or remove ignored files that obstruct baseline restoration;
  unrelated ignored files remain. The restored baseline's ignore rules govern
  cleanup, not discarded local edits to ignore files.
- **Worktree to repository root (`--repo-root`):** pre-verifies repository-root
  availability (no other non-closed task owns it), cleanliness, default-branch
  checkout, and unlocked worktree state before mutating the old worktree; resets
  and cleans the old worktree while retaining public history refs and the baseline
  checkpoint; removes the clean worktree without force (including ignored files
  inside it); checks out the reset task branch in the repository root; and updates
  task-source metadata.
- **Repository root to worktree (`--repo-root=false`):** resets and cleans the
  repository root, switches the repository root back to the registered default
  branch to release the task branch ref, creates the dedicated worktree on the
  existing reset branch, and updates task-source metadata.

Fetch and pre-verification failures leave the checkout untouched. Once Preparation
records its reset target, partial failures—including interrupted cross-mode
migrations or metadata updates—retry idempotently against that recorded commit
rather than selecting a newer remote tip. Successful Preparation consumes the
authorization; later runs preserve normal unfinished work. Earlier executions,
revisions, threads, and publication records remain history, but the new workflow
inherits no completion, approval, or publication state. Reset never rewrites
remote branches or closes PRs. Live or unverifiable Orpheus executions prevent
reset. Workflow numbers appear in headers only after a restart.

## Task branch names

Configure the global template in Orpheus `config.yaml`:

```yaml
tasks:
  branch_template: "feature/{{external_ref}}/{{task_title}}"
```

```sh
orpheus repo config get my-repo branch-template
orpheus repo config set my-repo branch-template 'work/{{task_id}}-{{task_title}}'
orpheus repo config set my-repo branch-template ''
```

Selection is repository override, global template, then `orpheus/{{task_id}}`.
Clearing a repository override inherits the global value. Placeholders are
`{{task_id}}`, `{{external_ref}}`, and `{{task_title}}`. Missing required values
fail before creating a branch/worktree or writing task metadata.

Dynamic values retain letters, digits, `_`, and `-`. Other character runs become
one `-`, with leading/trailing replacement dashes removed. Dynamic values cannot
introduce `/`; literal template slashes create branch namespaces. The rendered
name must be a valid Git branch, differ from the registered default branch, and
not already be recorded for another task.

Once prepared, the branch remains authoritative despite later configuration
changes, in both work-directory modes.

## Default work directory

New workflows default to a dedicated `worktree`. Set a global default in Orpheus
`config.yaml`:

```yaml
tasks:
  work_directory: repo-root
```

Inspect, override, or clear a repository default:

```sh
orpheus repo config get my-repo work-directory
orpheus repo config set my-repo work-directory repo-root
orpheus repo config set my-repo work-directory worktree
orpheus repo config set my-repo work-directory ''
```

Supported values are `worktree` and `repo-root`; an empty repository value
restores inheritance. Invalid values are rejected without changing an existing
setting. New workflows started by `task start` or auto-started by `task run`
resolve explicit `--repo-root` / `--repo-root=false`, repository override,
global setting, then built-in `worktree`. Explicit `--repo-root=false` on
`task start` selects a dedicated worktree even when the default is `repo-root`.

The selected mode is persisted on the workflow (`worktree` or `repo_root` in
workflow JSON) and does not change if defaults are edited later. Started and
recovered workflows keep their recorded mode, pre-preparation `task config`
edits still apply, and `task reset` retains the previous workflow's mode unless
`--repo-root` or `--repo-root=false` is passed. Work directory and
[integration flow](publication.md#integration-flow-and-destination) are
independent: neither setting implies the other.

## Stats and usage

```sh
orpheus task stats
orpheus task stats --detail
orpheus task stats op-123
orpheus task stats --view throughput
orpheus task stats --view consumption --group month \
  --from 2026-07-01 --to 2026-07-31 --repo my-repo --detail
orpheus task stats --view model-pair --detail
orpheus task stats --experiment review_scope
orpheus task stats --experiment review_scope --control full --detail
```

Running `orpheus task stats` without a task ID, `--view`, or `--experiment`
displays a compact weekly recap combining completed-task volume, median
workflow time (`Flow`), repaired-task fraction, mean tokens, and mean estimated
USD. Pass filters, `--group`, or `--detail` without `--view` or `--experiment`
to slice or expand the recap.

Per-task reports (`orpheus task stats <task-id>`) inspect any task or epic and
include implementation, review-agent, and terminal sync-conflict executions.
Rows show launch facts, process status, timing, session provenance, usage, and
estimated cost. Purpose and combined totals sum measured times only.
`ELAPSED_COVERAGE` and `TIMING_COVERAGE` show how many executions contributed
to elapsed time and to the working/agent/tool breakdown, respectively. A dash
means unknown, not zero. Totals also count unknown usage and cost.

The weekly recap, all seven explicit aggregate views, and experiment
comparisons operate on the same population of closed non-epic tasks, attributed
to their UTC completion date (finalization closure, latest task-closed event,
source `ClosedAt`, then source `CompletedAt`). Cancelled, open, in-progress,
blocked, and unknown-status tasks are excluded, and closed tasks with no
completion date are counted separately outside period totals. Every selected
task includes all of its recorded implementation, AI review, and terminal
sync-conflict executions—even work done before the date window or before a
workflow reset.

`--from` and `--to` are inclusive UTC `YYYY-MM-DD` boundaries; omitting both
defaults to the current UTC ISO week through today plus the three previous UTC
weeks. `--repo` matches registered repository IDs or names and is repeatable;
unselected repositories are skipped before reading. `--group` accepts `day`,
`week`, `month`, or `all` (pooled) and defaults to `week` for the recap and
time views, and `all` for model and experiment views. Compact default reports
target 80-column terminals; pass `--detail` to append distributions, totals,
role breakdowns, exact model selections, pricing bases, and coverage without
changing selection or grouping.

| View | Default group | Focus |
| --- | --- | --- |
| `throughput` | `week` | Completed volume, median Full, Flow, and Agent durations, and Flow p75. |
| `consumption` | `week` | Whole-task known totals and per-task means for tokens and estimated USD; `--detail` adds role breakdowns. |
| `implementation` | `week` | Built tasks, median handoff and build working time, implementation failures, and mean build cost. |
| `review` | `week` | Reviewed tasks, median review interval duration, first-pass and repaired fractions, and operational failures. |
| `implementation-model` | `all` | Whole-task medians and mean usage grouped by implementer selection (`--detail` adds build-only breakdown). |
| `reviewer-model` | `all` | Whole-task medians and mean usage grouped by AI reviewer selection (`--detail` adds AI review breakdown and manual participation). |
| `model-pair` | `all` | Whole-task medians and mean estimated USD by `(implementer, reviewer)` pairing in separate columns. |

Default durations are medians (except explicit p75) and default token and cost
averages are arithmetic means over complete tasks. Known subtotals sum all
measured executions—including measured parts of incomplete tasks—and mark
partial subtotals with `*` without distorting complete-sample means. Measured
zeros remain distinct from unknown (`-`), and nonzero amounts smaller than the
display unit render as `<$0.01` or `<1s` in compact tables (with micro-dollar
precision in `--detail`). Model labels keep exact underlying selections
(observed model when available, harness, and thinking level) while showing
compact, unambiguous names across the selected range (`@harness` and `:effort`
qualifiers appear only where they vary, alongside explicit `mixed`, `unknown`,
`manual`, `checks-only`, and `unreviewed` groups). Model views describe the
observed task mix, not controlled benchmarks.

### Experiment comparisons

Use `orpheus task stats --experiment <name>` to compare recorded arms of any
active or historical experiment across the shared completed-task metrics:

```sh
orpheus task stats --experiment review_scope
orpheus task stats --experiment review_scope --group week
orpheus task stats --experiment my_experiment --control baseline --detail
```

- **Assignment:** When creating a workflow (`task start`, an auto-starting
  `task run`, or `task reset`), Orpheus assigns each registered experiment
  independently and uniformly at random across its variants unless its
  environment variable explicitly overrides the selection (unset or empty
  values use random assignment; invalid values fail without changing state).
  Resuming or retrying keeps the recorded selections. For reporting, Orpheus
  reads workflow selections captured at workflow creation—not the current
  environment or active workflow configuration—across every workflow that
  contributed implementation, review, or sync work. Empty reset placeholders
  are ignored. Tasks with one consistent arm across contributing workflows are
  counted once under that arm; two distinct recorded arms are reported as
  `mixed` (even if other selections are missing); missing selections or tasks
  with no contributing history are reported as `unrecorded`. Both exclusion
  counts are shown outside lift calculations and reconcile with the
  completed-task total.
- **Control selection:** Registered experiments can supply a catalog control arm
  (for example, `full` for `review_scope`). Pass `--control <arm>` to override
  the control or to compare a historical experiment not in the active catalog.
  When no control is identified, the named control has no observations, or only
  the control arm is present, Orpheus shows raw arm summaries instead of
  fabricating a baseline. With `--group day|week|month`, each period compares
  only against that period's own control.
- **Report structure and scopes:** Compact comparisons, control-free raw arm
  summaries, and `--detail` break metrics into five ordered sections so
  operators can separate end-to-end task outcomes from individual agent roles:
  - **Task throughput:** whole-task `Full task time` (task creation to closure),
    `Implementation lifecycle` (first implementation launch to closure,
    including external review; called `Flow` in other views), and whole-task
    `Agent time` across all participating roles.
  - **Task consumption:** whole-task `Tokens` and estimated USD `Cost` across
    all participating roles.
  - **Implementation:** per-task sums across all implementation runs (including
    retries, repairs, and resets) for `Elapsed time`, `Agent time`, `Tool time`,
    `Tokens`, and `Cost`.
  - **Review:** `Attempts` (internal review rounds, including manual and
    checks-only rounds; multiple reviewers in one round count as one attempt)
    alongside AI reviewer `Elapsed time`, `Agent time`, `Tool time`, `Tokens`,
    and `Cost`.
  - **Sync conflict resolver:** per-task sums across terminal sync-conflict
    resolver executions for `Elapsed time`, `Agent time`, `Tool time`, `Tokens`,
    and `Cost`.
- **Denominators and coverage:** Role metrics are summed per task before
  computing arm means, and role averages include only tasks where that role
  participated (for example, if 2 of 10 tasks used the sync conflict resolver at
  `$5` each, its mean is `$5` with participation shown as `2/10`). Each role
  section heading displays per-arm participation; `Review` distinguishes
  `reviewed` tasks (the denominator for `Attempts`) from `AI`-reviewed tasks
  (the denominator for AI review timing and consumption) whenever they differ.
  Role `Elapsed time` sums each execution's launch-to-exit duration (excluding
  gaps between executions), so concurrent agent executions contribute their
  individual durations rather than a wall-clock span. Missing or incomplete
  measurements remain distinct from measured zeros (`-` vs `0s`, `0`, `$0.00`),
  do not contribute to the corresponding mean, and appear in section-attributed
  measurement coverage notes.
- **Comparisons and spread:** Each observed variant is compared independently
  against the control on per-task means, showing signed relative lift and a
  zero-centered variant `+/- 1 SD` spread plot (using sample standard deviation)
  plus an `in`/`out` indicator for whether the control mean falls within the
  variant band (including endpoints). Zero-valued control means show absolute
  change without percentage lift or relative plot; arms with fewer than two
  observations omit SD, bands, or the `in`/`out` indicator as appropriate.
  Rates (`Repaired`, and `First pass` in `--detail`) show counts and signed
  percentage-point (`pp`) differences. `--detail` adds per-section distributions
  (per-arm counts, participation, means, medians, sample SDs, and absolute and
  relative band limits), supporting whole-task `Working`, `Tools`, `Review
  intervals`, and `Executions` distributions, review outcomes, repeat-review
  counts, known totals, and pricing bases.
- **Interpretation:** Comparing role sections alongside task totals shows both
  the direct effect on a targeted activity (such as AI review under
  `review_scope`) and downstream consequences on implementation or whole-task
  time and cost. Negative lift means less time, effort, or consumption, not
  necessarily worse quality. The `+/- 1 SD` band describes observed task
  variation—it is not a confidence interval or statistical significance test.

### Time and token interpretation

- **Full task time** runs from task creation in the task source to closure.
- **Flow (workflow time)** runs from first implementation launch to closure and includes reviews, waits, and retries.
- **Elapsed time** runs from launch to observed child exit, including interactive
  waits. Running, interrupted, and start-failed executions have no measured
  elapsed time. Implementation aggregates still sum launch-to-handoff time
  only when every implementation run has valid completion timestamps.
- **Working time** covers active turns, excluding pauses between turns and
  explicit waits for operator input. **Tool time** counts time spent running
  one or more tools, counting overlapping and nested calls once. **Agent time**
  is working time minus tool time, not a measure of model compute time.
- For structured Pi sessions, Orpheus measures
  from the user message (or first assistant request on a continuation) through
  the final assistant response, using Pi's message timestamps and durations.
  Pi timestamps tool results as it sends them. When durations show that
  calls ran in parallel and all fit before the first result, Orpheus uses
  that result as their shared end so delivery delays don't add tool time.
  Sequential calls retain their separate intervals. Question tools such as
  `question` and `questionnaire` count as waits unless other tools are working
  concurrently.
  Pi records nested calls without start times. Orpheus subtracts a lone nested
  question from an isolated tool. If Pi dropped calls at its 256-call limit or
  a question may overlap sibling work, the breakdown stays unknown unless
  other tools worked throughout the parent call.
  Steering queued during a tool batch continues the same turn. A
  prompt created after the last result starts a new turn, and multiple queued
  follow-ups delivered together share a turn.
- For structured Codex sessions, Orpheus measures completed and aborted
  turns using recorded durations or paired lifecycle timestamps. It places
  tool execution durations at item completion, falling back to item start
  and end times when available. Overlapping turns and tool calls across the
  root and its subagents count once. A `request_user_input` wait excludes
  only the waiting thread’s idle time. Call requests and output text alone
  do not establish tool duration.
- For structured Antigravity sessions, Orpheus reads the matching
  `conversations/<conversation-id>.db` files read-only. Working time runs
  from each user input through its final completed planner response, including
  generation and orchestration. Generic tools count from execution start, not
  creation. Orpheus excludes `ask_question` and recorded `WAITING` intervals
  but counts concurrent work in the same conversation or its subagents once.
  Each execution needs a completed root turn in its own window, a root entry
  and unambiguous subagent links in `conversation_summaries.db`, matching
  transcripts, and supported step metadata with consistent clocks and tool
  status history. Insufficient timing evidence leaves the breakdown unknown
  without preventing best-effort transcript token and cost capture.
- Orpheus cannot identify waits hidden inside ordinary commands. It does not
  guess from inactivity. Missing durations or incomplete turns can leave the
  breakdown unknown even when tokens and cost are available. Resumed executions
  use only their own window of the shared log.
- Codex `cached_input` is a subset of `input`; do not add it again. Pi combines
  separate cache-read/write counts into `cached_input`, outside its `input` count.
  Antigravity reports additive counts where `input` is non-cached input,
  `cached_input` is `cache_read_tokens` outside `input`, and `total` equals
  `input + cached_input + output`.
- Reasoning output can overlap output. Prefer harness-reported `total`; do not
  derive cross-harness totals by adding normalized fields blindly. For Pi
  assistant messages, the fallback adds input and output only, excluding cached
  input. A zero total contradicted by positive cache (including one-hour writes)
  or reasoning counts leaves tokens unknown. Other usage entries need a reported
  total.

### Capture reliability and cost

Orpheus attempts usage capture after every started implementation, repair,
reviewer, or Sync conflict agent, including failed and canceled executions.
Failures before process startup do not trigger session matching. Capture is
best-effort: it neither changes the execution outcome nor reruns the agent.

Usage capture requires a structured Pi, Codex, or Antigravity profile. Raw
profiles remain unknown even when their command launches one of those tools.
Orpheus correlates local session logs by recorded session path where available,
or by working directory, execution window, and session name. Fresh structured Pi
executions write to unique `.jsonl` files under
`$XDG_DATA_HOME/orpheus/repos/<repo-id>/sessions/<task-id>/` (default
`~/.local/share/orpheus/repos/<repo-id>/sessions/<task-id>/`) via
`--session <path>`, so live capture and `orpheus doctor` read the recorded file
directly without scanning `~/.pi/agent/sessions`, and automated Orpheus sessions
do not appear in `pi --resume`. Historical Pi records without a recorded session
path fall back to scanning `PI_CODING_AGENT_SESSION_DIR`, then
`PI_CODING_AGENT_DIR/sessions`, then `~/.pi/agent/sessions`. Codex logs live
under `$CODEX_HOME/sessions` or `~/.codex/sessions`; Antigravity lookup reads
`conversation_summaries.db` and
`brain/<conversation-id>/.system_generated/logs/transcript.jsonl` under
`$ANTIGRAVITY_CLI_DIR` or `~/.gemini/antigravity-cli`.

- **Fresh vs. resumed sessions:** Fresh structured Pi launches read their
  allocated per-repo session file directly. Fresh Codex and Antigravity launches
  (and historical Pi records without a recorded session path) scan candidate
  session headers in the execution's working directory (excluding Codex subagent
  rollouts and Antigravity child subagent conversations) and require a unique
  match starting within the execution window. Resumed runs read the recorded
  source session directly and sum only turns/messages inside the execution's
  time window.
- **Subagent rollup (Codex and Antigravity):** After matching a root Codex or
  Antigravity session, Orpheus traverses transitive descendant subagent logs
  (Codex `parent_thread_id` rollouts and Antigravity `conversation_parents` /
  `parent_conversation_id` child conversations), slices each subagent's turns to
  the execution's time window, prices each subagent turn under its own observed
  model and effective-dated rate, and rolls those tokens and costs into the
  execution's totals for both live capture and `orpheus doctor --fix`. Subagents
  remain excluded from top-level session matching and follow-up resume, and the
  execution's recorded session ID and log path continue to point to the root
  session.
- **Interrupted runs and truncated logs:** Interrupted executions without an
  observed exit timestamp can still be recovered by `orpheus doctor`, bounded by
  the start of any later execution that resumed the same session. Incomplete
  trailing JSONL lines from a crash are ignored while earlier complete lines are
  preserved.
- **Ambiguity and conflicts:** Multiple matching candidate sessions leave usage
  `ambiguous` with candidate details in `orpheus doctor` without mutating stored
  task state. Doctor also refuses to overwrite an already-recorded session ID
  with a conflicting session.

Orpheus distinguishes two kinds of **Estimated Cost** (see [GLOSSARY.md](../../GLOSSARY.md)):

- **Harness-Reported Cost (`pi_reported_estimated`):** Pi sums `usage.cost.total`
  across assistant messages, tool results, dedicated usage entries, and summaries
  within the execution window before rounding to micro-dollars. An explicit
  `$0.000000` is still a recorded Pi estimate. Missing Pi cost stays **Unknown
  Cost** rather than falling back to API pricing.
- **API-Equivalent Cost (`estimated_api_equivalent`):** Codex and Antigravity
  estimate cost per turn in memory from public Standard API rates
  ([OpenAI](https://developers.openai.com/api/docs/pricing),
  [Google Gemini](https://ai.google.dev/gemini-api/docs/pricing), and
  [Anthropic](https://platform.claude.com/docs/en/about-claude/pricing))
  selected by the execution's UTC start date, then persist the execution-level
  total (along with contributing rate snapshots when multiple models contribute
  to one execution). For Codex, turns above 272,000 input tokens apply
  long-context multipliers (`2×` input/cache rates, `1.5×` output rate), and
  cache-write-billed models (`gpt-5.6-*` and `gpt-6*`) estimate non-read input
  at the 30-minute cache-write rate (`1.25×` base input) when a turn has at
  least 1,024 input tokens without an explicit `cache_write_input_tokens`
  count. For Antigravity, Orpheus sums `PLANNER_RESPONSE` and `CHECKPOINT`
  steps, normalizes model effort suffixes (`-low`, `-medium`, `-high`,
  `-xhigh`, `-max`), prices Gemini 4 (`gemini-4-hydrogen`, `gemini-4-neon`, and
  effective-dated `gemini-4-carbon`) and Claude 5.5 (`claude-opus-5-5`,
  `claude-sonnet-5-5`, applying the 5-minute `1.25×` cache-write estimate to
  non-cached input when total prompt input is at least 512 tokens), and leaves
  models without published Standard API rates (such as
  `gemini-pro-orchestrator*`) as **Unknown Cost** without failing token capture.

Read-only inspection commands (`orpheus task stats`, `orpheus task show`) report
persisted usage and cost records directly without estimating missing costs at
read time. Neither cost kind reconciles invoices or subscription charges.

For missing data, inspect the row's reason, structured profile, session-log path,
and log retention. Run `orpheus doctor` to preview recoverable telemetry and
`orpheus doctor --fix` to persist missing usage, session, timing, or cost facts.
A `timing_only` gap can be repaired from the retained session without
replacing recorded tokens, cost, or session data. When a
Codex or Antigravity execution already has stored token usage without a cost
and its session log is no longer on disk, `orpheus doctor --fix` falls back to
estimating API-equivalent cost from the stored usage breakdown at standard
context rates.

### Recalculate recorded usage

After a change to log parsing, subagent accounting, or pricing, preview fresh
measurements before replacing recorded values:

```sh
orpheus doctor --recalculate-usage
orpheus doctor --recalculate-usage --fix
```

This mode checks only usage and costs across all registered repositories. It
includes complete measurements, earlier workflows, and closed tasks with
writable records. It uses the same session matching, resume boundaries, and
subagent accounting as live capture. Missing, unreadable, ambiguous, or
conflicting logs leave existing measurements intact. This includes missing
logs for known subagents and invalid token counts within the execution window.
For resumed runs or runs with an end time, Doctor also needs timestamps to
assign usage to the correct execution. Doctor can recover earlier turns from
a log that ends mid-write, but a complete final record that fails to decode
prevents replacement, even without a trailing newline.

Codex recalculation rejects duplicate rollouts and missing or conflicting
parent links in spawn, fork, or replay metadata. For a resumed run, Doctor
needs a reliable starting value for each cumulative counter it subtracts.
A later complete snapshot before the resume can restore missing or disputed
values. Doctor combines matching snapshots of the same total before pricing
the turn once. A standalone last-turn report must supply at least two of
input, output, and total tokens, even if a reported count is zero. It cannot
resolve a baseline dispute.
Doctor preserves recorded measurements if even a partial last-turn report
could duplicate another, if the last turn contradicts the cumulative increase,
or if a turn reports more cached tokens than input tokens.

When a Codex count covers multiple turns, Doctor separates the last turn
when reported. If the available counts cannot establish which model rates
apply, whether a turn exceeded the long-context threshold, or whether
an individual turn qualified for estimated cache writes, Doctor keeps
the fresh token totals and reports an unknown cost. A positive aggregate
write count can still leave another turn's writes unmeasured.

Antigravity requires a root conversation entry in `conversation_summaries.db`
even when the transcript path is recorded. Recalculation skips affected roots
if parent links disagree or a linked transcript has no readable records.

For sync-conflict resolution, recalculation searches only the recorded worktree
when available.

There is no fallback to stored tokens. If fresh tokens cannot be priced,
`--fix` replaces the old estimate with unknown cost. Task stats and aggregate
reports then use the new measurements. Run plain `doctor --fix` separately
for other repairs.

## Recovery and cleanup

```sh
orpheus doctor
orpheus doctor --fix
```

`orpheus task show workflow <task-id>` inspects execution recovery without
reconciling state, launching an agent, or capturing output. Its JSON form includes
`Next.Recovery.Condition` and `Reason`; text shows the reason and safe next action.

- **Live** means the supervisor or child was observed running. Wait for it to
  finish before continuing.
- **Unverifiable** means process evidence is missing or the probe failed. This
  is uncertainty, not proof of activity. Inspect `orpheus doctor` and verify the
  supervisor and child have stopped before retrying. Replacement agents and
  revision capture remain blocked while execution is uncertain.
- **Recoverable** means the recorded process observations permit interruption
  recovery. `task run` reconciles the attempt and uses the existing retry/repair
  policy, preserving handoffs, submitted comments, process history, and usage. For
  interrupted review, inspect the checkout and retained verdict before starting fresh review.

A completion handoff does not establish process success. If that attempt's
successful exit and handoff are both already persisted, `task run` finishes
implementation capture and persistence before checking review readiness, without
launching another implementer. Interrupted capture reuses an already-retained
commit without staging later leftovers. Dirty checkout changes do not prevent
recording that output, but block review until deliberate operator cleanup.
Failed or interrupted attempts retain their handoff but still need continuation;
repository-root retries preserve their existing files. Repairs may resume only an
eligible session from the current workflow, retaining its exact source execution
and cumulative usage baseline. Missing usage remains unknown, not zero.

Recovery is conservative if Orpheus is killed before PID persistence or before
an observed exit is saved: some work may repeat. Do not infer success from absent
processes. Coordinate commands for one task; concurrent controllers are unsupported.

Plain doctor diagnoses local state without changing it. `--fix` attempts safe
repairs, including interrupted executions, recoverable usage, and closed-task
worktree cleanup. See [diagnostic logging](logging.md) for terminal log flags.

Finalization, cancellation, and `doctor --fix` use the same worktree ownership
checks. After confirming a terminal task status, metadata, local
state, deterministic path, branch, and lock state, Orpheus attempts native
`git worktree remove` without force. Plain doctor reports `cleanup_pending`
without testing cleanliness or removing files.

Git permits ignored build outputs but refuses tracked or non-ignored untracked
changes. A failed cleanup leaves the task closed or cancelled and reports the
retained path and reason. After addressing the issue, run `doctor --fix` to retry.
For completed delivery, `task run <task-id>` and `task sync` can also retry.
If preparation was interrupted before Orpheus recorded a Git target, inspect
that checkout and remove it manually if appropriate.
Cleanup never forces removal or runs clean, stash, reset, or commit. It preserves
task branches, local history, logs, and backend records. Already absent worktrees
are harmless; incomplete Git registrations require manual repair.
