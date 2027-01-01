package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/status"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/spf13/cobra"
)

func newTaskShowCommand(opts *rootOptions) *cobra.Command {
	var jsonOutput, history bool
	cmd := &cobra.Command{
		Use:   "show <task-id>",
		Short: "Show task requirements, relationships, and recorded work",
		Long: "Inspect a task or epic, including closed and cancelled items. " +
			"Use --history to include retained events, task show review for review outcomes and steps, or task show thread for conversations.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			return runTaskShow(command, opts, args[0], jsonOutput, history)
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "write task details as JSON")
	cmd.Flags().BoolVar(&history, "history", false, "include retained task history in chronological order")
	cmd.AddCommand(newTaskShowReviewCommand(opts), newTaskShowWorkflowCommand(opts), newTaskShowThreadCommand(opts))
	return cmd
}

func runTaskShow(command *cobra.Command, opts *rootOptions, taskID string, jsonOutput, history bool) error {
	deps, err := opts.invocation(command)
	if err != nil {
		return err
	}
	taskCtx, err := loadTaskContextFromInvocation(deps)
	if err != nil {
		return err
	}
	resolved, err := task.ResolveTaskSource(taskCtx.Sources, taskID)
	if err != nil {
		return err
	}
	item, err := readTaskForShow(command, deps, resolved)
	if err != nil {
		return err
	}
	aggregator, err := taskCtx.aggregator(deps)
	if err != nil {
		return err
	}
	candidate := task.RepoTask{Repository: resolved.Source.Repository, Task: item}
	snapshot := aggregator.SnapshotForTask(command.Context(), candidate)
	if err := checkTaskShowSnapshot(command, snapshot); err != nil {
		return err
	}
	state, err := loadTaskShowState(command.Context(), deps, "task show", candidate.Repository.ID, item)
	if err != nil {
		return err
	}
	local, _, err := projectLocalTaskState(deps.paths, candidate.Repository, item, state)
	if err != nil {
		return fmt.Errorf("task show %s: project local task-state: %w", item.ID, err)
	}
	row, err := projectTaskShowRow(deps.paths, candidate, snapshot, local)
	if err != nil {
		return err
	}
	record := taskViewJSONTaskFor(row)
	record.Work, record.PullRequest, record.NextAction = taskShowWorkFacts(item, state, local.Workflow)
	if history {
		record.History = taskShowHistory(state)
	}
	if jsonOutput {
		return json.NewEncoder(command.OutOrStdout()).Encode(record)
	}
	children, err := taskShowChildren(command, deps, taskCtx, aggregator, row.Entry.Task, snapshot.Repositories[0])
	if err != nil {
		return err
	}
	return renderTaskDetails(command.OutOrStdout(), record, taskShowStatusDetail(row.Entry), children, local.Workflow != nil && local.Workflow.ResetPending)
}

func readTaskForShow(command *cobra.Command, deps *invocationDependencies, resolved task.ResolvedTaskSource) (task.Task, error) {
	item, err := queryResolvedTask(command, deps, "task show", resolved)
	if err == nil && !item.Relations.Complete {
		return task.Task{}, fmt.Errorf("task show %s: task source returned incomplete relationships", item.ID)
	}
	return item, err
}

func checkTaskShowSnapshot(command *cobra.Command, snapshot task.SnapshotResult) error {
	if !snapshot.HasFailures() {
		return nil
	}
	writeRepoFailures(command.ErrOrStderr(), "task show", snapshot.Failures)
	return partialRepoFailureError{operation: "task show", failures: snapshot.Failures}
}

func loadTaskShowState(ctx context.Context, deps *invocationDependencies, operation, repoID string, item task.Task) (taskstate.TaskState, error) {
	taskID := item.ID
	state, err := deps.taskStateStore.LoadForInspection(repoID, taskID, item.Status.Terminal())
	if err != nil {
		return taskstate.TaskState{}, fmt.Errorf("%s %s: load local task-state for repo %s: %w", operation, taskID, repoID, err)
	}
	if deps.logger.Enabled(ctx, slog.LevelInfo) {
		path, _ := deps.taskStateStore.Workflows.Path(repoID, taskID)
		// Missing workflow documents load at version zero.
		deps.logger.InfoContext(ctx, "Local task state consulted",
			slog.String("component", "task_state"),
			slog.String("operation", "load"),
			slog.String("repo_id", repoID),
			slog.String("task_id", taskID),
			slog.String("path", path),
			slog.Bool("found", state.Version != 0),
		)
	}
	return state, nil
}

