// Package tasksource shares diagnostics between the task-source adapters.
package tasksource

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/hea3ven/orpheus/internal/task"
)

// Mutations reports individual confirmed writes, not the outcome of a larger
// operation that may still fail during setup, readback or receipt recording.
type Mutations struct {
	Logger            *slog.Logger
	Component, RepoID string
}

func (m Mutations) log(ctx context.Context, item task.Task, operation, message string, details ...slog.Attr) {
	if m.Logger == nil {
		return
	}
	attrs := []slog.Attr{
		slog.String("component", m.Component), slog.String("operation", operation),
		slog.String("repo_id", m.RepoID), slog.String("task_id", item.ID),
	}
	if item.IssueType != task.IssueTypeUnknown {
		attrs = append(attrs, slog.String("issue_type", string(item.IssueType)))
	}
	m.Logger.LogAttrs(ctx, slog.LevelInfo, message, append(attrs, details...)...)
}

func (m Mutations) Created(ctx context.Context, item task.Task, parent string, dependencies []string) {
	attrs := []slog.Attr{slog.String("status", string(item.Status))}
	if parent != "" {
		attrs = append(attrs, slog.String("parent_id", parent))
	}
	if len(dependencies) > 0 {
		attrs = append(attrs, slog.String("dependency_ids", strings.Join(dependencies, ",")))
	}
	m.log(ctx, item, "create", "task source item created", attrs...)
}

func (m Mutations) Status(ctx context.Context, before task.Task, status task.Status) {
	if before.Status == status {
		return
	}
	attrs := []slog.Attr{slog.String("status", string(status))}
	if before.Status != task.StatusUnknown {
		attrs = append(attrs, slog.String("previous_status", string(before.Status)))
	}
	m.log(ctx, before, "change_status", "task source status changed", attrs...)
}

func (m Mutations) Content(ctx context.Context, before task.Task, opts task.UpdateOptions) {
	var fields []string
	for _, field := range []struct {
		name, previous string
		value          *string
	}{
		{"title", before.Title, opts.Title},
		{"description", before.Description, opts.Description},
		{"design", before.Design, opts.Design},
		{"acceptance_criteria", before.AcceptanceCriteria, opts.AcceptanceCriteria},
		{"external_ref", before.ExternalRef, opts.ExternalRef},
	} {
		if field.value != nil && *field.value != field.previous {
			fields = append(fields, field.name)
		}
	}
	if opts.Priority != nil && *opts.Priority != before.Priority {
		fields = append(fields, "priority")
	}
	if len(fields) > 0 {
		m.log(ctx, before, "edit", "task source item edited", slog.String("fields", strings.Join(fields, ",")))
	}
}

func (m Mutations) Parent(ctx context.Context, before task.Task, parent *string) {
	if parent != nil && before.Relations.ParentID != *parent {
		m.log(ctx, before, "change_parent", "task source parent changed",
			slog.String("previous_parent_id", before.Relations.ParentID), slog.String("parent_id", *parent))
	}
}

func (m Mutations) Dependency(ctx context.Context, item task.Task, id string, added bool) {
	if added {
		m.log(ctx, item, "add_dependency", "blocking dependency added", slog.String("dependency_id", id))
	} else {
		m.log(ctx, item, "remove_dependency", "blocking dependency removed", slog.String("dependency_id", id))
	}
}

// CrossRepositoryDependencies reports just the edges changed by a metadata write.
func (m Mutations) CrossRepositoryDependencies(ctx context.Context, before task.Task, opts task.UpdateOptions) {
	ids, err := task.CrossRepositoryBlocks(before.Metadata)
	if err != nil {
		return
	}
	for _, id := range opts.CrossRepositoryBlockingIDs {
		if !slices.Contains(ids, id) {
			m.Dependency(ctx, before, id, true)
		}
	}
	for _, id := range opts.RemoveBlockingIDs {
		if slices.Contains(ids, id) {
			m.Dependency(ctx, before, id, false)
		}
	}
}

func (m Mutations) Dispatch(ctx context.Context, item task.Task, before task.OrpheusMetadata, branch, worktree string) {
	var attrs []slog.Attr
	if before.Branch != branch {
		attrs = append(attrs, slog.String("branch", branch))
	}
	if before.Worktree != worktree {
		attrs = append(attrs, slog.String("worktree", worktree))
	}
	if len(attrs) > 0 {
		m.log(ctx, item, "update_metadata", "task checkout metadata changed", attrs...)
	}
}

func (m Mutations) PullRequest(ctx context.Context, item task.Task) {
	m.log(ctx, item, "update_metadata", "task pull request metadata changed", slog.String("fields", "pr_url"))
}
