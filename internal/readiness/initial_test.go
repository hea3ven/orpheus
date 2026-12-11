package readiness_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/readiness"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEvaluateInitialReadinessPolicy(t *testing.T) {
	closedDep := task.Task{ID: "dep-closed", Status: task.StatusClosed, IssueType: task.IssueTypeTask}
	openDep := task.Task{ID: "dep-open", Status: task.StatusOpen, IssueType: task.IssueTypeTask}
	activeEpic := task.Task{ID: "epic-active", Status: task.StatusInProgress, IssueType: task.IssueTypeEpic}
	openEpic := task.Task{ID: "epic-open", Status: task.StatusOpen, IssueType: task.IssueTypeEpic}
	index := map[string]task.Task{
		closedDep.ID:  closedDep,
		openDep.ID:    openDep,
		activeEpic.ID: activeEpic,
		openEpic.ID:   openEpic,
	}

	t.Run("ready open task with active epic and closed dependencies", func(t *testing.T) {
		item := task.Task{
			ID:          "task-1",
			Status:      task.StatusOpen,
			ExternalRef: "PROJ-7",
			Relations: task.RelationSummary{
				ParentID:      activeEpic.ID,
				DependencyIDs: []string{" dep-closed ", "", "dep-closed"},
			},
		}
		repo := task.Repository{
			TitleTemplate:  "[{{external_ref}}] {{summary}}",
			BranchTemplate: "feature/{{external_ref}}/{{task_id}}",
		}
		result := readiness.EvaluateInitialReadiness(repo, item, index, nil)
		assert.True(t, result.Ready())
		assert.Equal(t, readiness.InitialReadinessReady, result.Reason)
		assert.Empty(t, result.Detail(item.ID))
	})

	t.Run("parent relationship failure precedes parent gate", func(t *testing.T) {
		item := task.Task{ID: "task-1", Status: task.StatusOpen, Relations: task.RelationSummary{ParentID: openEpic.ID}}
		failures := []task.RelationshipContextFailure{{
			TaskID:              item.ID,
			ReferenceID:         openEpic.ID,
			ReferenceRepository: task.Repository{ID: "alpha"},
		}}
		result := readiness.EvaluateInitialReadiness(task.Repository{}, item, index, failures)
		assert.False(t, result.Ready())
		assert.Equal(t, readiness.InitialReadinessRelationshipContextUnavailable, result.Reason)
		require.NotNil(t, result.RelationshipFailure)
		assert.Equal(t, "relationship context unavailable for epic-open in repository alpha", result.Detail(item.ID))
	})

	t.Run("parent epic gate blocks open epic", func(t *testing.T) {
		item := task.Task{ID: "task-1", Status: task.StatusOpen, Relations: task.RelationSummary{ParentID: openEpic.ID}}
		result := readiness.EvaluateInitialReadiness(task.Repository{}, item, index, nil)
		assert.Equal(t, readiness.InitialReadinessParentEpicGate, result.Reason)
		assert.Equal(t, readiness.ParentEpicGateBlocked, result.ParentGate.State)
		assert.Contains(t, result.Detail(item.ID), "immediate parent epic epic-open is open")
	})

	t.Run("external ref required by either title or branch template", func(t *testing.T) {
		item := task.Task{ID: "task-1", Status: task.StatusOpen}
		for _, repo := range []task.Repository{
			{TitleTemplate: "[{{external_ref}}] {{summary}}"},
			{BranchTemplate: "feature/{{external_ref}}/{{task_id}}"},
		} {
			assert.True(t, readiness.RequiresExternalRef(repo))
			result := readiness.EvaluateInitialReadiness(repo, item, index, nil)
			assert.Equal(t, readiness.InitialReadinessMissingExternalRef, result.Reason)
			assert.Equal(t, "missing required external reference; set it with `orpheus task edit task-1 --external-ref <reference>`", result.Detail(item.ID))
		}
		assert.False(t, readiness.RequiresExternalRef(task.Repository{}))
	})

	t.Run("dependency relationship failure blocks readiness", func(t *testing.T) {
		item := task.Task{ID: "task-1", Status: task.StatusOpen, Relations: task.RelationSummary{DependencyIDs: []string{openDep.ID}}}
		failures := []task.RelationshipContextFailure{{TaskID: item.ID, ReferenceID: openDep.ID}}
		result := readiness.EvaluateInitialReadiness(task.Repository{}, item, index, failures)
		assert.Equal(t, readiness.InitialReadinessRelationshipContextUnavailable, result.Reason)
		assert.Equal(t, "relationship context unavailable for dep-open", result.Detail(item.ID))

		blankRef := readiness.EvaluateInitialReadiness(task.Repository{}, item, index, []task.RelationshipContextFailure{{TaskID: item.ID}})
		assert.Equal(t, readiness.InitialReadinessRelationshipContextUnavailable, blankRef.Reason)
		assert.Equal(t, "relationship context unavailable for unknown", blankRef.Detail(item.ID))
	})

	t.Run("missing dependencies, missing details, and open blockers", func(t *testing.T) {
		missing := readiness.EvaluateInitialReadiness(task.Repository{}, task.Task{
			ID: "task-1", Status: task.StatusOpen, Relations: task.RelationSummary{DependencyIDs: []string{"dep-z", "dep-a"}},
		}, index, nil)
		assert.Equal(t, readiness.InitialReadinessMissingDependencies, missing.Reason)
		assert.Equal(t, []string{"dep-a", "dep-z"}, missing.MissingDependencyIDs)
		assert.Equal(t, "missing dependency dep-a, dep-z", missing.Detail("task-1"))

		missingDetails := readiness.EvaluateInitialReadiness(task.Repository{}, task.Task{
			ID: "task-1", Status: task.StatusOpen, Relations: task.RelationSummary{DependencyIDs: []string{closedDep.ID}, BlockedByCount: 3},
		}, index, nil)
		assert.Equal(t, readiness.InitialReadinessMissingDependencyDetails, missingDetails.Reason)
		assert.Equal(t, 2, missingDetails.MissingBlockerCount)
		assert.Equal(t, "dependency details missing for 2 blocker(s)", missingDetails.Detail("task-1"))

		blocked := readiness.EvaluateInitialReadiness(task.Repository{}, task.Task{
			ID: "task-1", Status: task.StatusOpen, Relations: task.RelationSummary{DependencyIDs: []string{openDep.ID, closedDep.ID}},
		}, index, nil)
		assert.Equal(t, readiness.InitialReadinessBlockedByDependencies, blocked.Reason)
		assert.Equal(t, []string{openDep.ID}, blocked.BlockingDependencyIDs)
		assert.Equal(t, "blocked by dep-open", blocked.Detail("task-1"))
	})

	t.Run("blocked and unknown statuses", func(t *testing.T) {
		blocked := readiness.EvaluateInitialReadiness(task.Repository{}, task.Task{ID: "task-1", Status: task.StatusBlocked}, index, nil)
		assert.Equal(t, readiness.InitialReadinessTaskBlocked, blocked.Reason)
		assert.Equal(t, "task is blocked", blocked.Detail("task-1"))

		unknown := readiness.EvaluateInitialReadiness(task.Repository{}, task.Task{ID: "task-1", Status: task.Status("deferred")}, index, nil)
		assert.Equal(t, readiness.InitialReadinessStatusNotActionable, unknown.Reason)
		assert.Equal(t, "status deferred is not locally actionable", unknown.Detail("task-1"))
	})
}