func projectTaskShowRow(paths state.Paths, candidate task.RepoTask, snapshot task.SnapshotResult, local status.LocalTaskState) (statusDisplayRow, error) {
	states := status.LocalTaskStateIndex{}
	if status.LocalTaskStateCandidates(snapshot.Repositories[0])[candidate.Task.ID] {
		states[status.RunStateKey(candidate.Repository.ID, candidate.Task.ID)] = local
	}
	for _, group := range status.ProjectWithLocalTaskStates(paths, snapshot, states).Groups {
		for _, entry := range group.Entries {
			if entry.Task.ID == candidate.Task.ID && entry.Repository.ID == candidate.Repository.ID {
				return statusDisplayRow{GroupID: group.ID, Entry: entry}, nil
			}
		}
	}
	return statusDisplayRow{}, fmt.Errorf("task show %s: task missing from status projection", candidate.Task.ID)
}

func taskShowStatusDetail(entry status.Entry) string {
	switch entry.SemanticDetail.Kind {
	case status.DetailNone, status.DetailClosed:
		return ""
	case status.DetailParentMissing:
		return fmt.Sprintf("immediate parent epic %s could not be found", entry.SemanticDetail.ID)
	case status.DetailParentNotEpic:
		return fmt.Sprintf("immediate parent %s must be an epic", entry.SemanticDetail.ID)
	case status.DetailParentNotReady:
		return fmt.Sprintf("immediate parent epic %s must be active before this task can start", entry.SemanticDetail.ID)
	case status.DetailUnknownTaskStatus:
		return "inspect task and workflow state before continuing"
	default:
		return entry.Detail
	}
}

type taskShowChild struct {
	ID, Status, Type, Title string
	hasLocalState           bool
}

func taskShowChildren(command *cobra.Command, deps *invocationDependencies, taskCtx taskContext, aggregator task.Aggregator, parent task.Task, snapshot task.RepositorySnapshot) ([]taskShowChild, error) {
	if parent.IssueType != task.IssueTypeEpic {
		return nil, nil
	}
	members := make(map[string]task.Task)
	for _, items := range [][]task.Task{snapshot.Tasks, snapshot.RelationshipTasks} {
		for _, item := range items {
			if item.Relations.ParentID == parent.ID && item.ID != parent.ID {
				members[item.ID] = item
			}
		}
	}
	ids := sortedTaskRelationshipIDs(parent.Relations.ChildIDs)
	children := make([]taskShowChild, 0, len(ids))
	projectedCount := 0
	for _, id := range ids {
		item, ok := members[id]
		if !ok {
			children = append(children, taskShowChild{ID: id})
			continue
		}
		child, err := projectTaskShowChild(command, deps, taskCtx, aggregator, item)
		if err != nil {
			return nil, fmt.Errorf("inspect child %s of %s: %w", id, parent.ID, err)
		}
		children = append(children, child)
		if child.hasLocalState {
			projectedCount++
		}
	}
	if len(children) > 0 {
		deps.logger.InfoContext(command.Context(), "Local task state used in epic child statuses",
			slog.String("component", "task_state"),
			slog.String("operation", "summary"),
			slog.String("task_id", parent.ID),
			slog.Int("projected_count", projectedCount),
		)
	}
	return children, nil
}

func projectTaskShowChild(command *cobra.Command, deps *invocationDependencies, taskCtx taskContext, aggregator task.Aggregator, item task.Task) (taskShowChild, error) {
	resolved, err := task.ResolveTaskSource(taskCtx.Sources, item.ID)
	if err != nil {
		return taskShowChild{}, err
	}
	if !item.Status.Terminal() && !item.Relations.Complete {
		item, err = readTaskForShow(command, deps, resolved)
		if err != nil {
			return taskShowChild{}, err
		}
	}
	candidate := task.RepoTask{Repository: resolved.Source.Repository, Task: item}
	snapshot := aggregator.SnapshotForTaskStatus(command.Context(), candidate)
	if err := checkTaskShowSnapshot(command, snapshot); err != nil {
		return taskShowChild{}, err
	}
	var local status.LocalTaskState
	var hasLocalState bool
	if status.LocalTaskStateCandidates(snapshot.Repositories[0])[item.ID] {
		local, hasLocalState, err = loadLocalTaskState(deps, candidate.Repository, item)
		if err != nil {
			return taskShowChild{}, fmt.Errorf("load local task-state: %w", err)
		}
	}
	row, err := projectTaskShowRow(deps.paths, candidate, snapshot, local)
	if err != nil {
		return taskShowChild{}, err
	}
	return taskShowChild{
		ID: item.ID, Status: taskViewJSONStatus(row.GroupID), Type: string(item.IssueType), Title: item.Title,
		hasLocalState: hasLocalState,
	}, nil
}

