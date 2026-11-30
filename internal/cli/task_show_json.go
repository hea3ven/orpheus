package cli

import (
	"slices"
	"strings"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow"
)

// taskViewJSONTask embeds the summary so both views share fields and serialization.
type taskViewJSONTask struct {
	taskViewJSONTaskSummary
	CancelReason       string                  `json:"cancel_reason,omitempty"`
	Description        string                  `json:"description"`
	Design             string                  `json:"design"`
	AcceptanceCriteria string                  `json:"acceptance_criteria"`
	ExternalRef        string                  `json:"external_ref"`
	Labels             []string                `json:"labels"`
	Work               *taskShowWork           `json:"work"`
	PullRequest        *taskShowPullRequest    `json:"pull_request"`
	NextAction         *workflow.TaskRunAction `json:"next_action"`
	History            []taskShowHistoryEvent  `json:"history,omitzero"`
}

type taskShowWork struct {
	Directory      *string `json:"directory"`
	Branch         *string `json:"branch"`
	BaselineCommit *string `json:"baseline_commit"`
}

type taskShowPullRequest struct {
	URL string `json:"url"`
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

func taskShowWorkFacts(item task.Task, state taskstate.TaskState, view *workflow.View) (*taskShowWork, *taskShowPullRequest, *workflow.TaskRunAction) {
	metadata := item.OrpheusMetadata()
	branch, directory := metadata.Branch, metadata.Worktree
	if !state.GitFacts.IsZero() {
		branch, directory = state.GitFacts.Branch, state.GitFacts.Worktree
	}
	var location *taskShowWork
	if firstNonEmpty(directory, branch, state.BaselineCommit) != "" {
		location = &taskShowWork{Directory: optionalTaskShowString(directory), Branch: optionalTaskShowString(branch), BaselineCommit: optionalTaskShowString(state.BaselineCommit)}
	}

	prURL := strings.TrimSpace(metadata.PRURL)
	for i := len(state.Events) - 1; i >= 0; i-- {
		if event := state.Events[i]; event.Type == taskstate.EventPRObserved {
			prURL = event.PRURL
			break
		}
	}
	var pr *taskShowPullRequest
	if prURL != "" {
		pr = &taskShowPullRequest{URL: prURL}
	}
	if item.Status == task.StatusBlocked {
		return location, pr, nil
	}
	if view != nil && view.Next.Action != "" {
		return location, pr, &view.Next.Action
	}
	// With a source-only PR, report the existing route, not a guess at readiness.
	if !item.Status.Terminal() && metadata.HasPRURL && pr != nil {
		if route, err := workflow.SelectTaskRunRoute(item, state); err == nil {
			return location, pr, &route.Action
		}
	}
	return location, pr, nil
}

func optionalTaskShowString(value string) *string {
	if value = strings.TrimSpace(value); value == "" {
		return nil
	}
	return &value
}
