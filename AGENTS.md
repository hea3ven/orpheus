# Agent Instructions

## Project stage and documentation

Orpheus is an unreleased MVP used only by its author. It has not been released or published. Do not add backward-compatibility layers, legacy APIs, migrations, or deprecation machinery unless explicitly requested. Prefer the current design over preserving obsolete behavior for hypothetical users. This does not permit discarding operator data; call out any required local state changes before applying them.

Use `docs/README.md` to find current user and developer guides, and `GLOSSARY.md` for domain vocabulary. Historical plans, reviews, and validation reports live on the `docs` archive branch and are not routine implementation context. Keep current documentation concise and undated. `docs/developer/architecture.md` is maintained through architecture reviews, not general documentation cleanup.

## Product philosophy

Orpheus is a tool that helps engineers accomplish their tasks, not a framework that dictates how they must work. The tool should adapt to operator intent; engineers should not have to reshape their work merely to satisfy its internal model. Judge product decisions by whether they help deliver the intended outcome, not by how strictly they enforce one prescribed process.

- **Tasks need not produce code.** Design for outcomes such as code changes, research, investigation, documentation, and planning. A report or plan should not need an artificial code diff, commit, or pull request just to fit the workflow.
- **Defaults are conveniences, not universal requirements.** Prefer useful defaults, composable operations, and explicit operator choices. When extending workflows, accommodate relevant manual work and handoffs rather than assuming Orpheus must perform every step end to end. Do not require implementation, every available check, or publication when those activities do not serve the task.
- **Verification should be proportionate.** Validate operation inputs and add gates for concrete correctness, data-preservation, or chosen review and publication requirements. Before adding a restriction, name the failure it prevents and why operator responsibility is insufficient. Do not add checks merely to prove an ideal command sequence was followed or make the workflow look formally complete.
- **Operator control remains explicit.** Flexibility does not mean silently bypassing configured checks, overriding review decisions, publishing without consent, or risking operator data. Changes to the chosen workflow should be deliberate and visible, not hidden exceptions.
- **Keep flexibility concrete and simple.** Support actual engineering needs with the smallest useful change. Do not turn this principle into a generic workflow engine, an elaborate configuration language, speculative extension points, or a bypass flag for every guard.

Apply these principles during design, implementation, task refinement, testing, and review. A departure from the default flow is not itself a defect; identify a violated requirement or concrete failure. These are design principles, not a claim that every workflow variation is already implemented.

## Operator responsibility and supported workflows

Orpheus trusts its operator to sequence commands and coordinate manual changes to tasks, repository state, and configuration. Assume one active controller mutating a given task at a time. The operator decides when manual changes require restarting work or repeating review.

Prefer documenting these operating assumptions over enforcing them in the application. Do not add defensive validation, locking or concurrency protocols, repeated freshness checks, or automatic invalidation solely to accommodate unsupported operator actions or sequencing. Running concurrent controllers for one task and editing requirements after approval are examples of operator responsibility.

Apply this policy during implementation, task refinement, testing, and review. Missing protections against these scenarios are not application defects and must not become automated review findings or required test contracts. If acceptance criteria demand them, identify the specification conflict. An explicit operator request can expand the supported workflow or require additional protection.

Continue validating operation inputs and honoring review and publication decisions. Orpheus remains responsible for its own sequencing, any concurrency it initiates, and preserving operator data during supported workflows, including interruptions and retries.

## Test design

Read the [testing guide](docs/developer/testing.md) before adding or changing tests. Prefer CLI workflow tests (`TestIntegrationWorkflow…`) for observable application behavior: they verify operator outcomes, are easier to review, and keep refactors cheap. Before adding a test, identify the observable contract, a plausible regression, and the existing test that owns that behavior, and extend that owner when it protects the same contract. Test a branch only if it is reachable through normal work or a real host boundary; remove unreachable defensive branches instead of writing unit tests to reach them. Keep unit tests to a bare minimum of pure, in-memory logic (such as dense parsing, formatting, calculation, or static validation rules), put concrete host/persistence boundaries in adapter-contract tests (`*_adapter_test.go`), and do not duplicate a workflow across layers.

