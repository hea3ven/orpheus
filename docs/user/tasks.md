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
registered repository prefixes. `task show` includes direct relationships and
recorded work; add `--history` for retained events.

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

Existing format-2 workflow files need no conversion. Orpheus ignores retired
fields when reading and removes them from a file only on its next successful save.

Files in other formats are rejected, never imported or converted. Before
adopting format 2 from an unsupported format, stop old Orpheus
processes and archive outside the data root or discard only the old YAML files
in `$XDG_DATA_HOME/orpheus/repos/<repo-id>/tasks/` (default
`~/.local/share/orpheus/repos/<repo-id>/tasks/`). New work starts with empty local
workflow history. Existing checkouts and Git branches are not reset or removed.

Task definitions and lifecycle in Beads/Gig are unchanged. Do not delete the
repository data directory: it may contain managed task-source storage and
worktrees. The application does not perform this archival or deletion for you.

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
(task state, execution/review history, usage, and managed Gig or Beads storage),
then saves the registry without that repository. Later deletion failures may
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

`status` is the cross-repository action queue. It groups active and ready work into epic trees,
then shows blocked items as standalone rows. Closed and cancelled items are hidden.
Add `--full` to retain epic grouping for blocked children and include terminal items.
In the table, a childless epic shows `no child tasks`.
`task list` defaults to active tasks and epics, including blocked items, and keeps
its epic grouping. Both use the same projected statuses; these
are not the task source's lifecycle statuses.

`status` defaults to `--sort status`; `task list` defaults to `--sort created`.
Explicit `--sort created` or `--sort updated` uses newest-first ordering within
the usual epic grouping, without forcing blocked items to the end.

A native task-source `blocked` status projects as Blocked without adding an
explanation to DETAIL. Dependency and parent-gate explanations remain visible;
relationship, policy, and operational problems still require Needs attention.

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
`task show review` for findings and `task show workflow` for workflow decisions.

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

`orpheus task start <epic-id>` starts an eligible epic;
`orpheus task close <epic-id>` requires every direct child across registered
repositories to be verified as done or cancelled.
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
cancellation. For a PR closed without merging, first run `orpheus task sync
<task-id>` to record that outcome. Merged PRs go through normal finalization.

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
or continue review/publication through `task run` or `task sync` as directed.
Blocking does not take a reason or stop a running process.

Blocking an epic prevents new child starts and presents waiting children as
Blocked. Existing child executions and in-progress retries are not stopped.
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
protection and are unsupported unless you accept responsibility. The mutation lock
covers participating writers, not every entry point yet. Avoid simultaneous
uncoordinated edits. A lock also cannot undo completed SDK calls after an error or
crash. Lists and task details assembled across calls are not a single snapshot.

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

## Run a task

```sh
orpheus task run op-123
orpheus task dir op-123
```

Before an open task starts, `task run` checks its status projection. Blocked and
needs-attention tasks are rejected with the projected reason, before work directory
setup, lifecycle changes, or a new execution record. Fix the reported problem and
retry. In-progress tasks skip this eligibility gate, including dependency and parent
checks, so later relationship changes do not prevent retries, reviews, or repairs.
Run-state and target protections still apply.

Orpheus creates or reuses a deterministic task worktree and branch, then launches
the selected [agent profile](agents.md). Use `--agent <profile>` to override the
implementer. Use `--repo-root` on first dispatch to work in the registered
repository checkout instead. Both modes prepare the selected task branch from
`origin/<default-branch>` before launching the agent and record its starting commit
as the task baseline. Inspect it with text `orpheus task show <task-id>`.
The baseline does not change when a different integration destination is selected.
If prior runs exist without a recorded baseline, dispatch stops before preparation.
Preserve the checkout and explicitly repair the baseline using verified starting
context; Orpheus does not guess it from current HEAD or the default branch.

Initial repository-root setup requires a clean checkout on the registered default
branch or the matching task branch. Unrelated branches and divergent existing task
branches are refused rather than reset. Another non-closed task cannot own the
same repository root; branch names also cannot belong to another task.

The work directory is selected on first dispatch and stays fixed across retries,
repairs, and publication, even if the checked-out branch changes. Rerunning
`task run` advances the existing workflow rather than blindly launching another
implementer. It can resume [review](reviews.md), dispatch targeted repairs, or
prepare [publication](publication.md) after approval. A separate publication
decision supplies consent; approval alone does not authorize delivery. The last
recorded phase selects continuation: a PR URL does not prevent an already selected
implementation or repair. Use sync to reconcile external PR state. Verified direct
delivery skips external review: the same `task run` closes the task and attempts
safe cleanup. Use `task sync` to retry unfinished closure or cleanup without
repeating delivery.

