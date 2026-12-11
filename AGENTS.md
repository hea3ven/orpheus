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

Read the [testing guide](docs/developer/testing.md) before adding or changing tests. Prefer coherent behavioral journeys over one test per function or branch. Before adding a test, identify the observable contract, a plausible regression, and the existing test that owns that behavior. Extend that owner when the new case protects the same contract. Keep focused tests for distinct parsing, calculation, safety, persistence, and boundary contracts; do not duplicate a workflow across layers.

Use independent expectations that would fail for a plausible incorrect implementation. Coverage gains, test counts, and executing a branch do not establish test value. When removing or consolidating tests, preserve consequential assertions in a named owner. Reviewers requesting additional tests must name the missing regression and explain why existing tests would miss it. Follow the guide's assertion and consolidation checks.

## Validation

Run `make check` after changes to production code, tests, dependencies, executable scripts, or build/test configuration. It runs formatting, the unit lane once, the integration lane once, linting, and a CLI build.

Do not run formatting, tests, quality checks, linting, or builds for documentation-only changes, including prompts and agent instructions. Use only relevant document checks, such as link verification and `git diff --check`. Read-only analysis or review requires no validation run unless the user explicitly requests one. Base this decision on changes made for the current task, not unrelated pre-existing changes in the checkout.

Quality runs the lanes in sequence and allows Go's default package concurrency within each lane. Keep `-parallel=1` until the final intra-package isolation task. Routine `make check` runs each lane once and labels timing **not evaluated**. Reports distinguish command wall time (developer wait) from selected package work (the sum of elapsed times for packages that ran selected tests).

PR timing compares fresh exact base and synthetic-merge measurements on one runner, using one candidate collector, matching configuration, isolated build caches, and one excluded full warm-up per revision. One pair is measured initially; suspected violations trigger four more alternating pairs and five-sample medians. Missing, failed, incomplete, or incompatible evidence leaves timing **unevaluated**, blocking CI rather than claiming a regression. Never load base policy for measurement, selectively retry failed samples, or let confirmation erase first-sample candidate coverage findings. `.quality.yml` retains coverage floors and timing tolerances, not absolute timing ceilings. Coverage-policy refreshes are explicit single-pass operations: unit once, then integration once, with no retries or timing confirmation. Failed or incomplete collection must leave policy untouched. Do not mix scheduling modes in timing comparisons or add machine-specific timing bounds.

`make test-unit` is the explicit package-owned unit lane; `make test` remains its compatibility alias. Unit tests use injected collaborators and require only Go: they do not invoke Git, Beads, gh, Codex, or Pi executables. `make test-integration` executes only cross-package workflows and isolated local Git, Beads, compiled-CLI, or child-process contracts. It requires `git` and `bd` on `PATH` (some schema tests also skip unless `dolt` is available).

Integration test sources use `//go:build integration`. Their top-level names begin `TestIntegrationWorkflow`, `TestIntegrationAdapterContract`, or `TestIntegrationBinaryE2E`; these are review categories, not separate measured lanes. Untagged non-prefixed tests are units. The convention validator rejects any top-level body that would be omitted from or selected by both lanes. Build constraints, not the `-run` filter alone, assign lane membership.

Classify integration tests by what they prove. Workflow integration is a fast, strictly in-memory journey through the in-process CLI. Put it in `internal/cli`, use `package cli_test` and `*_workflow_test.go`, and reuse the shared fixtures. Run real routing, services, review pipelines, and memory-backed stores, replacing all external effects with semantic in-memory collaborators. Workflow tests must never access the host filesystem, create temporary directories, open SQLite databases, spawn child processes, access the network, clear fixture stubs, or wire production disk/process adapters (such as usage/session-log capture, canonical session comparison, resume session inspection, OS state path resolution, Git, PR hosting, task backends, or agent launchers). When behavior spans CLI orchestration and a concrete disk, SQLite, session-log, Git, or process boundary, assert CLI orchestration and seam inputs/outputs in `*_workflow_test.go` with in-memory collaborators and test the concrete boundary directly in the owning package's unit or `*_adapter_test.go` tests. Do not keep a duplicate service-level workflow layer; `TestIntegrationWorkflowTaskRunRetainsAgentEditsForManualReview` is the reference journey. Adapter contracts live in `*_adapter_test.go` files and call the owning package's concrete filesystem, SQLite, OS-path, Git, Beads, gh, terminal, or child-process boundary directly. Do not invoke the CLI or a higher-level service to retest a downstream adapter. Supporting imports and domain values do not change ownership; the behavior being asserted does. For example, `TestIntegrationAdapterContractAttachedLauncherStreamsBeforeExitAndReapsCanceledChild` owns process streaming and reaping. Binary E2E compiles and starts a binary only when compilation, startup, exit handling, packaging, or recursive process behavior matters; `TestIntegrationBinaryE2EReviewerWritesThreadAndVerdictThroughRecursiveCLI` owns recursive CLI calls. During review, treat any real filesystem, temporary directory, SQLite, network, child-process, or production disk/process adapter dependency in a CLI workflow test as a placement defect to be split to an owning-package unit or adapter-contract test, even when the test's assertions exercise that boundary. Outside workflow tests, challenge every real filesystem and process dependency; if the assertions do not prove that boundary, replace it with an injected collaborator or a unit test. Temporary disk use alone does not make a test an integration.

Both lanes are network-free, credential-free, isolated from operator data, and prevent real model agents. See `docs/developer/testing.md` for the full guide, including focused on-demand coverage audits.

`make check` already runs `make quality`; do not run both separately as routine validation. If quality reports `policy_update_required` or an intentional coverage-floor violation, run `make quality-policy-update` and review the `.quality.yml` diff.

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

## Handling merge conflicts

When handling merge conflicts in a branch due to the .quality.yml file, use the changes from the upstream branch discarding the local branch changes and then run `make quality-policy-update` before finishing.