Use independent expectations that would fail for a plausible incorrect implementation. Coverage gains, test counts, and executing a branch do not establish test value. When removing or consolidating tests, preserve consequential assertions in a named owner. Reviewers requesting additional tests must name the missing regression and explain why existing tests would miss it. Follow the guide's assertion and consolidation checks.

## Validation

Run `make check` after changes to production code, tests, dependencies, executable scripts, or build/test configuration. It runs formatting, each of the three test lanes (`unit`, `workflow`, and `adapter`) once through `make quality`, linting, and a CLI build.

Do not run formatting, tests, quality checks, linting, or builds for documentation-only changes, including prompts and agent instructions. Use only relevant document checks, such as link verification and `git diff --check`. Read-only analysis or review requires no validation run unless the user explicitly requests one. Base this decision on changes made for the current task, not unrelated pre-existing changes in the checkout.

Quality compiles and runs the `unit`, `workflow`, and `adapter` lanes once each, preserving Go's default package concurrency while keeping `-parallel=1` within each package until the final intra-package isolation task. The `unit` lane runs as a pass/fail check with no coverage floor. Coverage uses cross-package instrumentation (`-covermode=set`, `-coverpkg=./...`) including uncovered packages for the `workflow` and `adapter` lanes, merges their profiles, and runs `go-test-coverage` once against the repository-level minimum (75%) using `.testcoverage.yml` exclusions for `internal/testutil`, `internal/testlane`, and `internal/testguard`. Coverage improvements and package structure changes require no policy refresh.

`make test-unit` is the explicit package-owned unit lane; `make test` remains its compatibility alias. Keep unit tests to a bare minimum of pure in-memory logic: they require only Go, must not invoke production code that reads or writes the filesystem or create temporary directories (at most reading static fixture/testdata files in test code), and must not start Git, Beads, gh, Codex, Pi, or other child executables. `make test-workflow` runs strictly in-memory CLI workflows and requires only Go (no `git`, `bd`, or `dolt` on `PATH`). `make test-adapter` executes concrete host-boundary adapter contracts (filesystem, SQLite, session logs, OS paths, Git, Beads, gh, terminal PTYs, or child processes) and compiled-CLI binary E2E tests. It requires `git` and `bd` on `PATH` (some schema tests also skip unless `dolt` is available).

Lane membership is structural via build constraints: untagged test sources whose top-level names do not begin `TestIntegration` belong to `unit`; `//go:build workflow` sources with `TestIntegrationWorkflow…` top-level names belong to `workflow`; and `//go:build adapter` sources with `TestIntegrationAdapterContract…` or `TestIntegrationBinaryE2E…` top-level names belong to `adapter`. `internal/testlane` validates that every top-level test belongs to exactly one lane and that Makefile and CI lane conventions stay aligned. Build constraints, not the `-run` filter alone, assign lane membership.

Classify non-unit tests by what they prove. The `workflow` lane owns fast, strictly in-memory journeys through the in-process CLI. Put them in `internal/cli`, use `package cli_test` and `*_workflow_test.go` with `//go:build workflow`, and reuse the shared fixtures. Run real routing, services, review pipelines, and memory-backed stores, replacing all external effects with semantic in-memory collaborators. Workflow tests must never access the host filesystem, create temporary directories, open SQLite databases, spawn child processes, access the network, clear fixture stubs, or wire production disk/process adapters (such as usage/session-log capture, canonical session comparison, resume session inspection, OS state path resolution, Git, PR hosting, task backends, or agent launchers). When behavior spans CLI orchestration and a concrete disk, SQLite, session-log, Git, or process boundary, assert CLI orchestration and seam inputs/outputs in `*_workflow_test.go` with in-memory collaborators and test the concrete boundary directly in the owning package's `*_adapter_test.go` adapter-contract tests. Do not keep a duplicate service-level workflow layer; `TestIntegrationWorkflowTaskRunRetainsAgentEditsForManualReview` is the reference journey. The `adapter` lane owns adapter contracts and binary E2E tests (`//go:build adapter`). Adapter contracts live in `*_adapter_test.go` files and call the owning package's concrete filesystem, SQLite, OS-path, Git, Beads, gh, terminal, or child-process boundary directly. Do not invoke the CLI or a higher-level service to retest a downstream adapter. Supporting imports and domain values do not change ownership; the behavior being asserted does. For example, `TestIntegrationAdapterContractAttachedLauncherStreamsBeforeExitAndReapsCanceledChild` owns process streaming and reaping. Binary E2E compiles and starts a binary only when compilation, startup, exit handling, packaging, or recursive process behavior matters; `TestIntegrationBinaryE2EReviewerWritesThreadAndVerdictThroughRecursiveCLI` owns recursive CLI calls. During review, treat any real filesystem, temporary directory, SQLite, network, child-process, or production disk/process adapter dependency in a CLI workflow test as a placement defect to be split to an owning-package adapter-contract test, even when the test's assertions exercise that boundary. Outside workflow tests, challenge every real filesystem and process dependency: any test that invokes production code touching the filesystem, SQLite, session logs, OS paths, or child processes belongs in an owning-package `*_adapter_test.go` adapter-lane test; if the assertions do not prove that host boundary, move the behavior into a CLI workflow test (or, only for pure dense logic, an in-memory unit test).

