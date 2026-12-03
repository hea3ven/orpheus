package agent

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/work"
)

// ActiveContextRenderOptions controls optional implementation-agent context sections.
type ActiveContextRenderOptions struct {
	InteractionMode AgentInteractionMode
}

// AgentInteractionMode controls how implementation agents should handle
// human-facing decisions during a run.
type AgentInteractionMode string

const (
	// AgentInteractionModeUnspecified omits profile-controlled interaction guidance.
	AgentInteractionModeUnspecified AgentInteractionMode = ""

	// AgentInteractionModeInteractive tells the agent it may ask the operator
	// for critical clarifications.
	AgentInteractionModeInteractive AgentInteractionMode = "interactive"

	// AgentInteractionModeNonInteractive tells the agent to proceed autonomously.
	AgentInteractionModeNonInteractive AgentInteractionMode = "non-interactive"
)

// RenderActiveContext renders backend-neutral instructions for the active agent.
func RenderActiveContext(ctx ActiveContext) string {
	return RenderActiveContextWithOptions(ctx, ActiveContextRenderOptions{})
}

// RenderActiveContextWithOptions renders backend-neutral instructions for the active agent.
func RenderActiveContextWithOptions(ctx ActiveContext, opts ActiveContextRenderOptions) string {
	if ctx.Progressive {
		return renderProgressiveContext(ctx, opts)
	}
	var builder strings.Builder

	appendContextHeader(&builder, ctx)
	appendRepositoryContext(&builder, ctx.Repository)
	appendExecutionTargetContext(&builder, ctx)
	appendFollowUpContext(&builder, ctx.FollowUp)
	appendPublicationContext(&builder, ctx.Publication, ctx.PublicationLocked)
	appendAgentInteractionGuidance(&builder, opts)
	appendExecutionContract(&builder, ctx)

	return builder.String()
}

// RenderConflictResolutionContext renders instructions for a sync conflict agent.
func RenderConflictResolutionContext(ctx ConflictResolutionContext) string {
	var builder strings.Builder

	appendConflictResolutionContextHeader(&builder, ctx)
	appendRepositoryContext(&builder, ctx.Repository)
	appendConflictResolutionTargetContext(&builder, ctx)
	appendPublicationContext(&builder, ctx.Publication, ctx.PublicationLocked)
	appendConflictResolutionGuidance(&builder, ctx)
	appendConflictResolutionContract(&builder, ctx)

	return builder.String()
}

func appendAgentInteractionGuidance(builder *strings.Builder, opts ActiveContextRenderOptions) {
	switch opts.InteractionMode {
	case AgentInteractionModeInteractive:
		builder.WriteString("\nInteraction guidance:\n")
		appendInteractiveAgentGuidance(builder)
	case AgentInteractionModeNonInteractive:
		builder.WriteString("\nInteraction guidance:\n")
		appendNonInteractiveAgentGuidance(builder)
	}
}

func appendInteractiveAgentGuidance(builder *strings.Builder) {
	builder.WriteString("- This is an attached interactive implementation session; ")
	builder.WriteString("you may ask the human operator for clarification or decisions.\n")
	builder.WriteString("- Minimize interruptions: ask only for critical ambiguity ")
	builder.WriteString("or major product/architecture decisions.\n")
	builder.WriteString("- Make low-risk, low-level implementation decisions independently.\n")
}

func appendNonInteractiveAgentGuidance(builder *strings.Builder) {
	builder.WriteString("- This is a non-interactive implementation session; ")
	builder.WriteString("do not ask the human operator for clarification or decisions.\n")
	builder.WriteString("- Decide independently when a reasonable, low-risk path exists.\n")
	builder.WriteString("- If continuation is impossible without human input, fail clearly ")
	builder.WriteString("and explain the blocking decision or missing information.\n")
	builder.WriteString("- Before finishing, summarize significant decisions in the visible ")
	builder.WriteString("terminal/session output.\n")
}

