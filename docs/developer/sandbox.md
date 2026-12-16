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

The implementer ignores the task text, appends the ID to `CHANGELOG.md` in
its worktree and calls `orpheus agent done`. The reviewer always calls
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
