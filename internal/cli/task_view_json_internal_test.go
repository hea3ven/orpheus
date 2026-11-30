package cli

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/status"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderTaskViewJSONSerializesOnlySummaryFields(t *testing.T) {
	createdAt := time.Date(2026, time.July, 1, 12, 0, 0, 0, time.UTC)
	updatedAt := createdAt.Add(time.Hour)
	repository := taskmodel.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a"}
	projection := status.Projection{Groups: []status.Group{
		{
			ID: status.GroupReadyToRun,
			Entries: []status.Entry{{
				Repository:   repository,
				Task:         taskmodel.Task{ID: "a-empty", Title: "Empty epic", IssueType: taskmodel.IssueTypeEpic},
				EpicProgress: status.Detail{Kind: status.DetailEpicProgress},
			}},
		},
		{
			ID: status.GroupBlocked,
			Entries: []status.Entry{{
				Repository: repository,
				Task: taskmodel.Task{
					ID:          "a-child",
					Title:       "Blocked child",
					Status:      taskmodel.StatusOpen,
					IssueType:   taskmodel.IssueTypeTask,
					Description: "Not part of the summary",
					CreatedAt:   &createdAt,
					UpdatedAt:   &updatedAt,
					Relations:   taskmodel.RelationSummary{ParentID: "a-filtered-parent"},
				},
				SemanticDetail: status.Detail{
					Kind:  status.DetailBlockedDependencies,
					IDs:   []string{"a-first", "a-second"},
					Count: 2,
				},
			}},
		},
	}}

	var output bytes.Buffer
	require.NoError(t, renderTaskViewJSON(&output, projection, true, taskViewSortStatus))

	var entries []map[string]any
	require.NoError(t, json.Unmarshal(output.Bytes(), &entries))
	assert.Equal(t, []map[string]any{
		{
			"repository_name": "Alpha", "id": "a-empty", "title": "Empty epic", "issue_type": "epic",
			"priority": float64(0), "status": "ready", "detail": map[string]any{"kind": "none"},
			"epic_progress": map[string]any{"completed": float64(0), "total": float64(0)},
			"created_at":    nil, "updated_at": nil, "relationships": map[string]any{"parent": nil},
		},
		{
			"repository_name": "Alpha", "id": "a-child", "title": "Blocked child", "issue_type": "task",
			"priority": float64(0), "status": "blocked",
			"detail":     map[string]any{"kind": "blocked_dependencies", "ids": []any{"a-first", "a-second"}, "count": float64(2)},
			"created_at": "2026-07-01T12:00:00Z", "updated_at": "2026-07-01T13:00:00Z",
			"relationships": map[string]any{"parent": "a-filtered-parent"},
		},
	}, entries)
}

func TestTaskViewJSONDetailDoesNotExposeTaskSourceLifecycleStates(t *testing.T) {
	for _, detail := range []status.Detail{
		{Kind: status.DetailUnknownTaskStatus, State: "deferred"},
		{Kind: status.DetailParentNotReady, State: "in_progress"},
	} {
		if got := taskViewJSONDetailFor(detail).State; got != "" {
			t.Fatalf("detail %q state = %q, must not expose task-source lifecycle state", detail.Kind, got)
		}
	}

	localState := taskViewJSONDetailFor(status.Detail{
		Kind:  status.DetailReviewUnknownState,
		State: "interrupted",
	})
	if localState.State != "interrupted" {
		t.Fatalf("local review state = %q, want Orpheus-owned state", localState.State)
	}
}

func TestRenderTaskViewJSONEmptyProjectionIsArray(t *testing.T) {
	var output bytes.Buffer
	if err := renderTaskViewJSON(&output, status.Projection{}, false, taskViewSortStatus); err != nil {
		t.Fatalf("render empty task view JSON: %v", err)
	}
	if output.String() != "[]\n" {
		t.Fatalf("empty JSON output = %q, want []", output.String())
	}
}
