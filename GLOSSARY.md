# Orpheus

Orpheus is a CLI-first orchestration layer for coordinating existing coding agents across repository-local tasks, review boundaries, and publication while keeping a human operator in control.

## Language

### People and Control

**Operator**:
The engineer who chooses work, reviews outcomes, decides when work is safe to publish, and remains accountable for merge/finalization decisions.
_Avoid_: User, developer, driver

**Agent**:
A coding-agent instance launched by Orpheus for task implementation, review, or sync-conflict resolution; it runs through a harness and may use a configured model.
_Avoid_: Worker, bot, provider, harness

**Harness**:
The external coding-agent runtime or CLI that Orpheus executes for an agent, such as Pi or Codex.
_Avoid_: Provider, agent, model

**Model**:
The LLM selected for an agent through its harness configuration.
_Avoid_: Provider, harness, agent

**Provider**:
The organization or service that supplies a model or model pricing; it is not the agent runtime Orpheus executes.
_Avoid_: Harness, agent, runtime

**Agent Profile**:
A named configuration describing how an agent is launched, distinct from the task it performs.
_Avoid_: Agent type, provider, runtime

### Work Model

**Epic**:
A repository-scoped feature or goal large enough to be broken into multiple tasks.
_Avoid_: Project, initiative, plan

**Task**:
A repository-scoped unit of work with one coherent outcome, such as a code change, research result, or implementation plan.
_Avoid_: Issue, ticket, job

**Dependency**:
A relationship where one task cannot safely proceed until another task is complete.
_Avoid_: Blocker link, prerequisite

**Registered Repository**:
A repository registered with Orpheus for task discovery and repository-specific workflow policies.
_Avoid_: Repo record, source, checkout

**Task Source**:
The authoritative source of task lifecycle facts, including status, dependencies, timestamps, and completion.
_Avoid_: Task backend, task provider, task store, Orpheus database

**Beads**:
A supported task source for Orpheus; it owns the authoritative task lifecycle while Orpheus owns orchestration around that lifecycle.
_Avoid_: Internal task store, issue DB

**Gig**:
A supported task source for Orpheus; it owns task lifecycle facts while Orpheus owns execution and review history.
_Avoid_: Execution store, review store

### Workflow

**Workflow Configuration**:
The shared phases, steps, and progression rules that govern workflows for tasks.
_Avoid_: Workflow, work cycle, workflow definition, agent profile, review pipeline

**Workflow**:
One instance of a workflow configuration applied to a task, with its own progress and history. Pauses and repairs continue that workflow; a deliberate reset creates another.
_Avoid_: Work cycle, workflow run, agent execution, session

**Workflow Reset**:
A confirmed restart of task work from a chosen baseline that discards local checkout changes and begins a new workflow. Earlier workflow records remain history.
_Avoid_: Repair, resume, step retry

**Phase**:
A part of a task workflow with a distinct purpose and an explicit condition for finishing, such as implementation, review, or publication.
_Avoid_: Status, command, step

**Phase Attempt**:
One occurrence of a phase within a workflow. Returning to review after a repair begins another review phase attempt.
_Avoid_: Run, workflow, step attempt

**Review Step**:
An operator-visible, configured unit of task review that performs a check, agent assessment, or operator assessment.
_Avoid_: Phase, command, agent execution, workflow step

**Manual Assessment**:
The operator's submitted approval, request for changes, or final abort for one manual Review Step.
_Avoid_: Review approval, publication consent, draft, pause

**Manual Review Draft**:
Unsubmitted openings, replies, and status changes being edited for one Manual Assessment.
_Avoid_: Submitted discussion, completed assessment, review verdict

**Step Attempt**:
One effort to perform a review step. Retrying retains the earlier result as history.
_Avoid_: Run, phase attempt, session

**Work Artifact**:
A retained result of task work, such as a research report, implementation plan, or agent completion.
_Avoid_: Log, agent execution, task

**Revision**:
An identified, retained version of task output, such as code, a plan, or research, with its producing effort identified. Review and publication refer to that version; recording it implies neither review approval nor publication consent.
_Avoid_: Candidate, work checkpoint, latest changes, work directory, completion summary

**Checkpoint Branch**:
The local branch retaining a workflow's code revisions, independent of the chosen work directory and distinct from the task branch selected for publication.
_Avoid_: Task branch, integration destination, publication branch