If a repo-root agent exits without recording completion, rerun
`orpheus task run <task-id>` without `--repo-root`. Matching local run history and
task metadata allow continuation in the recorded directory and branch, preserving staged,
unstaged, and untracked changes. Setup does not fetch, merge, switch branches,
stash, reset, or commit. This also applies after failure or an interruption that
Orpheus can safely reconcile. Live or unverifiable processes still block a new
attempt. The agent starts a new session from the existing files, not the previous
conversation. Missing run history does not authorize dirty reuse.

## Restart a workflow

```sh
orpheus task reset op-123
orpheus task run op-123
```

`task reset` requires interactive confirmation showing the task, existing directory,
branch, and current changes. It schedules a restart without fetching, changing the
checkout, or launching an agent. Cancellation or unavailable input schedules nothing.
Inspect pending restarts with `task show workflow <task-id>`.

The next `task run` fetches the registered repository's default branch and restarts
from its latest remote commit, in the same task branch and directory. It discards
staged and unstaged tracked edits and non-ignored untracked files/directories,
**including edits made after confirmation**. No stash, backup, or WIP commit is made.
Preparation uses native `git reset --hard` to restore the baseline, followed by
`git clean -fd` to remove non-ignored untracked output. Git may overwrite or remove
ignored files that obstruct baseline restoration; unrelated ignored files remain.
The restored baseline's ignore rules govern cleanup, not discarded local edits
to ignore files.

Fetch failures leave the checkout untouched. Once Preparation records its target,
partial failures retry that commit rather than a newer remote tip. Successful
Preparation consumes the authorization; later runs preserve normal unfinished work.
Earlier executions, revisions, findings, and publication decisions remain history,
but the new workflow inherits no completion, approval, or publication consent.
Reset never rewrites remote branches or closes PRs. Live or unverifiable Orpheus
executions prevent reset. Workflow numbers appear in headers only after a restart.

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

## Stats and usage

```sh
orpheus task stats op-123
orpheus task stats --group week --view throughput
orpheus task stats --group month --view consumption \
  --from 2026-07-01 --to 2026-07-31 --repo my-repo
```

Per-task reports include implementation, review-agent, and terminal sync-conflict
executions. Rows show launch facts, process status/duration, session provenance,
usage, and estimated cost. Execution duration is measured from launch to an
observed child exit. Running, interrupted, and start-failed executions have no
measured duration. Totals separate execution purposes and count unknown usage
and cost instead of treating missing data as zero.

Aggregate views exclude epics. `--group` accepts `day`, `week`, or `month`;
`--from` and `--to` are inclusive, and `--repo` is repeatable.

| View | Date anchor and meaning |
| --- | --- |
| `throughput` | Resolution date; workflow duration from first implementation launch to resolution. |
| `implementation` | First implementation launch; completed launch-to-`agent done` work, usage, and failures. |
| `review` | First review activity; duration, repair cycles, findings, and distinct review outcomes. |
| `consumption` | Execution launch; usage and cost attributed to when each execution ran. |

Durations report median, p75, sample size, and known-data coverage. Token and
cost subtotals include measured executions, even when the subtotal is zero and
other executions are missing data. Medians and coverage still use only fully
measured tasks. Repair-cycle comparisons also include medians and coverage. Model comparisons use
`--view implementation-model`, `reviewer-model`, or `model-pair`, grouped by
model, harness, and thinking selection. Mixed, unknown, and manual-only cohorts
remain explicit. These are correlations, not proof that a model caused an outcome.

### Time and token interpretation

- Full task time starts at task creation. It is not a current stats table column.
- Workflow time starts at first implementation launch and includes review and waits.
- Per-task active agent time is process elapsed time, which can include interactive
  waits. Implementation aggregates instead sum launch-to-handoff time only when
  every implementation run has valid completion timestamps.
- Codex `cached_input` is a subset of `input`; do not add it again. Pi combines
  separate cache-read/write counts into `cached_input`, outside its `input` count.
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

Usage capture requires a structured Pi or Codex profile. Raw profiles remain
unknown even when their command launches one of those tools. Orpheus correlates
local JSONL logs by working directory, execution start, and session name where
available. For Pi, a fresh session must start during the execution and usage
must be bounded by an observed child exit. The session must start within two
minutes of launch. Timing proximity and unreadable usage do not break a tie
between Pi sessions. Doctor shares one header discovery pass for fresh Pi
executions, then reads only plausible logs for each execution. A previous single
match does not rule out newly available candidates. For resumed Pi executions,
doctor reads the recorded source directly and checks the pre-launch baseline
and execution window. The `GAP` column distinguishes `cost_only` from
`usage_missing` and other missing usage details. Losing a candidate log does not
resolve a prior ambiguity. Doctor with `--fix` records new ambiguity without
attaching telemetry or replacing previous capture facts, and repairs do not
resume Pi sessions with ambiguous attribution. For Pi Sync resolvers, doctor
uses the recorded execution directory when available. A match is not proof of
vendor billing identity.