func appendFollowUpContext(builder *strings.Builder, followUp *ContextFollowUp) {
	if followUp == nil {
		return
	}

	builder.WriteString("\nReview follow-up:\n")
	if len(followUp.RequiredFindings) > 0 {
		appendPromptLine(builder, "- Review attempt", fmt.Sprintf("%d", followUp.RequiredFindings[0].ReviewAttempt))
	} else if len(followUp.AdvisoryFindings) > 0 {
		appendPromptLine(builder, "- Review attempt", fmt.Sprintf("%d", followUp.AdvisoryFindings[0].ReviewAttempt))
	}
	builder.WriteString("- This is a continuation of completed work.\n")
	builder.WriteString("- Do not reimplement the original task.\n")
	builder.WriteString("- Fix every required blocking finding before completing this run.\n")
	builder.WriteString("- Consider advisory opportunities only when they remain applicable, task-scoped, and safe.\n")
	builder.WriteString("- Advisory work is best-effort: leaving an advisory unresolved does not fail this run or block publication.\n")
	builder.WriteString("- Preserve the current task branch and worktree target.\n")
	builder.WriteString("- This Orpheus run attempt is a new completion boundary; after the repair, call `orpheus agent done` exactly once for the current attempt.\n")
	builder.WriteString("- A successful `orpheus agent done` visible in resumed session history belongs to an earlier attempt and does not complete this follow-up.\n")
	appendFollowUpFindings(builder, "Required blocking findings", followUp.RequiredFindings)
	appendFollowUpFindings(builder, "Advisory opportunities", followUp.AdvisoryFindings)
}

func appendFollowUpFindings(builder *strings.Builder, heading string, findings []ContextReviewFinding) {
	builder.WriteString("\n")
	builder.WriteString(heading)
	builder.WriteString(":\n")
	if len(findings) == 0 {
		builder.WriteString("- (none)\n")
		return
	}
	for _, finding := range findings {
		appendPromptLine(builder, fmt.Sprintf("- Finding %d title", finding.Index+1), finding.Title)
		appendPromptBlock(builder, "  Description", finding.Description)
		appendPromptBlock(builder, "  Suggested action", finding.SuggestedAction)
	}
}

func appendContextHeader(builder *strings.Builder, ctx ActiveContext) {
	builder.WriteString("# Orpheus Agent Context\n\n")

	builder.WriteString("Task:\n")
	appendPromptLine(builder, "- ID", ctx.Task.ID)
	appendPromptLine(builder, "- Title", ctx.Task.Title)
	appendPromptLine(builder, "- External reference", ctx.Task.ExternalRef)
	appendPromptBlock(builder, "- Description", ctx.Task.Description)
	appendPromptBlock(builder, "- Acceptance criteria", ctx.Task.AcceptanceCriteria)
}

func appendConflictResolutionContextHeader(builder *strings.Builder, ctx ConflictResolutionContext) {
	builder.WriteString("# Orpheus Sync Conflict Resolution Context\n\n")

	builder.WriteString("Task:\n")
	appendPromptLine(builder, "- ID", ctx.Task.ID)
	appendPromptLine(builder, "- Title", ctx.Task.Title)
	appendPromptLine(builder, "- External reference", ctx.Task.ExternalRef)
	appendPromptBlock(builder, "- Description", ctx.Task.Description)
	appendPromptBlock(builder, "- Acceptance criteria", ctx.Task.AcceptanceCriteria)
	if ctx.PRURL != "" {
		appendPromptLine(builder, "- Pull request", ctx.PRURL)
	}
	appendPromptLine(builder, "- Integration destination", fmt.Sprintf("%s/%s at %s", ctx.Destination.Remote, ctx.Destination.Branch, ctx.Destination.Commit))
}

func appendRepositoryContext(builder *strings.Builder, repo ContextRepository) {
	builder.WriteString("\nRepository:\n")
	appendPromptLine(builder, "- ID", repo.ID)
	appendPromptLine(builder, "- Name", repo.Name)
	appendPromptLine(builder, "- Registered root", repo.Root)
	appendPromptLine(builder, "- Registered default branch", repo.DefaultBranch)
}

