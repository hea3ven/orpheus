package agent

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hea3ven/orpheus/internal/work"
)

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

func appendConflictResolutionTargetContext(builder *strings.Builder, ctx ConflictResolutionContext) {
	builder.WriteString("\nExecution target:\n")
	appendPromptLine(builder, "- Work Directory", ctx.Target.Path)
	appendPromptLine(builder, "- Current branch", ctx.Target.Branch)
	appendPromptLine(builder, "- Current directory", ctx.Target.CurrentDirectory)
}

func appendConflictResolutionGuidance(builder *strings.Builder, ctx ConflictResolutionContext) {
	builder.WriteString("\nConflict resolution objective:\n")
	builder.WriteString("- Understand the intent of both branches and resolve the merge conflicts from syncing the recorded integration destination into this task branch in a way that preserves that intent.\n")
	builder.WriteString("- Leave the repository in a working state. You may modify any files necessary to reconcile the changes from both branches, including files that Git merged without conflicts.\n")
	builder.WriteString("- Do not implement unrelated changes, perform unrelated refactoring, or address unrelated review feedback.\n")
	builder.WriteString("- Stage all changes needed to complete the resolution and leave the merge in progress.\n")
	if len(ctx.ConflictFiles) == 0 {
		builder.WriteString("- Initial conflicted files: inspect `git status --short` in the execution target.\n")
		return
	}
	builder.WriteString("- Initial conflicted files (context only; not a restriction on which files you may modify; quoted, with escapes for control characters):\n")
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
		builder.WriteString("- Leave the merge in progress after staging all changes needed to complete the resolution; Orpheus sync will commit and push after you exit.\n")
	} else {
		builder.WriteString("- Leave the merge in progress after staging all changes needed to complete the resolution; Orpheus will commit the local sync after you exit. Destination delivery continues automatically; the task branch is not pushed.\n")
	}
	builder.WriteString("- If the conflicts cannot be resolved safely, exit nonzero and explain the blocker in the visible terminal/session output.\n")
}

func appendPublicationContext(builder *strings.Builder, content *work.PublicationContent, locked bool) {
	builder.WriteString("\nWorkflow publication content:\n")
	if content == nil {
		builder.WriteString("- Not initialized: first handoff must supply the cumulative PR description.\n")
		return
	}
	appendPromptLine(builder, "- Read-only after publication starts", fmt.Sprint(locked))
	appendPromptLine(builder, "- Publication commit subject", content.CommitSubject)
	appendPromptBlock(builder, "- Publication commit body", content.CommitBody)
	appendPromptBlock(builder, "- PR description", content.PRDescription)
}