**Task Baseline**:
The recorded starting version against which the cumulative changes of a workflow are measured. It is distinct from the branch that will receive published changes.
_Avoid_: Integration destination, previous revision, review delta

**Review Delta**:
The changes between a particular earlier revision and the current revision, presented to focus review. Reviewing that delta does not by itself establish that the entire task satisfies review requirements.
_Avoid_: Task diff, review approval, latest changes

**Review Scope**:
The task requirements and comparison context under which a revision is evaluated, including the relevant baseline and integration destination for code changes.
_Avoid_: Revision, task description, branch name

**Review Contract**:
The captured requirements under which a particular task review evaluates its output. A successful subset does not satisfy the complete contract.
_Avoid_: Review result, latest pipeline configuration, approval

**Publication Content**:
The publication commit subject and body and PR description maintained for the cumulative outcome of one workflow, distinct from an individual agent completion.
_Avoid_: Detailed summary, publication draft, completion summary

**Publication Consent**:
The operator's authorization to deliver committed task output after successful review using the configured integration flow and destination. It does not extend review approval to later changes.
_Avoid_: Review approval, agent completion, task completion

**Publication Commit**:
The public commit prepared for delivery. It can combine multiple revisions and include changes made after review.
_Avoid_: Revision, agent completion, review approval

**PR Description**:
The authored description of a task's cumulative outcome intended for its pull request, distinct from a commit message or reviewer-facing technical explanation.
_Avoid_: Detailed description, detailed summary, PR body

**External Review**:
The period between publishing a pull request and confirming its merge, during which its branch may be synchronized with the integration destination.
_Avoid_: Task review, publication, conflict resolution

**Branch Sync**:
One effort to bring a published task branch up to date with its integration destination, resolving conflicts when needed and delivering the resulting branch changes.
_Avoid_: Implementation, task review, publication

### Execution and Review

**Agent Execution**:
One execution of an agent for a particular purpose, such as implementation, review, or conflict resolution, with its own outcome and usage record.
_Avoid_: Run, implementation run, provider execution, harness run

**Session**:
A harness-provided identity or log stream used to correlate an agent execution with usage data.
_Avoid_: Run, agent execution, task

**Review-Agent Step**:
An agent execution inside a task review pipeline, focused on evaluating completed task work rather than implementing the original task.
_Avoid_: Run, PR review, provider step

**Agent Usage**:
The measured or estimated resource use of an agent execution, comprising token usage, working time, and estimated cost.
_Avoid_: Billing, exact cost

**Token Usage**:
The measured token counts for an agent execution, retained by category as reported by the harness; distinct from execution duration and cost.
_Avoid_: Billing usage, raw tokens

**Estimated Cost**:
The monetary estimate attributed to an agent execution, either a Harness-Reported Cost or an API-Equivalent Cost. Neither is guaranteed to match subscription billing or vendor invoices.
_Avoid_: Exact cost, actual cost, billed cost, collected cost

**Harness-Reported Cost**:
An Estimated Cost emitted directly by the harness in its telemetry and recorded by Orpheus without applying Orpheus's own pricing table.
_Avoid_: Actual cost, billed cost, invoice cost, collected cost

**API-Equivalent Cost**:
An Estimated Cost computed by Orpheus from captured Token Usage and public provider API rates when the harness does not report cost, including explicit assumptions for token classes the harness omits.
_Avoid_: Exact cost, billed cost, vendor cost

**Unknown Usage**:
A Token Usage result whose values cannot be reliably determined, with an explicit reason for the uncertainty.
_Avoid_: Zero usage, missing data, harness failure, session failure

**Unknown Cost**:
An execution cost that cannot be determined—such as when no Harness-Reported Cost is available and required token counts or provider rates are missing—recorded with an explicit reason rather than zero.
_Avoid_: Zero cost, free run

**Elapsed Time**:
The time from the launch of an agent process to its observed exit, including interactive waits.
_Avoid_: Working time, full task time

**Working Time**:
The time spent actively handling turns during an agent execution, excluding identifiable waits for the operator. It comprises Agent Time and Tool Time.
_Avoid_: Elapsed time, model compute time

**Tool Time**:
The portion of Working Time during which one or more tools perform work for the agent. Concurrent or nested work counts only once.
_Avoid_: Sum of tool durations

