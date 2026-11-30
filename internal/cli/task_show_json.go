package cli

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/hea3ven/orpheus/internal/status"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/spf13/cobra"
)

// taskViewJSONTask embeds the summary so both views share fields and serialization.
type taskViewJSONTask struct {
	taskViewJSONTaskSummary
	CancelReason       string   `json:"cancel_reason,omitempty"`
	Description        string   `json:"description"`
	Design             string   `json:"design"`
	AcceptanceCriteria string   `json:"acceptance_criteria"`
	ExternalRef        string   `json:"external_ref"`
	Labels             []string `json:"labels"`
}

func renderResolvedTaskJSON(command *cobra.Command, deps *invocationDependencies, resolved resolvedTaskContext) error {
	if !resolved.Task.Relations.Complete {
		return fmt.Errorf("task show %s: task source returned incomplete relationships", resolved.Task.ID)
	}
	taskCtx, err := loadTaskContextFromInvocation(deps)
	if err != nil {
		return err
	}
	candidate := taskmodel.RepoTask{Repository: resolved.Resolved.Source.Repository, Task: resolved.Task}
	snapshot := taskCtx.Aggregator.SnapshotForTask(command.Context(), candidate)
	if snapshot.HasFailures() {
		writeRepoFailures(command.ErrOrStderr(), "task show", snapshot.Failures)
		return partialRepoFailureError{operation: "task show", failures: snapshot.Failures}
	}

	localState, hasState, err := loadLocalTaskState(deps.paths, deps.taskStateStore, candidate.Repository, candidate.Task)
	if err != nil {
		return fmt.Errorf("task show %s: load local task-state for repo %s: %w", candidate.Task.ID, candidate.Repository.ID, err)
	}
	states := status.LocalTaskStateIndex{}
	if hasState && status.LocalTaskStateCandidates(snapshot.Repositories[0])[candidate.Task.ID] {
		states[status.RunStateKey(candidate.Repository.ID, candidate.Task.ID)] = localState
	}
	projection := status.ProjectWithLocalTaskStates(snapshot, states)
	for _, group := range projection.Groups {
		for _, entry := range group.Entries {
			if entry.Task.ID == candidate.Task.ID && entry.Repository.ID == candidate.Repository.ID {
				return json.NewEncoder(command.OutOrStdout()).Encode(taskViewJSONTaskFor(statusDisplayRow{GroupID: group.ID, Entry: entry}))
			}
		}
	}
	return fmt.Errorf("task show %s: task missing from status projection", candidate.Task.ID)
}

func taskViewJSONTaskFor(row statusDisplayRow) taskViewJSONTask {
	item := row.Entry.Task
	summary := taskViewJSONTaskSummaryFor(row)
	summary.Relationships.Children = sortedTaskRelationshipIDs(item.Relations.ChildIDs)
	summary.Relationships.Dependencies = sortedTaskRelationshipIDs(item.Relations.DependencyIDs)
	summary.Relationships.Dependents = sortedTaskRelationshipIDs(item.Relations.DependentIDs)
	return taskViewJSONTask{
		taskViewJSONTaskSummary: summary,
		CancelReason:            item.CancelReason,
		Description:             item.Description,
		Design:                  item.Design,
		AcceptanceCriteria:      item.AcceptanceCriteria,
		ExternalRef:             item.ExternalRef,
		Labels:                  append([]string{}, item.Labels...),
	}
}

func sortedTaskRelationshipIDs(ids []string) []string {
	result := append([]string{}, ids...)
	slices.Sort(result)
	return slices.Compact(result)
}
