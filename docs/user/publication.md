# Publication

**Running `orpheus task run <task-id>` authorizes delivery of all committed
output after [task review](reviews.md) passes.** Manual and automated pipelines
continue directly into publication. There is no separate publication prompt or
terminal requirement for delivery. Configure the task before running it.

```sh
orpheus task start op-123 --integration-flow pull-request --pr-draft true
orpheus task config op-123 --pr-draft false
orpheus task show workflow op-123 --json
orpheus task config op-123 --integration-flow '' --pr-draft ''
```

Each setting resolves independently: task override, repository setting, global
setting, then built-in default (`pull-request`, `false`). An empty value restores
inheritance. [Task reset](tasks.md#restart-a-workflow) accepts the same flags and
preserves omitted settings. Once publication starts, retries keep its selected
flow and PR mode even if configuration changes.

Publication uses the clean committed HEAD of the owned task branch. Commits
added, amended or rewritten after review, including during an interruption,
do not trigger another review or confirmation. Neither do changes committed
by hooks, synchronization or conflict resolution. Inspect `task show workflow`
to distinguish the reviewed revision, selected publication input and actual
delivery. The original review does not cover subsequent changes.

Commit or otherwise resolve uncommitted changes and non-ignored untracked
files yourself. Publication does not stage or discard them. Review admission,
read-only checks and controller-requested repair reviews still apply. The
operator decides when manual changes warrant repeating review. Destructive
recovery still requires explicit confirmation from a terminal.

Rerun `orpheus task run <task-id>` to resume interrupted publication. It reuses
completed work. PR delivery stops for external review; direct delivery closes
the task and attempts safe worktree cleanup in the same run.

The work directory and integration flow are independent. Both worktree and
repository-root tasks publish the task branch after review passes. Choosing
`--repo-root` or configuring `work-directory` as `repo-root` does not select
`direct-merge`, and selecting `direct-merge` does not select `repo-root`.
Preparation selects the task branch before the agent starts; publication uses
that recorded branch without moving changes from the default branch.

## Integration flow and destination

The default flow is `pull-request`. Set a global default in Orpheus `config.yaml`:

```yaml
publication:
  integration_flow: direct-merge
```

Inspect, override, or clear a repository default:

```sh
orpheus repo config get my-repo integration-flow
orpheus repo config set my-repo integration-flow direct-merge
orpheus repo config set my-repo integration-flow ''
```

Initial review entry captures the registered default branch as the workflow's
fixed destination. Later review, publication, sync, and default/configuration
edits do not retarget it. There is no destination editor. Selecting another
base/destination needs a future dedicated flow.

The same destination branch advancing does not itself require re-review. Its
current tip is recorded for publication; an interrupted direct delivery
reconciles its retained checkpoint rather than mistaking its own push for a new
selection. This never permits force-pushing over unexpected remote work, stale
writes, bypassing active executions, discarding dirty files, or unresolved
conflicts. Accepted operations needing reconciliation cannot be casually retargeted.

| Flow | What Orpheus does |
| --- | --- |
| `pull-request` | Squash authorized input in the existing task checkout, push the recorded public commit, and create/recover the operation's PR, and record verified delivery. The task stays open until merge reconciliation. |
| `direct-merge` | Prepare public history once and locally sync the fixed destination. Fast-forward the destination to the exact synchronized task tip, record that result, then push only the destination and verify delivery. Close the task and attempt safe cleanup in the same run. |

Direct delivery synchronizes the destination into the public task branch locally.
Each direct-sync attempt fetches the current destination tip without failing on
pre-sync drift. If the branches diverged, this sync creates the merge commit that
joins their histories. Integration then fast-forwards the destination without a
second merge commit. If the tips are already identical, no branch update is needed.
If the remote destination advances between local synchronization and fast-forward,
`task run` automatically appends a new synchronization attempt and continues in
the same run. If pushing the destination is rejected after local fast-forward,
Orpheus invalidates that integration entry and guides explicit recovery before
continuing with a fresh sync and integration inside the same publication phase.
Conflicts use the configured sync-conflict resolver. Neither clean sync nor resolver
edits run another task-review pipeline; the actual output and resolver execution
are recorded as not separately reviewed. Direct delivery never queries or
creates a PR or pushes the task branch.

The exact synchronized commit and tree are saved before destination push.
Retries reuse that result and recognize a push that already reached it. Verified
delivery permits separately retryable source closure. Closure retries do not
squash, sync, integrate, or push again.

## Draft or ready-for-review PRs

PRs default to ready for review. Set the initial mode globally:

```yaml
publication:
  pr_draft: false
```

Override or restore inheritance per repository:

```sh
orpheus repo config get my-repo pr-draft
orpheus repo config set my-repo pr-draft true
orpheus repo config set my-repo pr-draft false
orpheus repo config set my-repo pr-draft ''
```

An explicit task or repository `false` overrides an inherited `true`.
Direct merge ignores this setting without clearing it. Initial PR
creation uses the selected mode; recovery reuses the operation's existing PR
without duplicate creation. Changing an existing PR between draft and ready
remains manual; Orpheus does not convert its status during recovery or sync.

## In-place public history and recovery

Both publication flows perform one initial squash in the existing task work directory,
for both repository-root and dedicated-worktree tasks. The task branch moves from
the authorized input to one public commit on the recorded task baseline. It stays
on public history afterward. No additional packaging worktree or private working
branch is created. Later PR fixes and sync extend that public history; they do not
enter another initial squash or PR-update packaging loop.

Before rewriting, Orpheus saves the exact committed input under a temporary
recovery ref and records operation intent. It uses ordinary hooks and signing,
then records the resulting public commit before any push or PR write. The public
commit's new SHA is an expected packaging result, not an operator review gap.
If hooks change the tree, Orpheus records the actual commit and tree separately
from the selected input and discloses the unreviewed changes in the PR.

If packaging stops before its public commit is durably recorded, `task run`
displays the saved reset target and the checkout/index changes and untracked
paths that restoration would discard. Choose `r` to explicitly restore that input
and retry, or `m` to leave everything untouched for manual repair and a later
retry. After repairing a clean committed checkout, choose `c` to replace the saved
publication input and reset packaging in place within the same publication phase
instead of resetting the checkout. Ignored files are kept. Pause, partial or
complete EOF, cancellation, and noninteractive stdin never authorize
restoration. Orpheus does not infer or
reconstruct an unrecorded commit from intermediate trees or reflogs.

Before packaging starts, preflight failures allow retrying with the current clean
task-branch HEAD. Once a public commit is recorded, unchanged retries reuse it
and reconcile push and PR outcomes without squashing again; manual changes to the
task branch are rejected with guidance to restore the packaged commit or run
`orpheus task reset` rather than re-squashing. PR creation intent is durable
before the provider write; only that interrupted operation's PR can be recovered.
Unrelated remote heads or PRs, retargeting, and merged/closed PRs require
reconciliation, not overwrite or another PR.

Direct delivery releases obsolete private refs immediately after public preparation
is durable, before sync or delivery. Public
checkpoints keep live output reachable. After preparation, recovery restores only
recorded public/sync/destination checkpoints, never discarded private objects.
The prompt identifies the directory, branch, reset target, and discarded changes;
manual repair has the same explicit `c` continuation. Cleanup retries neither
re-squash nor depend on successful remote delivery.

Ordinary retries and explicit recovery are distinct. Before starting a direct
synchronization merge, Orpheus completes non-mutating precondition checks—such as
verifying that the task worktree and registered repository checkout are clean and
fetching the current destination ref. If
any precondition fails before a checkout mutation is attempted, Orpheus stops
without modifying operator files or recording recovery state; resolve the reported
issue and rerun `orpheus task run <task-id>` directly (including non-interactively)
without repeating implementation, review, or initial squashing. If you committed
and pushed changes to the destination while resolving the issue, the next run
synchronizes against the updated destination without overwriting them. Explicit
interactive recovery is required whenever Orpheus may have mutated a checkout
without durably recording the result—such as an interruption during packaging,
a sync merge, conflict resolution, or local integration, or a failure to save its
result—even when the checkout appears clean afterward.

Before verified delivery, changing the committed task input or local destination
invalidates a recorded integration. `task run` offers explicit recovery and keeps
the old result as history. For manual repair, restore the local destination to
the disclosed checkpoint or observed destination, then choose `c` to select the
clean task input for delivery. This does not squash again or rerun task review.

For PR publication, only after push/PR delivery is verified and durably recorded does Orpheus release
the workflow's obsolete private revision/input refs, including the recovery ref.
Rerun `task run <task-id>` to retry this ref cleanup without repeating delivery.
Descriptions, review evidence, provenance, and commit IDs remain inspectable in task state,
but those historical Git objects need not remain available. Operator refs and
other tasks' refs are preserved. Normal Git garbage collection handles eventual
reclamation; Orpheus does not force-prune objects or expire shared reflogs.

## Commit and PR titles

Global policy belongs in `$XDG_CONFIG_HOME/orpheus/config.yaml`, normally
`~/.config/orpheus/config.yaml`:

```yaml
publication:
  summary_guidance: "Write a capitalized release-note summary, 80 characters or fewer."
  summary_guidance_style: capitalized
  title_template: "[{{external_ref}}] {{summary}}"
```

Each field resolves independently from repository override, global value, then
built-in default. Without configuration, agents receive typed-summary guidance,
such as `feat: add task filters`. The publication commit uses its maintained subject unchanged;
the PR title derives from that subject through the title template.
New registrations inherit global defaults unless explicitly overridden.

```sh
orpheus repo config get my-repo
orpheus repo config set my-repo summary-style capitalized
orpheus repo config set my-repo title-template '[{{external_ref}}] {{summary}}'
orpheus repo config set my-repo summary-guidance 'Write a short capitalized summary.'
orpheus task edit op-123 --external-ref TREX-1234
```

Custom `summary-guidance` overrides named-style guidance. It guides the agent;
it is not a validator for generated prose. Set any repository field to `''` to
inherit its global value again.

Title templates support only `{{summary}}` (the publication commit subject) and
`{{external_ref}}`. The reference is inserted after whitespace normalization;
Orpheus does not contact Jira or validate Jira-key syntax. The example renders
`[TREX-1234] <publication subject>` for the PR title, not the commit message.
Ordinary implementation commits retain each effort's local subject/body.

A template requiring a missing external reference makes the task need attention
and blocks dispatch before worktree creation or agent launch. PR delivery checks
current title policy before packaging or pushing. Restore the reference with
`task edit --external-ref`, then retry the pending operation.

## Publication content

The workflow owns three authored fields: publication commit subject, publication
commit body, and cumulative PR description. Each agent completion separately owns
its local commit subject/body and reviewer-facing technical explanation.

The first accepted `agent done` seeds publication subject/body from the local
message unless explicitly overridden, and requires the initial PR description.
Later handoffs preserve publication content unless fields are explicitly supplied;
each supplied field replaces only itself. Agents should maintain one cumulative
PR description, not author a full PR description for every repair. See the
[handoff commands](reviews.md#completion-and-approval).

Publication content becomes read-only as soon as Publication starts.
Recovery and retries do not unlock or replace those fields.
Later handoffs may still describe local work without
publication updates. There is no standalone publication-content editor.

Both integration flows construct their public squash message solely from the
publication commit subject and body. Neither the PR description, technical
explanations, nor generated review sections are automatically copied into it.
The PR title derives from the publication subject through title policy; PR
creation uses the cumulative description. Inspect authored content with
`orpheus task show workflow <task-id>` (or `--json`). Implementation and repair
context shows the publication state, not the authored text. For current
commit-subject guidance, use `orpheus repo config get <repo> summary-guidance --json`.

## PR description and review-process section

By default Orpheus appends a PR-only review-process section with review attempts,
step names and outcomes, recorded verdicts, and follow-up implementation statuses.
It does not copy thread previews or comments, local commit messages, or technical
handoff explanations. A disclosed publication review gap is also PR-only. These
generated sections do not alter the authored cumulative description or publication
commit text.

Disable that generated section globally:

```yaml
reviews:
  include_pr_review_process: false
```

Or override it per repository:

```sh
orpheus repo config get my-repo include-pr-review-process
orpheus repo config set my-repo include-pr-review-process false
orpheus repo config set my-repo include-pr-review-process true
orpheus repo config set my-repo include-pr-review-process ''
```

Clearing the override inherits the global setting. This setting changes only the
generated PR section, not the supplied body, titles, review state, or execution.

## Sync after publication

```sh
orpheus task run op-123
orpheus task sync
```

After PR publication completes and stops at external review, rerunning
`orpheus task run <task-id>` reconciles that task's PR state and retries
unfinished finalization (including worktree cleanup on already-closed tasks).
`orpheus task sync` takes no arguments and batch-reconciles all tasks across
registered repositories in external review or pending finalization (including
verified direct deliveries and closed-task cleanup), streaming each task
through the same workflow output as `task run`, continuing past per-repo or
per-task failures, and exiting nonzero if any item failed. When no tasks await
sync, `task sync` prints an empty-state message and exits zero.

External review leaves open PRs waiting and durably records terminal provider
outcomes before any source-closure effect. Only a recorded merge or verified
direct delivery permits Finalization. Its first write records closure intent before
any attempt to close the task. A closed-unmerged PR leaves the source unchanged;
both the first observation and later runs direct you to
[`orpheus task cancel`](tasks.md#cancel-a-task).
Finalization checks the authoritative task source before closing it or recording
an already-observed closure. Lost responses or failed local recording do not repeat
completed delivery. Retained worktree cleanup is separately retryable with
`task run <task-id>` or `task sync`.
Task-source lifecycle, delivery, PR outcomes, and closure remain distinct facts.
The operator coordinates remote merges with ongoing local work; PR observations
do not replace controller-selected implementation or repair. Unstarted tasks with
unexpected `orpheus.pr_url` metadata and no local workflow are not polled; they
surface as `Needs attention`.

Reconciliation does not create PRs. For open PRs, `orpheus task run <task-id>`
incorporates the integration destination into the public task branch (`always`
policy), even when Git can merge it cleanly. Batch `orpheus task sync` uses the
`conflicts_only` policy, leaving a branch unchanged when it would merge cleanly
and updating it only when conflict repair is required. Conflict resolution
holds no shared mutation lock while the attached resolver agent runs. Sync records
its own result. It does not repeat task review or mark the synchronized commit
as reviewed.

Conflict repair uses `agents.defaults.sync_conflict_resolver`, falling back to
`agents.defaults.implementer` when unset. See [agent profiles](agents.md).
Closed-task worktree cleanup and recovery are described in [tasks](tasks.md#recovery-and-cleanup).

Existing repository-root work recorded on the default branch is not automatically
moved to a task branch during publication. Preserve its checkout and inspect its
recorded context before repairing it manually; do not clear task history or reset
files to force a retry. No operator state is converted by this change.

## Local-state adoption

Finish active workflows—including any pending publication or finalization—and
stop older Orpheus processes before upgrading to the version that writes
format 4. Existing format-3 and format-2 workflow files remain readable
read-only for inspection (`task show`, `task list`, `task stats`), without
automatic migration or active continuation (`task run`). Leave historical files
in place for inspection.
