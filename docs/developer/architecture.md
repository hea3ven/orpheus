# Architecture

## High-Level Overview

Orpheus is a daemonless Go CLI that coordinates coding-agent work across registered repositories. Each invocation builds the required services, reads the current local state, performs one explicit operation, and exits. Long-running work is limited to attached agent or review processes started by the invoking command.

The architecture uses a pragmatic layered structure:

- `cmd/orpheus` and `internal/cli` form the executable, composition, and presentation layer.
- `internal/workflow` owns built-in progression; `internal/workflow/review`, `internal/agent`, `internal/agentexec`, and `internal/doctor` provide specialized execution and diagnostic services.
- `internal/work` defines I/O-free work history and invariants. `internal/workstate` persists that history; `internal/taskstate` coordinates typed mutations and derives service views.
- `internal/task`, `internal/tasktarget`, `internal/taskbranch`, `internal/readiness`, `internal/status`, `internal/taskstats`, and `internal/publication` provide task contracts, policies, and projections.
- `internal/tasksource/{beads,gig}`, `internal/git`, and `internal/pullrequest` adapt task sources and external tools. `internal/registry`, `internal/state`, `internal/pathutil`, and `internal/logging` provide local infrastructure.

State ownership is intentionally split. The configured task source, Beads or Gig, is authoritative for task identity, lifecycle, relations, and evolving Orpheus Git facts stored in task metadata. Orpheus owns repository registration and workflow history: prepared context, executions, handoffs, retained output identities, review evidence, publication consent and delivery, external observations, and closure/cleanup receipts. Registry and workflow records use human-readable YAML below XDG roots; managed Gig task data uses an embedded SQLite database.

Runtime integrations include `bd`, `git`, `gh`, configured agent executables, and optional review tools such as Hunk. Go dependencies include Cobra, `yaml.v3`, and the Gig SDK with its pure-Go SQLite driver.

## Main Runtime Flow

1. CLI captures invocation dependencies and environment, resolves XDG paths, loads the registry, and selects a Beads or Gig adapter through source-neutral task contracts.
2. `workflow.Controller.Advance` reconciles interrupted attached work. Publication and Finalization select their driver from the persisted phase and share one operation loop; earlier phases still use route dispatch.
3. Preparation establishes a task branch and retained baseline in either the registered repository root or a dedicated worktree. Work-directory selection does not choose the publication flow.
4. Implementation executes the selected agent. Its own completion handoff and observed successful child exit permit `implementation.Service` to capture an ordinary Git revision. Output is saved before review admission, even when hook leftovers subsequently prevent a clean checkout.
5. Review evaluates that retained output against captured requirements, baseline/delta endpoints, destination, and required review slots. Checks, reviewers, and manual steps are read-only. Repairs append Implementation and fresh Review phases within the same workflow.
6. After review passes, `task run` automatically authorizes delivery of committed output. `workflow/delivery` records the selected input and resolved delivery settings, packages public history in place, and records observed delivery. Only recovery can prompt the operator during Publication. `task run` persists External review and stops after PR delivery, or persists Finalization and continues after direct delivery.
7. `task sync` reconciles External review and shares Finalization behavior with `task run`. Recorded PR merge or verified direct delivery permits source closure; cleanup retries independently. Status and workflow inspection project next actions from the recorded facts.

A confirmed `task reset` schedules a new workflow without checkout effects. Its next Preparation fetches the default branch, records a reset target before destructive work, and retries that target after partial failure. Earlier work remains history without lending the new workflow approval or consent.

The independent `doctor` flow scans registered repositories and Orpheus-owned task state for recoverable local inconsistencies. Its first diagnostic correlates missing supported harness usage facts, currently Codex and Pi, for implementation, review-agent, and terminal sync-conflict resolution executions with local session logs and mutates task state only when the operator supplies `--fix` and the match is safe.

## Dependency Boundaries

This sketch emphasizes ownership rather than enumerating every direct import:

```text
cmd/orpheus -> cli (composition, commands, terminal I/O)
                 -> workflow (progression, decisions, effect coordination)
                      -> review / agent / agentexec (specialized execution)
                      -> task contracts / Git and PR boundaries
                      -> taskstate (typed mutations and service projections)
                      -> workstate (validated load/save)
                           -> work (history and invariants)
                           -> state (generic storage and locks)
                 -> registry -> task.RepositorySource
                 -> tasksource/beads or tasksource/gig -> task contracts
                 -> status / taskstats / doctor (operator projections and diagnostics)
```

Production package imports are acyclic. `internal/work` has no project-package dependencies or I/O. `workstate` imports `work` and generic `state`, never workflow or CLI. `taskstate` consumes that persistence boundary rather than maintaining a second state format. Workflow and specialized executors do not import Cobra or CLI. Source-specific adapters are selected in composition, not imported by workflow, readiness, or status policy.

