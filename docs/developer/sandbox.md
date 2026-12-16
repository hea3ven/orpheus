# Development sandbox

From the checkout root, use Make, Bash, Git (2.28+) and the
[usual Go toolchain](../../README.md#build-and-use):

```sh
make sandbox
.sandbox/orpheus repo list
.sandbox/orpheus task list
```

This builds the current CLI and registers `.sandbox/sample`, a field notebook
with its own Git history, local identity and `main` branch tracking the bare
remote at `.sandbox/origin.git`. It starts with three ready tasks in a managed
Gig database. No installed Orpheus, task server or agent is needed.

## Try a change

Use the wrapper for each command; no shell activation is needed.

```sh
.sandbox/orpheus task create --repo sample --title 'Add a map' \
  --description 'Mark the trailhead.' --acceptance 'The README links to the map.'
```

Replace `demo-abc123` below with the ID printed by `task create`:

```sh
.sandbox/orpheus task edit demo-abc123 --priority P1
.sandbox/orpheus repo config set sample branch-template 'trail/{{task_id}}'
make sandbox
.sandbox/orpheus task show demo-abc123 --json
.sandbox/orpheus repo config get sample branch-template
git -C .sandbox/sample log -1 origin/main
```

Rebuilding refreshes the binary, wrapper and simulated agent without reseeding.
The edited priority, repository setting and any local Git changes should still
be there. See [Tasks](../user/tasks.md) for more commands.

## Run a task through publication

A fresh sandbox seeds a [raw command profile](../user/agents.md#raw-commands)
and an agent review pipeline in `.sandbox/config/orpheus/config.yaml`. The
sample repository uses `direct-merge` to its local `origin/main`. Rebuilding
preserves configuration; to try the defaults in an older sandbox, see
[Reset and cleanup](#reset-and-cleanup) first.

Pick a ready ID from `.sandbox/orpheus task list`. To inspect the decision
before publishing, start without terminal input:

```sh
id=demo-abc123  # replace with your task ID
.sandbox/orpheus task run "$id" </dev/null
.sandbox/orpheus task show workflow "$id"
git -C .sandbox/sample worktree list
```

With the default scenario, the implementer ignores the task text, appends the
ID to `CHANGELOG.md` in its worktree and calls `orpheus agent done`. The reviewer calls
`orpheus agent review verdict approve`. The first run **exits nonzero** with
`operator interaction required`. Look for `Pending decision: publication_consent`;
the reviewed commit is retained but the remote hasn't changed.

Resume from a terminal. Wait for the publication prompt, check the destination
and enter `p` to publish (`q` pauses instead):

```sh
.sandbox/orpheus task run "$id"
.sandbox/orpheus task show "$id"
git --git-dir=.sandbox/origin.git log -2 --oneline main
git --git-dir=.sandbox/origin.git show main:CHANGELOG.md
git -C .sandbox/sample worktree list
```

Expect a closed task, a new commit on the bare remote and no remaining
worktree for that task. Run another ready task to append a second entry.

## Simulate agent behavior

Edit `.sandbox/scenario.yaml` or replace it with a bundled example. Every
simulated agent reads this shared file at launch, including the next repair
or review step. No rebuild or reset is needed. `make sandbox` preserves edits.
The scenario responds to launches; it cannot start a step, configure a
pipeline, retry a task or authorize publication.

### Try a repair

Pick a fresh ready task. With the seeded branch template and pipeline:

```sh
id=demo-abc123  # replace with a ready ID
cp -f scripts/scenarios/repair.yaml .sandbox/scenario.yaml
.sandbox/orpheus task run "$id" </dev/null
.sandbox/orpheus task show review "$id"
.sandbox/orpheus task show thread "$id" T-01
git -C .sandbox/sample log --stat "origin/main..orpheus/$id"
git -C .sandbox/sample diff origin/main "orpheus/$id"
```

[Repair](../../scripts/scenarios/repair.yaml) adds a draft and edits the
changelog. Review opens a thread and sends the task back. The next
implementation deletes the draft and edits `notes.md`. Review 2 approves
(the thread stays open), then the run stops for consent. The cumulative diff
shows only the changelog and notes. Restore the [default](../../scripts/scenarios/default.yaml)
with `cp -f scripts/scenarios/default.yaml .sandbox/scenario.yaml`.

### Selection

```yaml
implementation:
  default: [done]
  1:
    - edit-file: notes.md
    - sleep: 500ms
    - exit: 7
review:
  default: [approve]
  1:
    default: [approve]
    steps:
      simulated-review:
        - open-thread: "Please revise the notes."
        - send-back
```

- Attempts are one-based within the current task's workflow. A new task or
  workflow reset starts numbering over. Implementations (including repairs)
  use `phase_attempt` from `task show workflow <id> --json`; reviews use
  `ORPHEUS_REVIEW_ATTEMPT` and the exact `ORPHEUS_REVIEW_STEP` name.
- The numbered attempt takes precedence over `default`. Within **either**
  review entry, try `steps.<name>` before its `default`. A plain list is
  shorthand for an attempt-wide default. If neither matches, fall back to
  the next entry. Only one list runs; lists never merge.
- Sections and defaults may be omitted. An unmatched invocation, unknown
  action or invalid file fails the agent. Output shows the task, invocation,
  selected entry and actions in order. All lists must be nonempty.

For example, the `exit: 7` above fails the first implementation before any
review. Inspect `task show <id> --json` for `run_failed` and the retained
work directory. Change it to `exit: 0` on a fresh task to try a successful
process exit without a handoff, or to `done` to reach the review overrides.

### Actions

| YAML item | Effect |
| --- | --- |
| `add-file: draft.txt` | Create a new file with a simulated entry containing the task ID. |
| `edit-file: notes.md` | Append the same kind of entry to an existing regular file. |
| `delete-file: draft.txt` | Remove an existing regular file. |
| `done` | Submit a simulated handoff through `agent done`. |
| `approve`, `send-back` | Submit the corresponding `agent review verdict`. |
| `open-thread: "Comment"` | Post nonblank text with `agent thread open`. |
| `sleep: 2s` | Wait for a nonnegative Go duration. |
| `exit: 7` | Stop immediately with status 0–255. |

Use slash-separated relative paths in the assigned checkout with existing
parent directories. Absolute paths, `.` or `..` components, `.git` in any
letter case, and symlink escapes are rejected. Actions run in order until `exit` or an error;
reaching the end exits zero. No handoff or verdict is implicit. Actions are
not restricted by role: for example, try editing a file in review to see
Orpheus enforce its read-only check.

## Reset and cleanup

- `make sandbox-reset` deletes the playground and initializes it again. Use it
  after an interrupted setup, too. Check `.sandbox/orpheus task list` for just
  the three original examples with newly generated IDs.
- `make sandbox-clean` deletes the playground without rebuilding.

Stop sandbox processes first. Both operations discard **everything** under the
ignored `.sandbox/`, including extra files, tasks, worktrees and local commits.

## Isolation limits

The wrapper starts with a clean environment, a private home and XDG directories
under `.sandbox/`. It drops inherited agent context and Git overrides, disables
system Git configuration and puts the sandbox binary first on the child
`PATH`. It keeps your working directory and terminal. Bare `orpheus` in your
shell still targets your normal installation; use `.sandbox/orpheus` instead.

This is not a security boundary. The build uses your normal Go environment.
The CLI and child commands can access host tools, files and the network. Only
register disposable repositories and use local remotes: explicit paths,
configured agents and publication commands can act outside the sandbox.
