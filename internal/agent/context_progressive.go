package agent

import (
	"fmt"
	"strings"
)

func renderProgressiveContext(ctx ActiveContext, opts ActiveContextRenderOptions) string {
	var builder strings.Builder
	builder.WriteString("# Orpheus agent context\n\n")
	fmt.Fprintf(&builder, "- **Task:** %s | %s\n- **Repository:** %s\n", contextCode(ctx.Task.ID), compactContextText(ctx.Task.Title), contextCode(ctx.Repository.Name))
	purpose := "implementation"
	if ctx.FollowUp != nil {
		purpose = "repair (implementation continuation)"
	}
	fmt.Fprintf(&builder, "- **Purpose:** %s\n- **Workflow:** %d\n- **Implementation attempt:** %d\n", purpose, ctx.Run.Address.Workflow+1, ctx.Run.Attempt)
	if opts.InteractionMode != AgentInteractionModeUnspecified {
		fmt.Fprintf(&builder, "- **Interaction:** %s\n", opts.InteractionMode)
	}
	handoff := "not recorded"
	if ctx.Run.Completion != nil {
		handoff = "recorded"
	}
	fmt.Fprintf(&builder, "- **Handoff for this attempt:** %s\n", handoff)
	appendProgressivePublicationState(&builder, ctx)
	builder.WriteString("\n## Read before work\n\n")
	fmt.Fprintf(&builder, "~~~sh\norpheus task show %s --json\n~~~\n", contextShellArg(ctx.Task.ID))
	builder.WriteString("\nRead the description, design, and acceptance criteria. Follow relationship references when parent or prerequisite context is relevant.\n")
	if ctx.FollowUp != nil {
		appendProgressiveRepair(&builder, ctx)
	}
	appendProgressiveExecution(&builder, ctx.Target.Kind, opts.InteractionMode)
	appendProgressiveHandoff(&builder, ctx)
	return builder.String()
}

func appendProgressivePublicationState(builder *strings.Builder, ctx ActiveContext) {
	switch {
	case ctx.Publication == nil:
		builder.WriteString("- **Publication content:** not initialized\n")
	case ctx.PublicationLocked:
		builder.WriteString("- **Publication content:** initialized and locked (read-only)\n")
	default:
		builder.WriteString("- **Publication content:** initialized and editable until operator proceed\n")
	}
}

func appendProgressiveExecution(builder *strings.Builder, target ExecutionTarget, mode AgentInteractionMode) {
	builder.WriteString("\n## Execution contract\n\n")
	builder.WriteString("- Work in the checkout and branch where Orpheus launched you.\n")
	builder.WriteString("- Leave changes uncommitted; Orpheus owns commit creation. The operator controls review and publication; do not run `orpheus task run` or publish the task yourself.\n")
	if target == ExecutionTargetMain {
		builder.WriteString("- This recorded default-branch context needs operator repair before publication; new work must start on a task branch.\n")
	}
	switch mode {
	case AgentInteractionModeInteractive:
		appendInteractiveAgentGuidance(builder)
	case AgentInteractionModeNonInteractive:
		appendNonInteractiveAgentGuidance(builder)
	}
}

func appendProgressiveHandoff(builder *strings.Builder, ctx ActiveContext) {
	builder.WriteString("\n## Finish this attempt\n\nBefore reporting, read:\n\n~~~sh\n")
	if strings.HasPrefix(ctx.Repository.Name, "-") {
		fmt.Fprintf(builder, "orpheus repo config get --json -- %s summary-guidance\n", contextShellArg(ctx.Repository.Name))
	} else {
		fmt.Fprintf(builder, "orpheus repo config get %s summary-guidance --json\n", contextShellArg(ctx.Repository.Name))
	}
	builder.WriteString("orpheus agent done --help\n~~~\n\n")
	if ctx.Run.Completion == nil {
		builder.WriteString("- Complete the work and required checks, record exactly one successful `orpheus agent done` handoff for this attempt, and exit successfully.\n")
	} else {
		builder.WriteString("- This attempt already recorded its handoff. Do not submit another one; finish the session successfully.\n")
	}
	builder.WriteString("- An earlier effort's handoff does not satisfy this attempt, even in a resumed session.\n")
	builder.WriteString("- Write reporting files in a private temporary directory outside the checkout. Use the file flags and verify success; if ambiguous, inspect recorded state before retrying.\n")
	if ctx.Publication == nil {
		builder.WriteString("- The first handoff also requires the cumulative PR description (`--pr-description-file`).\n")
		return
	}
	if ctx.PublicationLocked {
		builder.WriteString("- Do not supply publication fields; they are locked.\n")
	} else {
		builder.WriteString("- Omit publication fields unless deliberately updating the cumulative content.\n")
	}
	fmt.Fprintf(builder, "\nIf you need the current publication text, read:\n\n~~~sh\norpheus task show workflow %s --json\n~~~\n", contextShellArg(ctx.Task.ID))
}

func appendProgressiveRepair(builder *strings.Builder, ctx ActiveContext) {
	builder.WriteString("\n## Repair assignment\n\n")
	builder.WriteString("Continue the existing work; do not reimplement the original task. Fix every assigned required finding. Optional work is best-effort: only address it when applicable, task-scoped, and safe.\n")
	workflow := ctx.Run.Address.Workflow + 1
	appendProgressiveFindings(builder, "Required", ctx.FollowUp.RequiredFindings, ctx.Task.ID, workflow)
	appendProgressiveFindings(builder, "Optional", ctx.FollowUp.AdvisoryFindings, ctx.Task.ID, workflow)
	builder.WriteString("\nRead the required details before editing. A failed required read is a blocker; do not guess the assignment.\n")
}

func appendProgressiveFindings(builder *strings.Builder, label string, findings []ContextReviewFinding, taskID string, workflow int) {
	for _, finding := range findings {
		title := compactContextText(finding.Title)
		fmt.Fprintf(builder, "\n- **%s, workflow %d, review attempt %d, %s:** %s\n", label, workflow, finding.ReviewAttempt, progressiveFindingLabel(finding), title)
		selector := ""
		if finding.Number > 0 {
			selector = fmt.Sprint(finding.Number)
		} else if finding.Step > 0 {
			selector = fmt.Sprintf("--step %d", finding.Step)
		}
		if selector != "" {
			fmt.Fprintf(builder, "\n  ~~~sh\n  orpheus task show review %s %d %s --workflow %d --json\n  ~~~\n", contextShellArg(taskID), finding.ReviewAttempt, selector, workflow)
		}
		if finding.Number == 0 && !finding.ExactStepRead {
			appendPromptBlock(builder, "  Description", finding.Description)
			appendPromptBlock(builder, "  Suggested action", finding.SuggestedAction)
		}
	}
}

func progressiveFindingLabel(finding ContextReviewFinding) string {
	if finding.Number > 0 {
		return fmt.Sprintf("finding %d", finding.Number)
	}
	if finding.Step > 0 {
		return fmt.Sprintf("step %d audit report", finding.Step)
	}
	return "retained report"
}

func compactContextText(value string) string { return strings.Join(strings.Fields(value), " ") }

func contextCode(value string) string {
	value = compactContextText(value)
	fence := "`"
	for strings.Contains(value, fence) {
		fence += "`"
	}
	if len(fence) > 1 {
		value = " " + value + " "
	}
	return fence + value + fence
}

func contextShellArg(value string) string {
	if value != "" && strings.Trim(value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.") == "" {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