func appendExecutionTargetContext(builder *strings.Builder, ctx ActiveContext) {
	builder.WriteString("\nExecution target:\n")
	appendPromptLine(builder, "- Work Directory", ctx.Target.Path)
	appendPromptLine(builder, "- Current branch", ctx.Target.Branch)
	appendPromptLine(builder, "- Task baseline", ctx.Target.BaselineCommit)
	appendPromptLine(builder, "- Current directory", ctx.Target.CurrentDirectory)
	appendPromptLine(builder, "- Run attempt", fmt.Sprintf("%d", ctx.Run.Attempt))
	if strings.TrimSpace(ctx.Run.Agent) != "" {
		appendPromptLine(builder, "- Agent", ctx.Run.Agent)
	}
}

func appendConflictResolutionTargetContext(builder *strings.Builder, ctx ConflictResolutionContext) {
	builder.WriteString("\nExecution target:\n")
	appendPromptLine(builder, "- Work Directory", ctx.Target.Path)
	appendPromptLine(builder, "- Current branch", ctx.Target.Branch)
	appendPromptLine(builder, "- Current directory", ctx.Target.CurrentDirectory)
}

func appendConflictResolutionGuidance(builder *strings.Builder, ctx ConflictResolutionContext) {
	builder.WriteString("\nConflict resolution scope:\n")
	builder.WriteString("- Resolve only the merge conflicts from syncing the recorded integration destination into this task branch.\n")
	builder.WriteString("- Do not implement unrelated task changes, refactor unrelated code, or address review feedback.\n")
	builder.WriteString("- Inspect `git status` and the conflicted files, edit only what is needed to resolve those conflicts, and stage the resolved conflict files.\n")
	if len(ctx.ConflictFiles) == 0 {
		builder.WriteString("- Conflicted files: inspect `git status --short` in the execution target.\n")
		return
	}
	builder.WriteString("- Conflicted files (quoted, with escapes for control characters):\n")
	for _, file := range ctx.ConflictFiles {
		builder.WriteString("  - ")
		builder.WriteString(strconv.Quote(file))
		builder.WriteString("\n")
	}
}

func appendConflictResolutionContract(builder *strings.Builder, ctx ConflictResolutionContext) {
	builder.WriteString("\nExecution contract:\n")
	builder.WriteString("- This is a non-interactive sync conflict-resolution session; do not ask the human operator for clarification or decisions.\n")
	builder.WriteString("- Do not run `orpheus agent done` or `orpheus task run`.\n")
	builder.WriteString("- Do not create commits, push branches, merge pull requests, close tasks, or change task metadata.\n")
	if ctx.PRURL != "" {
		builder.WriteString("- Leave the merge in progress after staging the resolved conflict files; Orpheus sync will commit and push after you exit.\n")
	} else {
		builder.WriteString("- Leave the merge in progress after staging the resolved conflict files; Orpheus will commit the local sync after you exit. Destination delivery requires publication consent; the task branch is not pushed.\n")
	}
	builder.WriteString("- If the conflicts cannot be resolved safely, exit nonzero and explain the blocker in the visible terminal/session output.\n")
}

func appendExecutionContract(builder *strings.Builder, ctx ActiveContext) {
	builder.WriteString("\nExecution contract:\n")
	if ctx.FollowUp != nil {
		builder.WriteString("- Fix the required blocking findings; advisories are best-effort and must be addressed only when still applicable, task-scoped, and safe. Do not reimplement the original task.\n")
		builder.WriteString("- Preserve the current task branch/worktree target.\n")
	}
	switch ctx.Target.Kind {
	case ExecutionTargetWorktree:
		builder.WriteString("- You are running in the deterministic task worktree and task branch.\n")
		appendFeatureBranchExecutionContract(builder, ctx.Task.ID, ctx.Repository.SummaryGuidance, ctx.Repository.SummaryGuidanceStyle)
	case ExecutionTargetRepoRoot:
		builder.WriteString("- You are running in the registered repository root on the task branch.\n")
		appendFeatureBranchExecutionContract(builder, ctx.Task.ID, ctx.Repository.SummaryGuidance, ctx.Repository.SummaryGuidanceStyle)
	case ExecutionTargetMain:
		builder.WriteString("- You are running in the registered repository root on the registered default branch.\n")
		builder.WriteString("- This recorded default-branch context needs operator repair before publication; new work must start on a task branch.\n")
		appendFeatureBranchExecutionContract(builder, ctx.Task.ID, ctx.Repository.SummaryGuidance, ctx.Repository.SummaryGuidanceStyle)
	default:
		builder.WriteString("- The execution target is unknown; stop and ask the human operator for help.\n")
	}
}

