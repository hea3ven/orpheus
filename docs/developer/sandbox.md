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

Rebuilding refreshes the binary and wrapper without reseeding. The edited
priority, repository setting and any local Git changes should still be there.
See [Tasks](../user/tasks.md) for more commands, including repository registration.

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
