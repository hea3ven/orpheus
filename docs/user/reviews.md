# Reviews

A task review is the approval boundary between implementation and
[publication](publication.md). `orpheus task run <task-id>` advances the workflow:
it runs the implementer, retains safely completed output, enters review, and handles
repairs. After review passes, delivery continues automatically. Later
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

Before publication starts, `--publication-commit-subject`,
`--publication-commit-body-file`, and `--pr-description-file` replace only supplied
publication fields. Body and description fields also accept inline forms without
`-file`; use exactly one source per supplied field. Maintain one cumulative PR
description rather than a full description for each repair. Local and publication
commit bodies remain mandatory. Publication content locks when delivery is
first authorized and stays locked across retries.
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
Publication includes clean operator commits made after
review, without claiming they passed it; see [publication](publication.md). This
does not relax review admission or read-only checks. The operator decides when
manual requirement edits warrant repeating review; publication does not enforce
that decision. Each newly started review captures current requirements without
rewriting earlier scopes or delivery records.

Without configuration, Orpheus uses a single manual `local-review` step. Review
opens full-screen on terminal stderr. Use interactive stdin; redirected stderr
leaves the decision pending with a plain resume instruction. Previous phase
output and the saved receipt stay in scrollback. No view is mandatory.

- ↑/↓ select or scroll, → opens, ← returns, PgUp/PgDn and Home/End navigate
  long text. `i` shows captured task details. `h` expands history; `o` reverses it.
  Each R number identifies a review pass, even when a repair reused a commit.
  Newest first, threads branch **above** their opening revision. Open, drafted
  and recently active threads remain visible across the history cutoff.
- `1` compares the task baseline to the displayed revision; `2` compares from
  its previous submitted manual assessment, when available. Open a revision
  for incremental changes, linked conversations and `c` agent completion.
  `[`/`]` switch revisions. Open a range for totals and selectable files, or use
  `d` for the patch. In a conversation → follows an event to its revision.
- `n` starts a thread. In a conversation `r` replies, `q` quotes, `s` stages or undoes
  resolve/reopen, `e` edits and `x` removes a draft. In the editor arrows move the
  cursor, Enter inserts a newline, Ctrl+S saves to the draft, Ctrl+G cancels.
- `f` opens **Finish**. Only `a` approve or `b` send back submits the decision and
  drafts together, always for the **current full revision**, not the patch you
  inspected. Open threads do not prevent approval; send-back needs no new thread.
  `p` then `p` pauses and discards unsubmitted edits. ← cancels a prompt. EOF or
  interruption leaves the decision unanswered; resume with `orpheus task run <id>`.

If Orpheus stops before saving a check result, **make sure the original
command has stopped** before running `orpheus task run <task-id>` again.
Orpheus does not track or stop orphaned check commands. It records the
interrupted occurrence with an unknown outcome and retries that check on
the reviewed revision, in the same attempt. Completed steps and decisions
are retained. Use `orpheus task show review <task-id> <attempt>` to inspect
both occurrences.

Review steps are read-only. Before and after each step, Orpheus requires the
recorded commit and task branch, with no staged, unstaged, or non-ignored
untracked changes. It uses ordinary Git status, not raw file or index snapshots.
A confirmed branch, commit, or working-tree difference is reported as a checkout
violation. If Git inspection fails or times out, Orpheus reports a checkout
verification failure without claiming that the step modified the checkout. In
both cases, review fails and stops later steps, repair dispatch, and
publication.

Orpheus displays the recorded failure reason and restoration branch/commit, then
offers:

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
review, a live process, or an unresolved recovery decision.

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
interactive terminal to resume that decision; completed steps and submitted
comments are retained. Redirecting stdout is fine. Full-screen review and repair-limit decisions require
terminal stderr; redirecting it leaves the decision unanswered.

Wait for each Orpheus prompt before typing. Orpheus discards queued terminal
input before displaying a prompt, including follow-ups and retries. If it cannot
clear the terminal input, it reports an error instead of accepting an answer.

EOF (including an unterminated answer), cancellation, explicit pause, and failed
prompt output preserve unanswered decisions. After review passes, `task run`
continues directly into [publication](publication.md) without a prompt.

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

A `check` runs a command; a nonzero exit has its own operator decision path.
An `agent_review` launches the configured reviewer to review and submit a verdict.
A `manual` step collects the operator's decision and any draft edits.
Configure the reviewer under `agents.defaults.reviewer` or override it with the
step's `agent` field; see
[agent profiles](agents.md). Step names must be nonblank and unique within a
pipeline. Empty pipelines are not allowed.

