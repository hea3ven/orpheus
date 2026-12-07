package agent

import (
	"fmt"
	"os"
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
	fmt.Fprintf(&builder, "- **Purpose:** review\n- **Workflow:** %d\n- **Review attempt:** %d\n- **Step occurrence:** %d (%s)\n", workflow, review.Attempt, step, contextCode(review.Step))

	builder.WriteString("\n## Read before reviewing\n\n")
	fmt.Fprintf(&builder, "~~~sh\norpheus task show review %s %d --workflow %d --json\n~~~\n", taskID, review.Attempt, workflow)
	builder.WriteString("\nThis read is required. Use its captured requirements and compare the recorded full-task baseline to the reviewed output (`git diff <baseline> <reviewed-output>`). Any repair delta is additional context, not a substitute. Do not review a moving HEAD or uncommitted changes. If the read fails, stop with an operational failure; do not guess the scope.\n")

	if review.OriginalCompletion != nil {
		appendReviewCompletionBlock(&builder, "Original completion", *review.OriginalCompletion)
		appendReviewCompletionBlock(&builder, "Latest fix completion", review.Completion)
	} else {
		appendReviewCompletionBlock(&builder, "Latest completion", review.Completion)
	}
	appendReviewContract(&builder, strings.TrimSpace(os.Getenv("ORPHEUS_REVIEW_EVAL_EXHAUSTIVE")) == "1")
	appendReviewReads(&builder, taskID, workflow)
	return builder.String()
}

func appendReviewContract(builder *strings.Builder, exhaustive bool) {
	builder.WriteString("\n## Review contract\n\n")
	builder.WriteString("- Strictly read-only: do not edit files, stage changes, commit, run write-mode formatters, or otherwise mutate the candidate worktree.\n")
	builder.WriteString("- Preserve your configured reviewer focus and supplemental instructions. Cover the complete change set within that focus, even if you find a defect early.\n")
	if exhaustive {
		builder.WriteString("- Exhaustive procedure: inventory the changed surface and acceptance criteria in scope; inspect relevant changes, tests, callers, error paths, and cross-cutting effects. Collect candidates privately, then sweep the inventory for omissions and duplicates. Do not report before both inspection and the final sweep are complete.\n")
	}
	builder.WriteString("- Before reporting, read `orpheus agent review add --help`. Use one call per distinct finding. Use file flags for generated Markdown, keep report files outside the candidate worktree, and check each call succeeded before retrying or exiting.\n")
	builder.WriteString("- Exit 0 after a completed review, including when you report blocking findings; exit nonzero only for an operational review failure. Do not run `orpheus agent done`, advance the workflow, or publish; advancement and publication belong to the operator.\n")
}

func appendReviewReads(builder *strings.Builder, taskID string, workflow int) {
	builder.WriteString("\n## Supporting reads (only when relevant)\n\n")
	fmt.Fprintf(builder, "- Prior decisions and authoritative finding numbers: `orpheus task show review %s --workflow %d --json`. Do not repeat unchanged accepted dispositions; report newly applicable defects or materially changed circumstances.\n", taskID, workflow)
	fmt.Fprintf(builder, "- For finding details or disposition reasons: `orpheus task show review %s <attempt> <finding-number> --workflow %d --json`. Audit-only reports have no authoritative finding number; read their step with `orpheus task show review %s <attempt> --step <step-id> --workflow %d --json`. Use the referenced workflow number for archived attempts after a reset.\n", taskID, workflow, taskID, workflow)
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