**Agent Time**:
The portion of Working Time outside tool execution, including model requests and orchestration.
_Avoid_: Model compute time, elapsed time

**Full Task Time**:
The elapsed time from task creation in the task source to finalization or task-source closure.
_Avoid_: Elapsed time, implementation lifecycle time

**Implementation Lifecycle Time**:
The elapsed time from the first Orpheus dispatch for a task to finalization or task-source closure.
_Avoid_: Full task time, elapsed time

**Agent Context**:
The task-source-agnostic task and repository guidance that Orpheus gives an agent for the current execution.
_Avoid_: Prompt, task dump, Beads context

**Agent Completion**:
The handoff of one agent effort to task review, with its local commit message and reviewer-facing technical explanation, distinct from cumulative workflow publication content. It is not task completion or authorization to publish.
_Avoid_: Completion handshake, task completion, done state, merge readiness

**Work Directory**:
The checkout assigned to task work, either the registered repository root or a dedicated Orpheus worktree. Its location is independent of the branch and workflow used for that work.
_Avoid_: Workspace, folder, working copy

**Worktree**:
A dedicated Git worktree created or reused by Orpheus as a task's isolated work directory.
_Avoid_: Workspace, clone, checkout

**Task Branch**:
The branch that carries a task's reviewed changes through publication.
_Avoid_: Work branch, feature branch, implementation branch

**Integration Flow**:
The way reviewed task work is integrated: through a pull request or by merging the task branch into the integration destination. It is independent of the task's work directory.
_Avoid_: Task target, publishing target, branch mode, review mode

**Integration Destination**:
The branch that receives reviewed task work, either as the pull-request base or the destination of a direct merge.
_Avoid_: Work directory, task branch, integration flow

**Task Review**:
The evaluation of a revision through automated steps, manual decisions, or both. Passing task review satisfies the review prerequisite for publishing that revision.
_Avoid_: Local review, PR review, code review, task approval, approval

**Manual Assessment**:
The operator's submitted decision for a manual review step, approving its result, requesting changes, or deliberately ending the review.
_Avoid_: Publication consent, review draft, task completion

**Review Thread**:
A workflow-local conversation with a stable ID, ordered comments, and explicit open or resolved status. Thread status is independent of the review decision.
_Avoid_: Finding, blocker, task proposal, PR comment

**Review Verdict**:
An AI reviewer’s explicit Approve or Send back for one step attempt. Orpheus acts on it only after observing process exit and verifying the checkout.
_Avoid_: Exit code, thread resolution, publication consent

**Publication**:
The delivery of reviewed task work beyond the task review boundary to the remote repository, through a pull request or a direct merge.
_Avoid_: Finalization, sync, release, deploy

**Finalization**:
The recording of task closure and local cleanup after a pull request is confirmed merged or direct integration is delivered.
_Avoid_: Publication, sync, completion

**Pull Request**:
The external review object for feature-branch work after task review has passed.
_Avoid_: Review, publication, merge request

**Sync**:
The reconciliation of published task work with external pull-request state, task-source lifecycle facts, and the integration destination. It does not create new pull requests.
_Avoid_: Publication, polling, PR creation

### Status and Policy

**Status Projection**:
Orpheus' local operator-facing classification of tasks using task-source facts, agent execution facts, review state, and policy state.
_Avoid_: Task status, task lifecycle, dashboard

**Ready to Run**:
A status projection for tasks that Orpheus considers eligible for agent execution under its local readiness policy.
_Avoid_: Backend ready, bd ready, available

**Blocked**:
A status projection for work waiting on task-source blocking, incomplete dependencies, or an inactive parent epic.
_Avoid_: Needs attention, error, policy failure

**Reviewing**:
A status projection for tasks at a review boundary, including task review before publication and external pull-request review after publication.
_Avoid_: In review, approved, completed

**Needs Attention**:
A status projection for tasks that require operator correction before Orpheus can proceed safely.
_Avoid_: Error, repository failure, blocked

**Publication Policy**:
The guidance and title-formatting rules for a workflow's publication commit subject and the pull-request title derived from it.
_Avoid_: Repository publication policy, commit template, PR template, Jira policy

**Tracking Reference**:
A task-source reference to another tracking system, such as a work-ticket key, used by repository publication policies when required.
_Avoid_: External reference, Jira ID, ticket number, task id