New reviews retain the task title, description, design (if present), and
acceptance criteria with the reviewed revision. Inspect that snapshot with
`orpheus task show review <task-id> <attempt> --workflow <number> --json`.
By default, compare the recorded full-task baseline to the reviewed output,
even on a repair. Current task facts may provide supporting context, but they do not
change an older scope or invalidate approval. The operator decides when to
repeat review.

Agent review is read-only. Finish with `orpheus agent review verdict approve`
or `orpheus agent review verdict send-back`. The first verdict is final and
repeating it is safe. A zero exit without a verdict is incomplete. An observed
nonzero exit can still count with a verdict and successful checkout verification.
A checkout violation preserves posted comments and the verdict but stops
progression; a successful rollback requires a fresh review next time.

Selection order:

1. Workflow `review_pipeline` override (`task start --pipeline <name-or-alias> <task-id>`, `task config --pipeline <name-or-alias> <task-id>`, or `task reset --pipeline <name-or-alias> <task-id>`)
2. Repository `review-pipeline`
3. Global `reviews.default_pipeline`
4. Built-in manual pipeline

```sh
orpheus repo config get my-repo review-pipeline
orpheus repo config set my-repo review-pipeline standard
orpheus repo config set my-repo review-pipeline-alias.quick standard
orpheus task start --pipeline quick op-123
orpheus task run op-123
```

Aliases are repository shorthand for global pipelines, not repository-local
step definitions. Orpheus records the resolved pipeline name on each review
attempt. Clear a repository setting or alias by setting its value to `''`, or
clear a workflow override with `orpheus task config --pipeline '' <task-id>`.
A paused attempt continues on its stored pipeline; updating workflow config
applies only to future fresh reviews.

### Incremental AI review experiment

The `review_scope` experiment compares full repeat AI reviews (`full`) against
focusing repeat reviews on changes since each reviewer's last completed review
(`incremental`).

When `ORPHEUS_EXPERIMENT_REVIEW_SCOPE` is unset or empty, Orpheus automatically
assigns `full` or `incremental` uniformly at random each time a new workflow is
created (`task start`, an auto-starting `task run`, or `task reset`). Set the
environment variable when creating a workflow to override random assignment
explicitly:

```sh
ORPHEUS_EXPERIMENT_REVIEW_SCOPE=incremental orpheus task start op-123
orpheus task run op-123
```

Resuming or retrying an existing workflow keeps its recorded choice, regardless
of the current environment. Check it with `orpheus task show workflow op-123`,
and compare recorded arms with `orpheus task stats --experiment review_scope`
(`full` is the catalog control arm).

Each pipeline and step name identifies a reviewer, regardless of profile or
model. Its first review in a workflow covers the full task. After a verified
Approve or Send back, `agent context` suggests comparing that reviewed commit
to the current one. Skipped, interrupted, or failed steps do not count. For
example, a reviewer who reviewed A but never reached B compares A to C. If the
commit is unchanged, revisit outstanding findings and follow-up responses.

The original baseline remains available for full review, and findings outside
the suggested diff are welcome. Only AI guidance changes: the review scope,
checks, manual steps, and publication rules stay the same. No reviewer is
skipped or approval carried forward by the experiment.

### Set the global diff viewer

```yaml
reviews:
  diff_viewer: git  # default; use hunk to import notes on all manual steps
  pipelines:
    standard:
      steps:
        - kind: manual
          name: inspect
```

Install the chosen viewer on PATH. Git uses its pager; Hunk uses `hunk diff`
and polls its session for user notes. Exit the viewer to return to the same
selection. No viewer runs automatically, even on resume. Every range uses two
recorded commits. Hunk notes become editable new threads on the current draft
with comparison, file and available side/line information. They do not edit a
past review. There is no per-step opt-out from import in Hunk mode.

### Continue after configuration edits

For configured steps, continuation resolves the recorded pipeline from current
global configuration, not from the current default or an alias. It locates the
current step by name and kind, finishes it, and proceeds forward. A newly
required step before that position does not run for this continuation; later
insertions run normally. Earlier results and threads remain facts even if their configuration
has changed or disappeared. Earlier reviewer profiles are not resolved again.

If the recorded pipeline or current step is missing, or its kind changed,
continuation stops before dependent effects. Restore the named entry and kind
in `config.yaml`, then rerun `orpheus task run <task-id>`. Orpheus does not guess
another position or repair the configuration automatically.

Built-in assessments at the repair limit are exceptions. They are saved in the
review, not defined in `config.yaml`. You can answer one even if the recorded
pipeline is missing. Restore that pipeline before dispatching the next repair.