All three lanes are network-free, credential-free, isolated from operator data, and prevent real model agents. See `docs/developer/testing.md` for the full guide.

`make check` already runs `make quality`; do not run both separately as routine validation.

## Optional sandbox exploration

For exploratory CLI validation, see the [development sandbox](docs/developer/sandbox.md). Run `make sandbox`, choose a disposable task with `.sandbox/orpheus task list`, then use `.sandbox/orpheus task run <id> </dev/null` to stop at operator decisions. Always use the wrapper for sandbox commands, never the installed `orpheus`. Simulated agents read `.sandbox/scenario.yaml` on each launch; `scripts/scenarios/repair.yaml` demonstrates a send-back and repair. Preserve existing sandbox edits and data; do not reset or clean someone else's sandbox. Exploration is optional and does not replace `make check`.

## Task Tracking and Follow-Up

This project does **not** use agent-driven task management for the MVP workflow.

Agents should not manage the project task lifecycle. In normal work, do **not**:

- Pick work from `bd ready` or other backlog views.
- Claim, assign, prioritize, update, close, defer, or otherwise manage beads tasks.
- Treat beads as an agent TODO list for transient implementation steps.
- Run `bd dolt push` as part of session cleanup.

Use **bd (beads)** only to record follow-up work that should persist beyond the current session, such as:

- A bug or gap discovered while working that will not be fixed now.
- A user-requested follow-up item.
- A decision, chore, or investigation that needs explicit tracking later.

When creating follow-up beads, keep them concise and include enough context for a human to decide how to schedule them. Prefer:

```bash
bd create "Short follow-up title" --description "Context, relevant files, and why this needs follow-up" --type task
```

Humans own task selection, prioritization, assignment, and closure unless they explicitly ask the agent to perform a specific beads operation.

## Commits and Pushes

Agents should not commit, pull, rebase, push, or otherwise publish work unless explicitly asked by the user.

At the end of a session, report what changed and which checks were run. If checks were not run, say so. Do not treat work as incomplete merely because it has not been committed or pushed.

## Non-Interactive Shell Commands

**ALWAYS use non-interactive flags** with file operations to avoid hanging on confirmation prompts.

Shell commands like `cp`, `mv`, and `rm` may be aliased to include `-i` (interactive) mode on some systems, causing the agent to hang indefinitely waiting for y/n input.

**Use these forms instead:**
```bash
# Force overwrite without prompting
cp -f source dest           # NOT: cp source dest
mv -f source dest           # NOT: mv source dest
rm -f file                  # NOT: rm file

# For recursive operations
rm -rf directory            # NOT: rm -r directory
cp -rf source dest          # NOT: cp -r source dest
```

**Other commands that may prompt:**
- `scp` - use `-o BatchMode=yes` for non-interactive
- `ssh` - use `-o BatchMode=yes` to fail instead of prompting
- `apt-get` - use `-y` flag
- `brew` - use `HOMEBREW_NO_AUTO_UPDATE=1` env var