func appendFeatureBranchExecutionContract(
	builder *strings.Builder,
	taskID string,
	summaryGuidance string,
	summaryGuidanceStyle string,
) {
	builder.WriteString("- Keep implementation work inside the execution target path.\n")
	appendAgentDoneContract(builder, summaryGuidance, summaryGuidanceStyle)
	builder.WriteString("- After `orpheus agent done`, Orpheus will record PR-ready completion data for feature-branch publication.\n")
	builder.WriteString("- The human operator will later run `orpheus task run ")
	builder.WriteString(taskID)
	builder.WriteString("` to review and publish the feature branch as a pull request; do not run it yourself unless explicitly asked.\n")
}

func appendAgentDoneContract(builder *strings.Builder, summaryGuidance string, summaryGuidanceStyle string) {
	builder.WriteString("- Do not create Git commits yourself. Leave completed changes uncommitted; Orpheus owns commit creation at the appropriate workflow stage.\n")
	builder.WriteString("- When implementation and checks are complete, write the body fields to files and finish with `orpheus agent done --commit-subject '<subject>' --commit-body-file <path> --technical-explanation-file <path>`; on the first handoff also supply `--pr-description-file <path>`.\n")
	appendSummaryGuidanceContract(builder, summaryGuidance, summaryGuidanceStyle)
	appendAgentDoneFields(builder)
	appendCompletionTextTransportGuidance(builder)
	appendAgentDoneAttemptRules(builder, " (see Run attempt above)")
}

func appendAgentDoneFields(builder *strings.Builder) {
	builder.WriteString("- Use `--commit-body` or `--commit-body-file` for the mandatory local commit body describing this effort.\n")
	builder.WriteString("- Maintain one cumulative PR description, not a separate description for each repair. Supply it initially; omit publication fields on repairs unless updating them. Prefer `--pr-description-file` for Markdown; `--pr-description` is only for a safely quoted inline value.\n")
	builder.WriteString("- The first handoff seeds workflow publication subject/body from the local message unless overridden. Use `--publication-commit-subject`, `--publication-commit-body` or `--publication-commit-body-file`, and `--pr-description` or `--pr-description-file` to replace only supplied publication fields before operator proceed. Both local and publication commit bodies are mandatory.\n")
	builder.WriteString("- Publication fields become read-only at the first explicit operator proceed, not review approval; retries do not unlock them. Later local handoffs may still describe local work without publication updates.\n")
	builder.WriteString("- The public squash message uses only publication subject/body. The PR title derives from the publication subject via title policy; the PR uses the cumulative description and optional generated review-process section. Technical explanations are reviewer-facing, not public commit content.\n")
	builder.WriteString("- Use exactly one technical explanation source. Prefer `--technical-explanation-file` for Markdown; `--technical-explanation` is only for a safely quoted inline value. Explain implementation rationale and notable code changes without replacing the PR description.\n")
}

func appendAgentDoneAttemptRules(builder *strings.Builder, attemptReference string) {
	builder.WriteString("- `orpheus agent done` is a one-time completion handoff for this Orpheus run attempt")
	builder.WriteString(attemptReference)
	builder.WriteString(", not once per reusable harness session: call it exactly once after ")
	builder.WriteString("finishing the current attempt's work, whether this harness session is fresh or resumed.\n")
	builder.WriteString("- A successful `orpheus agent done` visible in resumed session history belongs to an earlier ")
	builder.WriteString("Orpheus run attempt and does not satisfy the current attempt.\n")
	builder.WriteString("- After this attempt successfully records completion, do not run `orpheus agent done` again ")
	builder.WriteString("even if this interactive session continues; repeated same-attempt calls are no-ops and the ")
	builder.WriteString("first handoff remains authoritative.\n")
}