Codex logs are under `$CODEX_HOME/sessions` or `~/.codex/sessions`. Pi lookup uses
`PI_CODING_AGENT_SESSION_DIR`, then `PI_CODING_AGENT_DIR/sessions`, then
`~/.pi/agent/sessions`. Concurrent sessions, missing logs, clock drift, or missing
usage fields can prevent capture. Resumed repairs count only a safely measured,
non-negative increment over the pre-launch session counters. For Pi, Orpheus
checks those counters against the log before launch and excludes entries after
exit, even when the log was reused before doctor ran. Pi can verify the cost
prefix when the token baseline is missing; the token delta stays unknown.
Equal Codex resume boundaries count as zero recorded tokens only when the
native log supports both totals before their respective launches. A counter
that contradicts unchanged usage between the launches leaves the delta unknown,
as does contradictory evidence without a timestamp. At equal totals, newly
reported components are detail, not usage increments. Reported components
must describe a consistent breakdown: known input and output must sum to the
total, with cached input and reasoning fitting within their respective counts.
A last-call count can contradict the cumulative total or its reported
components, but it is never added to usage or used as a resume boundary.
An unusable last-call breakdown does not erase a valid positive cumulative
measurement, but cannot support a verified zero delta.
Verification uses the reported total, including zero, and derives it
from input and output only if the total is absent. Compatible partial details
do not replace a measured checkpoint. Neither a partial counter nor an
unchanged live snapshot alone establishes a zero delta. Doctor also checks
ambiguous persisted totals against the native log before subtracting them,
since an older reader could store one component as if it were the total. Malformed
counter reports and unreadable log entries cannot establish zero. A later
partial count can add compatible detail without invalidating the measured
snapshot. If it disproves that snapshot, usage stays unknown until a new total
accounts for the previously reported counts, including non-read input; a reset
cannot erase them. If a valid total omits the cache count but other reports
show cache reads, Orpheus keeps the total and leaves the cache split and cost
unknown.

Orpheus estimates Codex costs using [Standard API rates](https://developers.openai.com/api/docs/pricing)
for the execution’s UTC start date. Usage spanning a price change is not split
across rates. Saved estimates keep their original rates.

For GPT-5.4, GPT-5.5, GPT-5.6 Sol/Terra/Luna, and GPT-6/GPT-6.2 Astra, an
estimate requires a fresh launch with a verified model and consistent token
counts. Aggregate input must be at most 272,000 tokens to rule out long-context
requests. For GPT-5.4 and GPT-5.5, Orpheus needs a recorded cache-read count
unless published rules for the start date rule out cache reads. An explicit
native zero is evidence; a zero stored without that provenance is not. For GPT-5.6 and Astra, the counts
must rule out cache writes:
either input is below [the 1,024-token cache minimum](https://developers.openai.com/api/docs/guides/prompt-caching#summary-of-model-differences),
or every input token was billed as a cache read. A resumed run cannot use its
source session’s model alone to qualify for pricing.

Capture can save eligible estimates, and `orpheus task stats` shows them from
recorded facts. `orpheus doctor --fix` fills missing Codex estimates from those
same facts without rereading session logs or changing usage, model, or session
data. When rates or the billable breakdown cannot be verified, cost stays
unknown while recorded tokens remain visible. Doctor rejects Codex usage that
conflicts with the recorded session, a prior native model observation, or a
fresh launch's recorded model. Once a recorded resume reuses a Codex session, doctor does not use
its cumulative counters to fill missing usage for the fresh source execution.
A verified resume delta can still be recovered if the source model and repair
selection differ; that difference leaves cost unknown. Missing reasoning detail
does not prevent pricing independently measured output tokens.

Pi totals include usage reported by assistant messages, tool results, dedicated
usage entries (such as cache warming), and summaries within the execution
window. Pi cost sums those `usage.cost.total` values before rounding to micro-dollars.
An explicit zero is still a Pi estimate
(`pi_reported_estimated`). A cost report alone does not establish a token count.
Missing Pi cost stays unknown rather than falling back to API pricing. Neither
estimate reconciles invoices or subscription charges. Estimates exclude pricing
variations such as long-context premiums, Batch/Flex/Fast rates, regions, and
cache-write pricing.

For missing data, inspect the row's reason, structured profile, session-log path,
and log retention. Avoid assigning sessions by hand or replacing unknowns with
zero. Run `orpheus doctor` to inspect recoverable telemetry. `--fix` can recover
a verified Pi cost without filling in missing tokens. Doctor and task stats
treat historical Codex and Pi zeros without recorded proof as unknown and leave the
stored records unchanged.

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
  policy, preserving handoffs, findings, process history, and usage. For interrupted
  review, inspect the checkout and audit findings before starting fresh review.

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
For completed delivery, `task sync <task-id>` and `task sync --all` can also retry.
If preparation was interrupted before Orpheus recorded a Git target, inspect
that checkout and remove it manually if appropriate.
Cleanup never forces removal or runs clean, stash, reset, or commit. It preserves
task branches, local history, logs, and backend records. Already absent worktrees
are harmless; incomplete Git registrations require manual repair.