func renderTaskDetails(output io.Writer, record taskViewJSONTask, statusDetail string, children []taskShowChild, restartPending bool) error {
	for _, field := range []struct{ label, value string }{
		{"ID", record.ID}, {"Title", record.Title}, {"Status", record.Status}, {"Status detail", statusDetail},
		{"Priority", strconv.Itoa(record.Priority)}, {"Repository", record.RepositoryName}, {"Type", record.IssueType},
		{"External reference", record.ExternalRef}, {"Labels", strings.Join(record.Labels, ", ")},
	} {
		if field.value != "" {
			if err := renderKeyValue(output, field.label, field.value); err != nil {
				return err
			}
		}
	}
	for _, field := range []struct{ label, value string }{
		{"Description", record.Description}, {"Acceptance criteria", record.AcceptanceCriteria},
		{"Design", record.Design}, {"Cancellation reason", record.CancelReason},
	} {
		if strings.TrimSpace(field.value) != "" {
			if err := renderBlockValue(output, field.label, field.value); err != nil {
				return err
			}
		}
	}
	if err := renderTaskShowRelationships(output, record, children); err != nil {
		return err
	}
	if err := renderTaskShowWork(output, record, restartPending); err != nil {
		return err
	}
	if record.History != nil {
		return renderTaskShowHistory(output, record.History)
	}
	return nil
}

func renderTaskShowRelationships(output io.Writer, record taskViewJSONTask, children []taskShowChild) error {
	relations := record.Relationships
	if relations.Parent != nil {
		if err := renderKeyValue(output, "Parent epic", *relations.Parent); err != nil {
			return err
		}
	}
	if len(relations.Dependencies) > 0 {
		if err := renderKeyValue(output, "Prerequisites (block this task)", strings.Join(relations.Dependencies, ", ")); err != nil {
			return err
		}
	}
	if len(relations.Dependents) > 0 {
		if err := renderKeyValue(output, "Dependents (blocked by this task)", strings.Join(relations.Dependents, ", ")); err != nil {
			return err
		}
	}
	if record.EpicProgress == nil {
		return nil
	}
	progress := record.EpicProgress
	if err := renderKeyValue(output, "Epic progress", renderEpicProgressDetail(status.Detail{
		Kind: status.DetailEpicProgress, Completed: progress.Completed, Total: progress.Total,
		Cancelled: progress.Cancelled, Incomplete: progress.Incomplete,
	}, false)); err != nil {
		return err
	}
	return renderTaskShowChildRows(output, children)
}

func renderTaskShowChildRows(output io.Writer, children []taskShowChild) error {
	if len(children) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(output, "Children:"); err != nil {
		return err
	}
	for _, child := range children {
		display := child.ID + " (details unavailable)"
		if child.Status != "" {
			display = fmt.Sprintf("%s · %s · %s · %s", child.ID, child.Status, child.Type, child.Title)
		}
		if _, err := fmt.Fprintln(output, "  - "+sanitizeTableCell(display)); err != nil {
			return err
		}
	}
	return nil
}

func renderTaskShowWork(output io.Writer, record taskViewJSONTask, restartPending bool) error {
	if record.Work != nil {
		for _, field := range []struct {
			label string
			value *string
		}{
			{"Work directory", record.Work.Directory}, {"Branch", record.Work.Branch}, {"Task baseline", record.Work.BaselineCommit},
		} {
			if field.value != nil {
				if err := renderKeyValue(output, field.label, *field.value); err != nil {
					return err
				}
			}
		}
	}
	if record.PullRequest != nil {
		if err := renderKeyValue(output, "PR", record.PullRequest.URL); err != nil {
			return err
		}
	}
	if restartPending {
		if err := renderWorkflowRestartPending(output); err != nil {
			return err
		}
	}
	if record.NextAction != nil {
		return renderKeyValue(output, "Workflow next action", string(*record.NextAction))
	}
	return nil
}
