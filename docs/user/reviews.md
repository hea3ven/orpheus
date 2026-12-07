# Reviews

A task review is the approval boundary between implementation and
[publication](publication.md). `orpheus task run <task-id>` advances the workflow:
it runs the implementer, retains safely completed output, enters review, and handles
repairs. A passed review prepares publication but does not authorize it. Later
invocations resume pending work. Separate phase and step headers show the task,
retained revision, full-task scope, and configured step kind; a resumed invocation
repeats this context without creating another attempt.

## Completion and approval

The implementation agent reads `orpheus agent context`, edits the task's work
directory, then records a handoff:

```sh
orpheus agent done --commit-subject 'feat: add task filters' \
  --commit-body-file /tmp/commit-body.txt \
  --pr-description-file /tmp/pr-description.md \
  --technical-explanation-file /tmp/technical-explanation.md
```

Each handoff requires a local commit subject/body and a reviewer-facing technical
explanation. The first handoff also supplies the cumulative PR description and
initializes workflow publication subject/body from its local message unless
explicitly overridden. Repairs may omit all publication fields:

```sh
orpheus agent done --commit-subject 'fix: handle unknown repositories' \
  --commit-body-file /tmp/repair-body.txt \
  --technical-explanation-file /tmp/repair-technical.md
```

