package cli

import (
	"encoding/json"
	"io"
	"time"

	"github.com/hea3ven/orpheus/internal/status"
)

// A summary fills only Parent. Show fills the arrays (even when empty).
type taskViewJSONRelationships struct {
	Parent       *string  `json:"parent"`
	Children     []string `json:"children,omitzero"`
	Dependencies []string `json:"dependencies,omitzero"`
	Dependents   []string `json:"dependents,omitzero"`
}

type taskViewJSONDetail struct {
	Kind    string   `json:"kind"`
	URL     string   `json:"url,omitempty"`
	ID      string   `json:"id,omitempty"`
	IDs     []string `json:"ids,omitempty"`
	Attempt int      `json:"attempt,omitempty"`
	State   string   `json:"state,omitempty"`
	Step    string   `json:"step,omitempty"`
	Count   int      `json:"count,omitempty"`
}

type taskViewJSONEpicProgress struct {
	Incomplete bool `json:"incomplete,omitempty"`
	Completed  int  `json:"completed"`
	Cancelled  int  `json:"cancelled,omitempty"`
	Total      int  `json:"total"`
}

type taskViewJSONTaskSummary struct {
	RepositoryName string                    `json:"repository_name"`
	ID             string                    `json:"id"`
	Title          string                    `json:"title"`
	IssueType      string                    `json:"issue_type"`
	Priority       int                       `json:"priority"`
	Status         string                    `json:"status"`
	Detail         taskViewJSONDetail        `json:"detail"`
	EpicProgress   *taskViewJSONEpicProgress `json:"epic_progress,omitempty"`
	CreatedAt      *time.Time                `json:"created_at"`
	UpdatedAt      *time.Time                `json:"updated_at"`
	Relationships  taskViewJSONRelationships `json:"relationships"`
}

// renderTaskViewJSON serializes the final, selected status projection order.
// It deliberately accepts display rows only for shared selection and ordering;
// JSON values are derived from the projection rather than table presentation.
func renderTaskViewJSON(
	output io.Writer,
	projection status.Projection,
	full bool,
	sortMode taskViewSort,
) error {
	rows := selectedTaskViewRows(projection, full, sortMode)
	entries := make([]taskViewJSONTaskSummary, 0, len(rows))
	for _, row := range rows {
		entries = append(entries, taskViewJSONTaskSummaryFor(row))
	}
	return json.NewEncoder(output).Encode(entries)
}

func taskViewJSONTaskSummaryFor(row statusDisplayRow) taskViewJSONTaskSummary {
	entry := row.Entry
	taskItem := entry.Task
	result := taskViewJSONTaskSummary{
		RepositoryName: entry.Repository.Name,
		ID:             taskItem.ID,
		Title:          taskItem.Title,
		IssueType:      string(taskItem.IssueType),
		Priority:       taskItem.Priority,
		Status:         taskViewJSONStatus(row.GroupID),
		Detail:         taskViewJSONDetailFor(entry.SemanticDetail),
		CreatedAt:      cloneTaskViewJSONTime(taskItem.CreatedAt),
		UpdatedAt:      cloneTaskViewJSONTime(taskItem.UpdatedAt),
	}
	if parent := taskItem.Relations.ParentID; parent != "" {
		result.Relationships.Parent = &parent
	}
	if entry.EpicProgress.Kind == status.DetailEpicProgress {
		result.EpicProgress = &taskViewJSONEpicProgress{
			Completed:  entry.EpicProgress.Completed,
			Cancelled:  entry.EpicProgress.Cancelled,
			Incomplete: entry.EpicProgress.Incomplete,
			Total:      entry.EpicProgress.Total,
		}
	}
	return result
}

func taskViewJSONStatus(groupID status.GroupID) string {
	switch groupID {
	case status.GroupNeedsAttention:
		return "needs_attention"
	case status.GroupInReview:
		return "reviewing"
	case status.GroupWorking:
		return "working"
	case status.GroupIdle:
		return "idle"
	case status.GroupReadyToRun:
		return "ready"
	case status.GroupBlocked:
		return "blocked"
	case status.GroupDoneClosed:
		return "closed"
	default:
		return string(groupID)
	}
}

func taskViewJSONDetailFor(detail status.Detail) taskViewJSONDetail {
	kind := string(detail.Kind)
	if kind == "" {
		kind = "none"
	}
	return taskViewJSONDetail{
		Kind:    kind,
		URL:     detail.URL,
		ID:      detail.ID,
		IDs:     append([]string(nil), detail.IDs...),
		Attempt: detail.Attempt,
		State:   taskViewJSONDetailState(detail),
		Step:    detail.Step,
		Count:   detail.Count,
	}
}

// taskViewJSONDetailState retains only state values owned by Orpheus. Task
// source lifecycle values affect classification but are not part of this JSON
// contract.
func taskViewJSONDetailState(detail status.Detail) string {
	switch detail.Kind {
	case status.DetailUnknownTaskStatus, status.DetailParentNotReady:
		return ""
	default:
		return detail.State
	}
}

func cloneTaskViewJSONTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}