Operators own the consequences of editing active configuration. Configuration
edits alone do not invalidate an accepted publication selection or rerun earlier
review requirements. A fresh review after implementation repair differs from
continuation: it starts at step one of the recorded pipeline’s current
configuration, including after a restart, unless you explicitly select a
different pipeline when starting the fresh review.

## Threads and follow-ups

Agents and operators read the same workflow-local threads:

~~~sh
orpheus task show thread op-123 --workflow 1 --json
orpheus task show thread op-123 T-01 --workflow 1 --json
~~~

The list shows IDs, current statuses, and opening previews. Detail shows the
full transcript and provenance. The reviewer may open and reply; implementers
may reply. Only the originating configured pipeline/step or the operator
in a manual assessment may resolve or reopen a thread. Replies and code changes
do not change status. Keep nonblank comment files outside the checkout:

~~~sh
orpheus agent thread open --body-file /outside/checkout/comment.md
orpheus agent thread reply T-01 --body-file /outside/checkout/reply.md
orpheus agent thread resolve T-01
orpheus agent thread reopen T-01
~~~

Posted agent comments survive failures. Inspect the thread before retrying an
ambiguous write; repeating a comment command can append another comment.

Send back stops the pass and starts a generic follow-up. The implementer can
edit code, reply, do both, or do neither. After a successful handoff and safe
capture, the full pipeline starts again at step one, even on the same commit.
Incomplete follow-ups do not launch review. The autonomous limit defaults to
four completed repair-and-review loops; unchanged follow-ups count, incomplete
retries do not. A submitted manual approval or send-back resets the streak.
At the limit, an agent's Send back stops **before** any override or skip.
Inspect the sender's threads, `t` all threads, `v` timeline, `i` task or `d` full
patch read-only. No notes are imported. → or a number previews the next step
and named skips. ← cancels; only `y` confirms a route:

1. Repair once, then restart at step one. Another capped send-back asks again.
2. Override just this send-back and run the next automated requirement.
3. Override and go directly to the next manual step (built-in `local-review`
   if absent), recording only intervening automation as skipped. Later steps
   remain required. If no automation follows the sender, only the repair and
   manual routes are offered.

No route approves work or resets the streak. The verdict stays in history.
Pause before confirmation to resume the menu, or after going straight to
manual to resume the separate assessment with its skips intact.

A failed **check** is not a thread or a verdict. Its existing decisions remain:
keep for follow-up, waive or downgrade with a reason, restart only the check,
or pause. At its repair limit a kept check can require the built-in manual
assessment before another repair. A manual fix committed after a failed check
can start a fresh review; prior required dispositions remain explicit. A
checkout violation is never adopted as an operator fix.

## Inspect review history

~~~sh
orpheus task show review op-123
orpheus task show review op-123 2 --workflow 1 --json
orpheus task show review op-123 2 --workflow 1 --step 3
~~~

History lists attempts across workflows; numbered reads default to the current
workflow. Attempts show captured scope, requirements, check commands and exit
codes, step outcomes, and follow-up runs. Step detail shows actual process
results, review decisions, and checkout observations; it does not store raw
stdout or stderr. The optional PR review-process summary includes outcomes,
never thread text.

## Upgrade to threaded review

Threaded review writes format-3 workflow files. Before installing it, finish
active workflows using the older version, including publication and finalization,
then stop all older Orpheus processes. Format-2 records cannot be resumed by the
new version. Older binaries reject format-3 files.

Leave old files in place. History and stats can inspect closed or cancelled
format-2 records without showing their findings. `doctor` and `task sync`
leave these records alone. Orpheus does not convert or rewrite them.

## Follow-up session resumption

Repairs reuse the latest usable, successful, completed implementation session
from the same selected structured Pi, Codex, or Antigravity profile. A resumed
repair uses the workflow's current interaction mode, not the original launch's
mode. Initial implementation runs, raw-command profiles,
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
`--commit-body-file`, `--publication-commit-body-file`, `--pr-description-file`,
`--technical-explanation-file`, and `--body-file` for thread comments.

Do not interpolate generated prose into double-quoted shell arguments or a
fixed-delimiter heredoc. Double quotes still expand backticks, `$()`, and variables;
a generated heredoc delimiter can end the data and execute subsequent lines.
One safe file-writing method is to base64-encode the content and decode a
single-quoted payload with `printf '%s' '<base64-data>' | base64 --decode >"$file"`.
For inline text, use single-quoted literals and escape apostrophes as in
`'O'\''Brien'`. Verify reporting commands succeeded before retrying.