Before the first publication consent, `--publication-commit-subject`,
`--publication-commit-body-file`, and `--pr-description-file` replace only supplied
publication fields. Body and description fields also accept inline forms without
`-file`; use exactly one source per supplied field. Maintain one cumulative PR
description rather than a full description for each repair. Local and publication
commit bodies remain mandatory. Review approval alone does not lock publication
content; the first consent does, including across publication retries.
See [publication](publication.md#publication-content).

The handoff records completion, not approval, process exit, or a commit. Its
technical explanation is for reviewers, not the PR description or public commit.
Each implementation or repair attempt needs its own successful `agent done`,
even when it resumes a harness conversation containing an older handoff.
Same-attempt repeats keep the first handoff unchanged. After the child's actual successful
exit, Orpheus captures an ordinary commit with repository hooks, signing, and
configuration intact. The commit and retention reference are saved before review
admission, even if hooks leave checkout changes. A live handoff cannot trigger
capture. No-change efforts may explicitly reuse their actual input while retaining
their own handoff. If admission fails, clean up the checkout deliberately and run
`task run` again without another implementer or implementation commit. Review
never stages files or creates a commit.

A fresh review selects and retains the current task-branch commit. If it differs
from the implementation commit (or the previous review commit when retrying a
failed check), Orpheus shows both hashes, their relationship, and the commits
unique to the selected history. The implementer's handoff still describes its
original commit.
Admission requires the task branch and no staged, unstaged, or non-ignored
untracked changes. Git's configured line-ending and file-mode behavior applies;
ignored build output is allowed.
Every review step, resumed assessment, and confirmed checkout rollback uses
that retained revision, not a moving HEAD. Any requested repair starts from that
revision. Use the exact `orpheus task show review` command in the reviewer context
to read the captured requirements, full-task comparison endpoints, and any repair
delta. The repair delta supplements the full-task comparison.
Publication separately permits explicitly accepted clean operator commits after
review, without claiming they passed it; see [publication](publication.md). This
does not relax review admission or read-only checks. The operator decides when
manual requirement edits warrant repeating review; publication does not enforce
that decision. Each newly started review captures current requirements without
rewriting earlier scopes or consent.

Without configuration, Orpheus uses a single manual `local-review` step. The
command stays attached for the operator to approve, record findings, or pause.
New findings, imported Hunk notes, and advisory promotions remain in a **Manual
Review Draft** until the operator submits the complete **Manual Assessment** for
that Review Step. Submission saves those edits and the final decision together.
`q`, EOF, cancellation, or exit before submission discards new draft edits while
retaining the unanswered assessment, previously recorded findings, and command
observations. Recreate discarded edits on resume. The next `task run` resumes
that same assessment without rerunning completed checks. Finishing it with required changes dispatches repair in that
invocation unless a manual assessment is required before another repair.
Manual commands, when configured, run after confirmation and may run again when
the assessment is resumed. Reopening the command keeps the same assessment and
its previously recorded findings; a failed rerun stops review rather than granting approval.
Review steps are read-only. Before and after each step, Orpheus requires the
recorded commit and task branch, with no staged, unstaged, or non-ignored
untracked changes. It uses ordinary Git status, not raw file or index snapshots.
A violation fails review and stops later steps, repair dispatch, and publication.

Orpheus displays the violation and recorded restoration branch/commit, then offers:

- **Roll back** (`r`): explicitly discard staged, unstaged, and non-ignored
  untracked changes in the task checkout. Ignored files and unrelated branch refs
  are preserved; an ignored file obstructing restoration causes refusal.
- **Quit without restoring** (`q`): preserve the checkout for inspection or manual
  repair, without approving review or publication.

EOF, cancellation, and noninteractive execution never authorize rollback. The
unresolved choice is retained; the next `task run` offers it before launching any
agent. Successful rollback restores and verifies the checkout but leaves the
review step failed and stops that invocation. Failed or incomplete restoration
retains recovery information and the unresolved choice; it never reports success.
Keep temporary review reports outside the task checkout.

Rerun `task run <task-id>` to resume interrupted publication. It cannot bypass
review, a live process, or missing publication consent.

## Inspection and operator decisions

```sh
orpheus task show workflow op-123
orpheus task show workflow op-123 --json
```

Inspection reports current facts, the next action, and pending work. See the
[workflow JSON reference](../developer/task-json.md#workflow-inspection) for
machine-readable fields. Inspection never advances work or supplies consent. `status`, task inspection, and `task run` use
the same continuation facts. Inspection does not check the branch tip for a
paused check; its displayed resume action and responses apply only if the
checkout is still on the reviewed commit.

Operator decisions are made inside `orpheus task run <task-id>` with interactive
stdin. Noninteractive stdin returns a nonzero interaction-required error at a
decision boundary without reading piped answers. Rerun the same command from an
interactive terminal to resume that decision; completed review steps and recorded
findings are retained. Redirecting stdout or stderr does not prevent interactive
input; output remains understandable without terminal formatting.

Wait for each Orpheus prompt before typing. Orpheus discards queued terminal
input before displaying a prompt, including follow-ups and retries. If it cannot
clear the terminal input, it reports an error instead of accepting an answer.

EOF (including an unterminated answer), cancellation, explicit pause, and failed
prompt output preserve unanswered decisions. A review pass never grants publication
consent. A distinct publication prompt displays the exact plan, and its explicit
authorization continues delivery in the same invocation. See
[publication](publication.md) for that boundary and unchanged-delivery retries.

## Configure a pipeline

Define named pipelines in `$XDG_CONFIG_HOME/orpheus/config.yaml`, normally
`~/.config/orpheus/config.yaml`:

```yaml
reviews:
  default_pipeline: standard
  max_autonomous_review_attempts: 4
  pipelines:
    standard:
      steps:
        - kind: check
          name: test
          command: make
          args: ["test"]
        - kind: agent_review
          name: ai-review
        - kind: manual
          name: local-review
```

A `check` runs a command; a nonzero exit records a blocker. An `agent_review`
launches only its configured reviewer, which reports findings with
`orpheus agent review add`. A `manual` step collects operator decisions directly.
Configure the reviewer under `agents.defaults.reviewer` or override it with the
step's `agent` field; see
[agent profiles](agents.md). Step names must be nonblank and unique within a
pipeline. Empty pipelines are not allowed.

New reviews retain the task title, description, design (if present), and
acceptance criteria with the reviewed revision. Inspect that snapshot with
`orpheus task show review <task-id> <attempt> --workflow <number> --json`.
Compare the recorded full-task baseline to the reviewed output, even on a
repair. Current task facts may provide supporting context, but they do not
change an older scope or invalidate approval. The operator decides when to
repeat review.

Agent review is read-only. Report each distinct finding separately using
`orpheus agent review add --help` for flags and safe file transport. A review
that completes exits successfully even if it reports blockers; a nonzero exit
means operational failure. Reports from unfinished, unsuccessful, or
superseded reviewers are audit-only and are read by exact step occurrence,
not authoritative finding number. The operator advances or publishes the task.

Selection order:

1. `orpheus task run --pipeline <name-or-alias> <task-id>`
2. Repository `review-pipeline`
3. Global `reviews.default_pipeline`
4. Built-in manual pipeline

```sh
orpheus repo config get my-repo review-pipeline
orpheus repo config set my-repo review-pipeline standard
orpheus repo config set my-repo review-pipeline-alias.quick standard
orpheus task run --pipeline quick op-123
```

Aliases are repository shorthand for global pipelines, not repository-local
step definitions. Orpheus records the resolved pipeline name. Clear a repository
setting or alias by setting its value to `''`. A paused attempt keeps its stored
pipeline; an override cannot replace it.

### Review the task diff with Hunk

Add this step to a pipeline's `steps` list:

```yaml
- kind: manual
  name: hunk-review
  command: hunk
  args: ["diff", "$base"]
  hunk_notes: true
```

The confirmation prompt shows `$base` literally. At launch, Orpheus replaces
each whole `$base` argument with the recorded task baseline commit, even after
the default branch advances. This works for any manual review command; all
other arguments pass through unchanged. `hunk_notes: true` lets you import
Hunk notes as review findings.

### Continue after configuration edits

For configured steps, continuation resolves the recorded pipeline from current
global configuration, not from the current default or an alias. It locates the
current step by name and kind, finishes it, and proceeds forward. A newly
required step before that position does not run for this continuation; later
insertions run normally. Earlier results and findings remain facts even if their configuration
has changed or disappeared. Earlier reviewer profiles are not resolved again.

If the recorded pipeline or current step is missing, or its kind changed,
continuation stops before dependent effects. Restore the named entry and kind
in `config.yaml`, then rerun `orpheus task run <task-id>`. Orpheus does not guess
another position or repair the configuration automatically.

The built-in assessment required at the autonomous repair limit is an exception.
It is saved in the review, not defined in `config.yaml`. You can answer it even
if the recorded pipeline is missing. Restore that pipeline before dispatching
the next repair.

Operators own the consequences of editing active configuration. Configuration
edits alone do not invalidate an accepted publication selection or rerun earlier
review requirements. A fresh review after implementation repair differs from
continuation: it starts at step one of the recorded pipeline’s current
configuration, including after a restart, unless you explicitly select a
different pipeline when starting the fresh review.

## Findings and repairs

- Blocking findings require a fix or an explicit disposition before approval.
- Advisory findings record feedback without blocking approval.
- Separate-task findings propose independent follow-up work without blocking
  approval by themselves.

Blockers reported by a successful `agent_review` trigger targeted repair without
asking for individual decisions. For check blockers, Orpheus asks the operator to
choose:

| Decision | Effect |
| --- | --- |
| Keep | Preserve the blocker and dispatch a targeted implementation repair. |
| Downgrade | Make it advisory, with a required reason. |
| Waive/cancel | Waive it, with a required reason. |
| Restart | Append another attempt for that slot; retain the previous execution/findings as superseded audit history. |
| Pause | Preserve the pending decision and exit without a repair or publication. |

A manual `finish/block` decision submits the draft and keeps its blockers at that
gate; it does not require another confirmation. One repair run targets the
eligible blockers from the attempt. Once the repair records completion, a fresh
review starts at step one, including any earlier manual gate. An incomplete
repair does not start another review or publish.

`reviews.max_autonomous_review_attempts` defaults to `4` completed consecutive
autonomous repair-and-review loops. The initial review counts as zero. If the
review after the last allowed repair still requests another repair, Orpheus
adds a required manual assessment to that review, even in an automated-only
pipeline. AI review blockers go directly to that assessment at the limit. A
passing review proceeds normally to publication consent.

Restarting `task run` presents the same unanswered assessment for the same
revision and requirements. Restarting a review step or retrying an incomplete
repair does not add a loop. A recorded manual approval or request for changes
resets the streak; pausing, aborting, or dispositioning automated findings does
not. Approval neither waives open blockers nor authorizes publication.

Resume paused decisions or waiting manual steps with:

```sh
orpheus task run op-123
```

A waiting manual step resumes within the same attempt without rerunning completed
steps. Interrupted input for check blockers launches no repair and grants no
approval. On continuation, Orpheus resumes the exact pending check decision; when
a fresh review is required it first asks for dispositions of unresolved prior
blockers.
Addressed-manually and waiver decisions require reasons. Waivers apply to
individual findings, not to a whole check, and the failed check result stays
in history. A later successful review does not record verification of an
earlier finding.

If you commit a fix on the task branch after a check fails, the next
`task run` starts a fresh attempt at step one, without launching an implementer.
This also replaces a paused check decision without requiring you to restore the
old commit. Unless you pass an explicit `--pipeline` override, the retry uses
the recorded global pipeline name, not a repository alias. Results and
findings stay with the previous attempt, and unresolved blockers still require
explicit dispositions before the new attempt can begin.
With no commit change, a paused check resumes its existing decision. Unresolved
read-only violations take precedence: a commit made by a step isn't adopted as
an operator fix.

Operational failures, such as a missing executable, failed reviewer process, or
read-only violation, are not product findings. Correct the environment or review
process, then run `task run` again.

When a passing attempt contains separate-task proposals, the operator selects
numbers, `a=all`, or `n=none`. Selected proposals become Beads with review
provenance before publication. If creation fails, the operator can stop and
retry later or explicitly continue without creating that task.

## Inspect review history

```sh
orpheus task show review op-123
orpheus task show review op-123 2
orpheus task show review op-123 2 --step 3
orpheus task show review op-123 2 1
```

These show compact history, attempt detail, one recorded step occurrence, and one
full finding. Add `--json` at any level. History lists all retained workflows;
numbered reads default to the current workflow. After a reset, use the displayed
one-based workflow number, for example `orpheus task show review op-123 2 1 --workflow 1`.
Use `--workflow` without an attempt to filter history. Step IDs are occurrence
numbers, not names: retries can have the same name but different IDs. Select a
step or a finding, not both in one read.

Attempt detail shows the captured requirements, comparison endpoints, required
steps, and follow-up links. Step detail shows only recorded results and execution
facts, not captured stdout or stderr. It distinguishes a reviewer's selected and
observed model and links a manual request for changes to any earlier findings it
targeted. Reports from superseded steps and unsuccessful reviewers are audit-only:
read them through the reporting step, not as numbered findings. A task already
created from an audit-only proposal still appears in the follow-up links. A
failed check can still report authoritative findings. The last observed result
can predate a later decision, such as a waiver; it is not a review finish time.

Finding status is `open`, `waived`, or `fixed`. Inspect a finding for its recorded
reason and any type change. Only an explicit addressed decision marks it fixed;
repair assignment, successful repair execution, and a later passing review do
not. Inspection works for terminal tasks without an attached agent and never
advances work or grants approval. See the [JSON read contract](../developer/task-json.md#review-inspection).

Reviewer context keeps the implementation and latest repair explanations inline.
Use its supporting review reads for prior authoritative findings when relevant.
Earlier waivers supply context, not permission to ignore a newly applicable or
materially changed defect. The latest attempt governs the workflow; older
attempts remain audit history.

## Follow-up session resumption

Repairs reuse the latest usable, successful, completed implementation session
from the same selected structured Pi or Codex profile, in attached and
non-interactive launches. Initial implementation runs, raw-command profiles,
reviewers, and sync-conflict agents always start fresh.

Missing, ambiguous, incompatible, or unsafe session data falls back to a fresh
repair with a recorded reason. If a resumed process starts and fails, Orpheus
does not automatically launch a fresh replacement because files may already have
changed. Every repair still reads current `agent context` and records a new
`agent done`. Task inspection and stats show launch provenance; resumed usage
counts only the new execution's safely measured increment.

## Safe reporting text

For the complete reporting protocol, flag rules, and first and later handoff
examples, run `orpheus agent done --help`. Resolve the effective commit-summary
instructions with `orpheus repo config get <repo> summary-guidance --json`.

Keep completion-report files in a private temporary directory outside the task
checkout so Orpheus does not capture them as task changes. Generated prose is
data, not shell source. Use file flags for Markdown, including
`--commit-body-file`, `--publication-commit-body-file`, `--pr-description-file`, `--technical-explanation-file`, and the review
reporting flags `--description-file`, `--task-description-file`, and
`--task-acceptance-criteria-file`.

Do not interpolate generated prose into double-quoted shell arguments or a
fixed-delimiter heredoc. Double quotes still expand backticks, `$()`, and variables;
a generated heredoc delimiter can end the data and execute subsequent lines.
One safe file-writing method is to base64-encode the content and decode a
single-quoted payload with `printf '%s' '<base64-data>' | base64 --decode >"$file"`.
For inline text, use single-quoted literals and escape apostrophes as in
`'O'\''Brien'`. Verify reporting commands succeeded before retrying.

## Live review evaluation

`orpheus eval review-context` deliberately runs live Pi or Codex agents and may
incur model costs. It is never routine validation. It compares standard
(`--procedure standard`) and exhaustive (`--procedure exhaustive`) review
procedures using the same compact context presentation. It uses isolated
repositories and state, provisions isolated harness config from existing operator
auth/config, and reports findings, recall, usage, and cost as JSON. Runs and
aggregates identify the procedure in `review_procedure`. It removes run directories
unless `--keep-workdirs` is set. Use `--help` for selectors, or
`--complete --repetitions 3` for the full comparison only when intentionally
running a live evaluation.