The layering is pragmatic, not strict dependency inversion: application services define narrow command interfaces that use Git types such as `git.CheckoutIdentity`, and configuration/profile services use registry and state infrastructure. Status imports workflow for its shared continuation view. Role-specific agent preparation belongs to `agent.PreparedExecution`; workflow and review reserve its selected facts, while callers supply streams and observation callbacks. Process execution and usage capture share `agent.Execute`.

## Package Responsibilities

### `cmd/orpheus`

- Provides the process entry point, executes the root Cobra command, prints terminal errors, and maps command failure to a non-zero process exit.

### `internal/agent`

- Integrates configured coding-agent profiles by loading and validating implementer and reviewer profile configuration, interpolating raw command arguments, and constructing structured Codex launch commands.
- Owns `PreparedExecution` for implementation, reviewer, and conflict-resolution launches, including profile selection, eligible repair-session selection, purpose-specific environment, and launch assembly. Prepared command, prompt, session, and usage baseline remain unchanged between reservation and launch; persistence and phase-success decisions stay with workflow/review.
- Owns the agent-facing execution contract: it resolves active implementation or review context from environment, registry, backend, task-state, and execution-target facts; renders backend-neutral prompts; and records idempotent implementation completion handoffs.
- Captures agent execution telemetry where supported, currently by correlating Codex and Pi session logs, records Pi-reported estimated cost when present, and estimates API-equivalent cost for recognized non-Pi models.

### `internal/agentexec`

- Defines the harness-neutral process execution contract used by implementation, review, and conflict-resolution agents.
- Runs attached children with caller-supplied streams, environment, directory, and cancellation; reports direct-child exit observations after reaping and draining output.
- Separates process startup and observed exit from best-effort usage capture and application success. It does not choose profiles, workflow progression, or publication.

### `internal/tasksource/{beads,gig}`

The parent directory is not a Go package; shared models and contracts remain in `internal/task`.

- Beads adapts `bd` reads, mutations, metadata, relationships, and local or managed workspaces while sanitizing its command environment.
- Gig uses the pinned public SDK and managed SQLite storage, not a Gig executable or adapter-owned SQL/schema machinery. The SDK owns native lifecycle effects and schema upgrades.
- Both translate native facts into source-neutral contracts and preserve unrelated metadata. Cross-repository dependency and parent links live on the consuming task or child, without proxy tasks or a second relationship store.
- Multi-call source operations and source/history writes are not transactions; partial outcomes require explicit inspection and retry. See [task sources](task-sources.md).

### `internal/cli`

- Defines the Cobra command tree and operator-facing and agent-facing commands.
- Interprets repository inspection results for registration, including remote and default-branch selection.
- Composes invocation-scoped dependencies explicitly, captures environment and paths, selects adapters, and supplies execution streams and frontend callbacks.
- Owns terminal tables, workflow phase/step headers, manual context, rolling output tails, input gates, watch behavior, help, and diagnostic/output separation. It renders semantic views and submits typed decisions; the controller selects lifecycle progression.

### `internal/doctor`

- Runs local, cross-repository diagnostics over registered repositories and Orpheus-owned task state, returning structured outcomes for CLI rendering.
- Owns safe repair policy for recoverable local facts. The current diagnostic re-correlates missing Codex and Pi execution usage from local session logs and persists only unique or safely disambiguated implementation, review-agent, or terminal sync-conflict matches when explicitly requested.

### `internal/git`

