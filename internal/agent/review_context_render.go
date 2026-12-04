package agent

import (
	"fmt"
	"os"
	"strings"

	"github.com/hea3ven/orpheus/internal/taskstate"
)

// RenderReviewContext renders backend-neutral instructions for the active review agent.
func RenderReviewContext(ctx ReviewContext) string {
	exhaustive := exhaustiveReviewContextEnabled()
	if ctx.Progressive {
		return renderProgressiveReviewContext(ctx, exhaustive)
	}

	var builder strings.Builder

	builder.WriteString("# Orpheus Review Agent Context\n\n")
	appendReviewTaskContext(&builder, ctx)
	appendRepositoryContext(&builder, ctx.Repository)
	appendReviewTargetContext(&builder, ctx)
	appendCommittedReviewScope(&builder, ctx.Review)
	appendReviewCompletionContext(&builder, ctx.Review, "")
	appendPublicationContext(&builder, ctx.Publication, ctx.PublicationLocked)
	appendPriorReviewFindings(&builder, ctx.Task.ID, ctx.Review.Address.Workflow+1, ctx.Review.PriorFindings)
	if exhaustive {
		appendExhaustiveReviewContract(&builder)
	} else {
		appendLegacyReviewContract(&builder)
	}

	return builder.String()
}

func appendReviewTaskContext(builder *strings.Builder, ctx ReviewContext) {
	builder.WriteString("Task:\n")
	appendPromptLine(builder, "- ID", ctx.Task.ID)
	appendPromptLine(builder, "- Title", ctx.Task.Title)
	appendPromptLine(builder, "- External reference", ctx.Task.ExternalRef)
	appendPromptBlock(builder, "- Description", ctx.Task.Description)
	appendPromptBlock(builder, "- Acceptance criteria", ctx.Task.AcceptanceCriteria)
}

func appendReviewTargetContext(builder *strings.Builder, ctx ReviewContext) {
	builder.WriteString("\nReview target:\n")
	appendPromptLine(builder, "- Work Directory", ctx.Target.Path)
	appendPromptLine(builder, "- Current branch", ctx.Target.Branch)
	appendPromptLine(builder, "- Task baseline", ctx.Target.BaselineCommit)
	appendPromptLine(builder, "- Current directory", ctx.Target.CurrentDirectory)
	appendPromptLine(builder, "- Review attempt", fmt.Sprintf("%d", ctx.Review.Attempt))
	appendPromptLine(builder, "- Review step", ctx.Review.Step)
	if strings.TrimSpace(ctx.Review.EnvStep) != "" && ctx.Review.EnvStep != ctx.Review.Step {
		appendPromptLine(builder, "- Informational env review step", ctx.Review.EnvStep)
	}
}

func appendReviewCompletionContext(builder *strings.Builder, review ContextReview, headingPrefix string) {
	if review.OriginalCompletion != nil && review.LatestFixCompletion != nil {
		appendReviewCompletionBlock(builder, headingPrefix+"Original completion", *review.OriginalCompletion)
		appendReviewCompletionBlock(builder, headingPrefix+"Latest fix completion", *review.LatestFixCompletion)
		return
	}
	appendReviewCompletionBlock(builder, headingPrefix+"Latest completion", review.Completion)
}

func appendPriorReviewFindings(builder *strings.Builder, taskID string, workflow int, findings []ContextPriorReviewFinding) {
	if len(findings) == 0 {
		return
	}

	builder.WriteString("\nPrior authoritative findings:\n")
	for _, finding := range findings {
		step := compactReviewText(finding.Step)
		if step == "" {
			step = "(unspecified)"
		}
		fmt.Fprintf(
			builder,
			"- `%d/%d` · %s · %s · %s · %s\n",
			finding.Attempt,
			finding.Number,
			step,
			compactReviewText(string(finding.Type)),
			compactReviewText(finding.Disposition),
			compactReviewText(finding.Title),
		)
	}
	fmt.Fprintf(builder, "Inspect a finding with `orpheus task show review %s <review-attempt> <finding-number> --workflow %d`; for example, `orpheus task show review %s %d %d --workflow %d`.\n", contextShellArg(taskID), workflow, contextShellArg(taskID), findings[0].Attempt, findings[0].Number, workflow)
	builder.WriteString("Prior decisions are context, not a prohibition: do not repeat an unchanged accepted disposition, but report a defect if it is newly applicable or its material circumstances changed.\n")
}

