package agent

import (
	"fmt"
	"strings"

	"github.com/hea3ven/orpheus/internal/taskstate"
)

// RenderReviewContext renders backend-neutral instructions for the active review agent.
func RenderReviewContext(ctx ReviewContext) string {
	var builder strings.Builder
	review := ctx.Review
	workflow := review.Address.Workflow + 1
	// The active review resolver requires an owned, recorded step occurrence.
	step := *review.Address.Step + 1
	taskID := contextShellArg(ctx.Task.ID)
	builder.WriteString("# Orpheus Review Agent Context\n\n")
	fmt.Fprintf(&builder, "- **Task:** %s | %s\n- **Repository:** %s", contextCode(ctx.Task.ID), compactContextText(ctx.Task.Title), contextCode(ctx.Repository.Name))
	if ctx.Repository.Name != ctx.Repository.ID {
		fmt.Fprintf(&builder, " (%s)", contextCode(ctx.Repository.ID))
	}
	builder.WriteString("\n")
	fmt.Fprintf(&builder, "- **Purpose:** review\n- **Workflow:** %d\n- **Review attempt:** %d\n- **Step occurrence:** %d (%s)\n- **Interaction:** non-interactive\n", workflow, review.Attempt, step, contextCode(review.Step))

	builder.WriteString("\n## Read before reviewing\n\n")
	fmt.Fprintf(&builder, "~~~sh\norpheus task show review %s %d --workflow %d --json\n~~~\n", taskID, review.Attempt, workflow)
	builder.WriteString("\nThis read is required. ")
	appendReviewComparison(&builder, review.Incremental)
	builder.WriteString(" Do not review a moving HEAD or uncommitted changes. If the read fails, stop with an operational failure; do not guess the scope.\n")

	if review.OriginalCompletion != nil {
		appendReviewCompletionBlock(&builder, "Original completion", *review.OriginalCompletion)
		appendReviewCompletionBlock(&builder, "Latest fix completion", review.Completion)
	} else {
		appendReviewCompletionBlock(&builder, "Latest completion", review.Completion)
	}
	appendReviewContract(&builder, review.Incremental != nil)
	appendReviewReads(&builder, taskID, workflow)
	return builder.String()
}

func appendReviewComparison(builder *strings.Builder, comparison *ReviewComparison) {
	if comparison == nil {
		builder.WriteString("Use its captured requirements and compare the recorded full-task baseline to the reviewed output (`git diff <baseline> <reviewed-output>`). Any repair delta is additional context, not a substitute.")
		return
	}
	builder.WriteString("Use its captured requirements. ")
	if comparison.Previous == comparison.Current {
		fmt.Fprintf(builder, "The reviewed revision is unchanged since your last completed review (%s). Revisit outstanding findings and follow-up responses even though the incremental diff is empty.", contextCode(comparison.Current))
	} else {
		fmt.Fprintf(builder, "Focus on changes from your last reviewed revision to the current reviewed revision (`git diff %s %s`).", comparison.Previous, comparison.Current)
	}
	fmt.Fprintf(builder, " You may inspect the full change set from the original task baseline (`git diff %s %s`) and report findings outside the incremental diff.", comparison.Baseline, comparison.Current)
}

func appendReviewContract(builder *strings.Builder, incremental bool) {
	builder.WriteString("\n## Review contract\n\n")
	builder.WriteString("- Strictly read-only: do not edit files, stage changes, commit, run write-mode formatters, or otherwise mutate the candidate worktree.\n")
	builder.WriteString("- Preserve your configured reviewer focus and supplemental instructions.")
	if incremental {
		builder.WriteString(" Continue reviewing within that focus")
	} else {
		builder.WriteString(" Cover the complete change set within that focus")
	}
	builder.WriteString(", even if you find a defect early.\n")
	builder.WriteString("- Use `orpheus agent thread --help` to open or reply to a thread. When revisiting previous findings, consider resolving threads that have been addressed. Only your configured step may resolve or reopen threads it started. Keep `--body-file` outside the checkout.\n")
	builder.WriteString("- Finish with `orpheus agent review verdict approve` or `orpheus agent review verdict send-back`. The first verdict is final and required even when there are no threads. Do not run `orpheus agent done` or publish.\n")
}

func appendReviewReads(builder *strings.Builder, taskID string, workflow int) {
	builder.WriteString("\n## Supporting reads (only when relevant)\n\n")
	appendThreadReads(builder, taskID, workflow)
	fmt.Fprintf(builder, "- For supporting current task facts or relationships, read `orpheus task show %s --json`. Current task text is not part of an older captured scope.\n", taskID)
}

func appendReviewCompletionBlock(builder *strings.Builder, label string, completion taskstate.Completion) {
	builder.WriteString("\n## ")
	builder.WriteString(label)
	builder.WriteString(":\n")
	appendPromptLine(builder, "- Local commit subject", completion.CommitSubject)
	appendPromptBlock(builder, "- Local commit body", completion.CommitBody)
	appendPromptBlock(builder, "- Technical explanation", completion.TechnicalExplanation)
	if strings.TrimSpace(completion.Commit) != "" {
		appendPromptLine(builder, "- Commit", completion.Commit)
	}
}