- `git.Commands` implements consumer-defined interfaces. It constructs and runs Git commands, logs diagnostics, and interprets output, exit statuses, and errors. Callers receive facts such as checkout identity, reflog actions, and remote branch tips.
- Preserves native safeguards: ordinary commits honor hooks and signing, creating a public branch requires that it not already exist on the remote, and worktree removal never uses force.
- [Workflow packages](#internalworkflow) choose the command sequence and decide when recovery is authorized. For example, `workflow/review` and `workflow/delivery` require explicit confirmation before discarding checkout changes during recovery.

### `internal/logging`

- Constructs structured application-diagnostic loggers and a safe discard implementation. Terminal verbosity and opt-in file severity are independent; neither sink captures agent transcripts or raw child output.
- Owns file event rendering and append-only writes to `$XDG_STATE_HOME/orpheus/orpheus.log` (default `~/.local/state/orpheus/orpheus.log`). It opens/closes per event, so commands need no shutdown hook. File-storage failures warn once and disable that sink without failing the operation or disabling terminal diagnostics.
- CLI owns loading the shared logging configuration and resolving the optional file destination. Rotation and cleanup remain operator-managed.

### `internal/publication`

- Loads shared publication defaults, validates integration flows and title policy, and renders PR titles using supported placeholders and required external references.
- Resolves integration flow and PR draft mode independently from task overrides, repository settings, global settings, then built-in defaults. Workflow retains the resolved target and owns delivery effects.

### `internal/pullrequest`

- Defines provider-neutral PR requests and lifecycle observations and adapts them through `gh`.
- Supports branch lookup, initial creation with selected draft mode, content updates, and lifecycle polling with actionable diagnostics. Recovery does not change an existing PR's draft/ready status.
- Does not model external review comments, threads, or their triage.

### `internal/readiness`

- Evaluates backend-neutral readiness policies that are shared by dispatch and status projection. The current policy gates a child task on the state and type of its immediate parent epic and explains blocked or inconsistent relationships.

### `internal/registry`

- Persists repository identity, paths, task-source kind/storage/prefix, Git defaults, branch/publication policy, PR mode and review-process overrides, and review-pipeline selection and aliases.
- Resolves deterministic local resources and translates persisted `registry.Repo` records into validated, source-neutral `task.RepositorySource` values through `TaskRepositorySource` and `TaskRepositorySources`.

### `internal/workflow/review`

- Loads and validates ordered check, manual, and agent-review pipelines with a built-in manual fallback.
- Executes steps and records actual results/findings through typed state ports. Semantic notifications and raw output ports leave terminal formatting in CLI.
- Selects the revision to review and requires a clean checkout at that retained revision before and after steps. A mutation fails review and preserves the changed checkout; a durable recovery choice blocks further review, repair, or publication until explicitly handled.
- Confirmed rollback restores the disclosed branch/commit and Git-visible changes, verifies success, and leaves the failed review as evidence. EOF, cancellation, and noninteractive input cannot authorize restoration.

### `internal/state`

- Resolves and confines XDG-backed configuration and data paths, creates owned directories, and provides strict YAML reads plus atomic YAML replacement for package-owned state.
- Separately resolves the XDG state root for optional diagnostics without moving existing config/data locations or creating storage during resolution.
- Provides the fail-fast global mutation lock used to serialize state-changing repository, dispatch, completion, synchronization, and finalization operations.

### `internal/status` and `internal/taskstats`

- Status combines task-source snapshots and local history into the shared operator queue/inventory, retaining relationship context and partial repository failures. Workflow-owned tasks use the controller's next-action view before task-wide metadata.
- Task statistics derive throughput, implementation/review outcomes, model cohorts, execution usage, and estimated costs from source facts and projected history. Unknown measurements remain distinct from zero.

### `internal/task`

- Defines source-neutral task/repository models, metadata, lifecycle statuses, relationships, and narrow read/mutation capabilities.
- Resolves prefixed IDs and aggregates reads while preserving source ownership, relationship context, and partial failures. Shared authoring/relationship services validate cross-repository dependencies, epic membership, and activation/completion waits.

### `internal/taskstate`

- Coordinates typed workflow mutations and derives transient run, review, event, and finalization views for application services and presentation.
- Records callbacks and observations at exact workflow/phase/step or branch-sync addresses. A handoff does not imply successful exit, captured output, review, or consent.
- Delegates authoritative persistence to `workstate`; flattened views and their aggregate statuses are never a second persisted authority.

### `internal/tasktarget` and `internal/taskbranch`

- Task-target policy owns reusable execution-target identity, expected-target calculation, and reconciliation shared by workflow, agent, CLI, and status consumers.
- `tasktarget` inventories worktrees, checks ownership, and coordinates safe removal for closed tasks. `tasktarget.Disk` supplies ordinary filesystem operations separately from Git worktree administration.
- `taskbranch` validates and renders branch templates. Established branch identity survives later template changes.

### `internal/work`

- Defines the I/O-free ownership tree and snapshot/successor invariants. Workflows contain append-only typed phase occurrences; only review phases contain configured step attempts.
- Separates process observations, completion, output, review scope/results, finding dispositions, publication selection/consent/delivery, PR outcomes, and source closure.
- Uses validated parent/index references rather than generated-ID registries or a persisted cursor. Captured contracts and known historical facts cannot be rewritten by a successor.

### `internal/workstate`

- Owns the authoritative workflow document at `repos/<repo-id>/tasks/<task-id>.yaml`, using serialization format 2 and an independent persistence conflict version.
- Strictly decodes closed alternatives and required addresses, validates snapshots and successors against independently loaded history, and saves with a document lock, expected-version check, and atomic replacement.
- Rejects unsupported documents without converting, deleting, or rewriting operator data.

### `internal/workflow`

- `Controller` owns task-run progression, options, phase reservation, review/repair budgets, typed responses, publication, and reset scheduling. `Inspect` is read-only; `Progress` is synchronous and separate from process streams.
- `preparation` establishes or reuses the task branch and checkout in either directory mode, retains the baseline, and applies authorized resets against a recorded target.
- `implementation` captures the resulting commit and tree. It checks commit parents and reflog evidence when reconciling an interrupted commit.
- `revision` shares retention and history checks. Verifying a retained commit, tree, and ref does not admit a checkout: admission also checks the worktree root, expected branch and commit, and ordinary Git status.
- `delivery` packages authorized publication input, integrates and pushes public commits, and reconciles interrupted delivery. Review does not decide to publish, and delivery does not close the source.
- `branchsync` provides branch synchronization, conflict checkpoints, and rollback checks shared by External review, direct delivery, and `doctor`.
- Sync reconciles PR outcomes and branch maintenance, executes delivery-qualified finalization, and retries source closure and local cleanup without repeating delivery.

## Durable Design Decisions

The current CLI is the only planned frontend, but application behavior must remain independent of Cobra and terminal I/O so that other frontends can be added later. Frontend-specific parsing, prompting, and rendering belong in `internal/cli`; reusable use-case transitions belong in application packages.

The built-in phases are Preparation, Implementation, Review, Publication, External review, and Finalization. Current work is derived from containment and the last occurrence, not a separately persisted cursor. Repairs stay in one workflow; reset appends another. This is an explicit sequential controller, not an arbitrary configurable workflow graph. Non-code outputs, PR import/comment automation, and a general repair-and-republish loop are not implemented by this model.

Review contracts retain the started slots and captured requirements. Continuation resolves the current pipeline and step by name/type against live configuration, preserving the started prefix and replacing only forward requirements. Earlier insertions are not retrospectively executed. Missing positions return configuration-repair advice. A repair starts a fresh review at the first step. See [continuing a review after configuration edits](../user/reviews.md#continue-after-configuration-edits).

Review approval applies only to the reviewed revision. `task run` authorizes delivery of all committed output after review passes, including later operator commits, hook changes, synchronization results, and conflict resolutions. Publication selects input from a clean checkout and records the reviewed revision, selected input, and delivered commit and tree separately. Only an exact commit and tree match carries reviewed provenance. Controller-produced implementation and repair output still require review. The destination branch is fixed at initial review; its observed tip may advance without retargeting the workflow.

Publication content belongs to the workflow, distinct from each effort's local commit message and technical explanation. Before delivery effects, `workflow/delivery` automatically records `PublicationConsent` for the exact selection, binding that content, input, review evidence, flow, destination, and applicable PR draft mode. This record is not a separate operator decision. The first authorization locks the content. Retries reuse the resolved target and recorded checkpoints despite later configuration changes. Draft mode applies only to PR creation.

Both directory modes package public history in place once, using ordinary hooks/signing. Intent and recovery input are durable before rewriting; the public result is recorded before remote writes. PR delivery releases obsolete private refs only after durable delivery; direct delivery releases them after durable public preparation. Historical identities remain inspectable without promising perpetual reachability of released private objects. Delivery authorization never permits destructive recovery. Restoring a checkout requires explicit confirmation of the disclosed reset target and changes to discard.

`task run` handles typed delivery outcomes: PR delivery waits in External review; direct delivery skips that phase and continues into Finalization. Finalization uses the preceding phase's recorded PR merge or verified destination delivery, records closure intent, reconciles the authoritative source, and records actual closure. Cleanup is a separately retryable consequence. Existing PR synchronization remains branch maintenance, not an implicit task-review or new-publication loop.

Explicit reset authorization schedules deferred destructive Preparation, not an immediate checkout reset. Preparation selects the fetched default-branch baseline, records its target before effects, and consumes authorization only after durable establishment. Native hard-reset/untracked-cleanup semantics apply, with no automatic stash or unfinished-work backup; ignored obstructions may be overwritten by baseline restoration. Recorded history is preserved.

One active controller per task and deliberate coordination of manual changes are operator responsibilities. Existing reservation, callback, and persistence checks protect Orpheus-owned sequencing; they are not a promise to support concurrent controllers or arbitrary external interference. Attached work releases the progression lock so child callbacks can record their own facts. External effects and YAML are not one transaction: intent, observations, and bounded reconciliation provide recovery without an exactly-once claim.

Task sources retain lifecycle authority. Beads and Gig adapters own native translation and storage behavior; application policy consumes shared contracts. Only the current workflow-state shape is supported. Unsupported records require explicit operator handling that preserves needed history; there is no automatic migration or permission to discard data on load failure.

Dependencies are wired manually once per invocation. Preserve explicit constructor/interface wiring rather than introducing a dependency-injection framework. Existing tests protect application/CLI and registry/task import direction, domain/persistence contracts, real adapter boundaries, and memory-backed CLI journeys; see [testing](testing.md).