func appendReviewCompletionBlock(builder *strings.Builder, label string, completion taskstate.Completion) {
	builder.WriteString("\n")
	builder.WriteString(label)
	builder.WriteString(":\n")
	appendPromptLine(builder, "- Local commit subject", completion.CommitSubject)
	appendPromptBlock(builder, "- Local commit body", completion.CommitBody)
	appendPromptBlock(builder, "- Technical explanation", completion.TechnicalExplanation)
	if strings.TrimSpace(completion.Commit) != "" {
		appendPromptLine(builder, "- Commit", completion.Commit)
	}
}

func exhaustiveReviewContextEnabled() bool {
	return strings.TrimSpace(os.Getenv(envExhaustiveReviewContext)) == "1"
}

func appendLegacyReviewContract(builder *strings.Builder) {
	builder.WriteString("\nReview contract:\n")
	builder.WriteString("- You are reviewing the committed task changes in the scope above.\n")
	builder.WriteString("- Use Git commands such as `git status --short`, `git diff`, and `git log` as needed.\n")
	builder.WriteString("- Review the complete change set before exiting, even if you find an issue early.\n")
	builder.WriteString("- Do not stop after the first issue; continue reviewing for additional distinct findings.\n")
	builder.WriteString("- This is a strict read-only review step. Do not edit files, stage changes, commit, run formatters that write files, or otherwise mutate the worktree.\n")
	builder.WriteString("- Record each distinct finding with its own `orpheus agent review add` call; there is no `orpheus agent review done` command.\n")
	builder.WriteString("- When multiple findings exist, run `orpheus agent review add` multiple times, once per finding.\n")
	builder.WriteString("- Exit 0 after recording all findings. Exit non-zero only for an operational review failure.\n")

	appendReviewFindingInstructions(builder)
}

func appendExhaustiveReviewContract(builder *strings.Builder) {
	builder.WriteString("\nReview contract:\n")
	builder.WriteString("- You are reviewing the committed task changes in the scope above.\n")
	builder.WriteString("- This is a strict read-only review step. Do not edit files, stage changes, commit, run formatters that write files, or otherwise mutate the worktree.\n")
	builder.WriteString("- Exhaustive coverage is required within your assigned reviewer scope. Preserve any profile or supplemental review focus; for example, architecture reviewers must review the full relevant architectural change set without broadening into general code review.\n")
	builder.WriteString("- Follow this staged procedure before exiting:\n")
	builder.WriteString("  1. Inventory the complete changed surface and the task acceptance criteria in scope.\n")
	builder.WriteString("  2. Inspect the relevant changes, tests, callers, error paths, and cross-cutting effects for that scope.\n")
	builder.WriteString("  3. Accumulate candidate findings privately. Do not call `orpheus agent review add` during this initial inspection.\n")
	builder.WriteString("  4. Perform a final coverage sweep against the inventory to look for missed files, missed criteria, and duplicate or overlapping findings.\n")
	builder.WriteString("  5. Only after the initial inspection and final coverage sweep are complete, record findings with `orpheus agent review add`.\n")
	builder.WriteString("- Calling `orpheus agent review add` before completing the initial inspection and final coverage sweep is prohibited.\n")
	builder.WriteString("- Record every collected distinct finding before exit, with a separate `orpheus agent review add` call for each finding.\n")
	builder.WriteString("- Exit 0 after recording all findings. Exit non-zero only for an operational review failure.\n")

	appendReviewFindingInstructions(builder)
}

func appendCommittedReviewScope(builder *strings.Builder, review ContextReview) {
	builder.WriteString("\nCommitted review scope:\n")
	scope := review.Scope
	appendPromptLine(builder, "- Full-task baseline", scope.Baseline.Commit)
	appendPromptLine(builder, "- Reviewed output", scope.Revision.Commit)
	appendPromptLine(builder, "- Reviewed tree", scope.Revision.Tree)
	if scope.DeltaFrom != nil {
		appendPromptLine(builder, "- Repair-delta input", scope.DeltaFrom.Commit)
		appendPromptLine(builder, "- Repair-delta output", scope.Revision.Commit)
	}
	appendPromptBlock(builder, "- Captured task requirements", scope.Requirements)
	if destination := scope.Destination; destination.Remote != "" {
		appendPromptLine(builder, "- Automated review destination", destination.Remote+"/"+destination.Branch+" at "+destination.Commit)
	}
	builder.WriteString("Review the complete task from the full-task baseline to the reviewed output; use the repair delta as additional context, not a replacement for full-task coverage. Do not review a moving HEAD or uncommitted changes.\n")
}