func appendCompletionTextTransportGuidance(builder *strings.Builder) {
	builder.WriteString("\nSafe reporting text:\n")
	builder.WriteString("- Keep reporting files in a private temporary directory outside the task checkout so they are not captured as task changes.\n")
	builder.WriteString("- Never place generated prose inside a double-quoted shell argument. JSON string escaping is not Bash quoting; apply shell quoting when running a shell command.\n")
	builder.WriteString("- In Bash, double quotes still expand backticks and `$()` command substitutions (and `$variable` expansions), so generated Markdown can execute commands or be changed before Orpheus receives it.\n")
	builder.WriteString("- Prefer the existing file flags for multiline or Markdown content. Do not place arbitrary raw text in a fixed-delimiter heredoc: a line equal to its delimiter ends it. Instead, base64-encode generated file contents and decode each payload from a single-quoted shell literal; standard base64 data contains no apostrophes.\n")
	builder.WriteString("- For unavoidable inline plain-text fields, use a single-quoted shell literal. To embed an apostrophe, close the quote, write `\\'`, and reopen it: `'O'\\''Brien'`.\n")
	builder.WriteString("\nExample:\n```bash\n")
	builder.WriteString("report_dir=$(mktemp -d /tmp/orpheus-completion.XXXXXX)\n")
	appendBase64ReportFile(builder, "$report_dir/pr-description.md", "IyMgUHJlc2VydmUgbGl0ZXJhbCBNYXJrZG93bgoKS2VlcCBgYmFja3RpY2tzYCwgJChjb21tYW5kcyksIGEgc3RhbmRhbG9uZSBkZWxpbWl0ZXI6CkVPRgphbmQgTydCcmllbiBhcyB3cml0dGVuLgo=")
	appendBase64ReportFile(builder, "$report_dir/technical-explanation.md", "VGhlIGZpbGUgdHJhbnNwb3J0IHByZXNlcnZlcyBnZW5lcmF0ZWQgTWFya2Rvd24gdmVyYmF0aW0uCg==")
	builder.WriteString("orpheus agent done \\\n")
	builder.WriteString("  --commit-subject 'fix: preserve O'\\''Brien reporting' \\\n")
	builder.WriteString("  --commit-body 'Preserve O'\\''Brien reporting text.' \\\n")
	builder.WriteString("  --pr-description-file \"$report_dir/pr-description.md\" \\\n")
	builder.WriteString("  --technical-explanation-file \"$report_dir/technical-explanation.md\"\n")
	builder.WriteString("```\n")
	builder.WriteString("- Verify every reporting command succeeded before exiting or retrying it. If its result is ambiguous, inspect recorded state; do not blindly retry a command that may already have recorded completion.\n")
}

func appendBase64ReportFile(builder *strings.Builder, path string, payload string) {
	builder.WriteString("printf '%s' '")
	builder.WriteString(payload)
	builder.WriteString("' | base64 --decode >\"")
	builder.WriteString(path)
	builder.WriteString("\"\n")
}

func appendSummaryGuidanceContract(builder *strings.Builder, summaryGuidance string, summaryGuidanceStyle string) {
	policy := publication.Policy{SummaryGuidance: summaryGuidance, SummaryGuidanceStyle: summaryGuidanceStyle}
	style, guidance := policy.EffectiveSummaryGuidance()
	if style == publication.SummaryGuidanceStyleCustom {
		appendPromptBlock(builder, "- Write `--commit-subject` following this repository guidance", guidance)
		return
	}
	builder.WriteString("- " + guidance + "\n")
}

func appendPublicationContext(builder *strings.Builder, content *work.PublicationContent, locked bool) {
	builder.WriteString("\nWorkflow publication content:\n")
	if content == nil {
		builder.WriteString("- Not initialized: first handoff must supply the cumulative PR description.\n")
		return
	}
	appendPromptLine(builder, "- Read-only after operator proceed", fmt.Sprint(locked))
	appendPromptLine(builder, "- Publication commit subject", content.CommitSubject)
	appendPromptBlock(builder, "- Publication commit body", content.CommitBody)
	appendPromptBlock(builder, "- PR description", content.PRDescription)
}
