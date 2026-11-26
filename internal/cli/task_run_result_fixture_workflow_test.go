//go:build integration

package cli_test

import (
	"encoding/json"
	"testing"

	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runWithoutReviewDecision lets the simulated terminal reach EOF without an assessment.
func runWithoutReviewDecision(t *testing.T, fixture *taskWorkflowFixture, taskID string) workflow.View {
	t.Helper()
	fixture.mustExecute("task", "run", taskID)
	return inspectTaskRunWorkflow(t, fixture, taskID)
}

func requirePendingManualReview(t *testing.T, view workflow.View) *workflow.Interaction {
	t.Helper()
	require.NotNil(t, view.Pending, "task is waiting for a review decision")
	require.Equal(t, workflow.InteractionManualReview, view.Pending.ID.Kind)
	return view.Pending
}

func assertCapturedFiles(t *testing.T, view workflow.View, checkout *memoryWorktree, want map[string]string) string {
	t.Helper()
	require.NotNil(t, view.Revision, "task has captured output")
	commit := view.Revision.Code.Commit
	assert.Equal(t, want, checkout.filesAt(commit), "captured files at %s", commit)
	return commit
}

func inspectTaskRunWorkflow(t *testing.T, fixture *taskWorkflowFixture, taskID string) workflow.View {
	t.Helper()
	inspection, _ := fixture.mustExecute("task", "show", "workflow", taskID, "--json")
	var view workflow.View
	require.NoError(t, json.Unmarshal([]byte(inspection), &view))
	return view
}
