//go:build integration

package cli_test

import (
	"encoding/json"
	"testing"

	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRetainsAgentEditsForManualReview(t *testing.T) {
	fixture := newUnregisteredTaskWorkflowFixture(t)
	taskID := fixture.withOpenTask()

	baseline := map[string]string{"filters.conf": "all\n", "obsolete.conf": "legacy\n"}
	checkout := fixture.withMemoryWorktree(taskID, baseline)
	fixture.implementerEditsAndHandsOff(checkout, func() {
		checkout.write("filters.conf", "alpha\n")
		checkout.remove("obsolete.conf")
		checkout.write("README.md", "Filter by repository.\n")
	})

	view := runWithoutReviewDecision(t, fixture, taskID)

	requirePendingManualReview(t, view)
	commit := assertCapturedFiles(t, view, checkout, map[string]string{
		"filters.conf": "alpha\n",
		"README.md":    "Filter by repository.\n",
	})
	assertReviewUsesRetainedOutput(t, fixture, taskID, checkout, commit)
	assert.Equal(t, baseline, checkout.filesAt(checkout.initial), "the baseline is unchanged")
	assert.Nil(t, view.Publication)
	assert.Nil(t, view.Published)
}

func TestIntegrationWorkflowTaskRunPreservesCheckoutChangesWhileAwaitingReview(t *testing.T) {
	const taskID = "op-paused"
	const file = "filters.conf"
	const reviewed = "alpha\n"
	const staged = "operator's staged edit\n"
	fixture := newTaskWorkflowFixture(t, anOpenTask(taskID))
	checkout := fixture.withMemoryWorktree(taskID, nil)
	fixture.implementerEditsAndHandsOff(checkout, func() { checkout.write(file, reviewed) })
	checkout.afterCommit = func() { checkout.write("hook.txt", "keep hook output\n") }

	_, _, err := fixture.execute("task", "run", taskID)

	require.ErrorContains(t, err, "uncommitted changes")
	captured := inspectCapturedWorktree(t, fixture, taskID)
	assertCapturedFiles(t, captured, checkout, map[string]string{file: reviewed})
	assert.Nil(t, captured.Pending)
	assert.Equal(t, "keep hook output\n", checkout.files["hook.txt"])

	checkout.remove("hook.txt")
	paused := runWithoutReviewDecision(t, fixture, taskID)
	pausedReview := requirePendingManualReview(t, paused)
	assert.Equal(t, captured.Revision, paused.Revision, "review uses the output captured before cleanup")

	checkout.write(file, staged)
	checkout.stageWorkingFiles()
	checkout.write(file, reviewed) // Only the index differs from the reviewed commit.

	_, _, err = fixture.execute("task", "run", taskID)

	require.ErrorContains(t, err, "uncommitted changes")
	assert.Equal(t, pausedReview, inspectCapturedWorktree(t, fixture, taskID).Pending)
	assert.Equal(t, staged, checkout.index[file])
	assert.Equal(t, reviewed, checkout.files[file])

	checkout.stageWorkingFiles()
	resumed := runWithoutReviewDecision(t, fixture, taskID)
	resumedReview := requirePendingManualReview(t, resumed)
	assert.True(t, pausedReview.ID.Owner.Equal(resumedReview.ID.Owner), "review resumes the same manual assessment")
	assert.Equal(t, paused.Revision, resumed.Revision)
	assert.Len(t, checkout.commits, 2, "retry must not create another commit")
}

// runWithoutReviewDecision lets the simulated terminal reach EOF without an assessment.
func runWithoutReviewDecision(t *testing.T, fixture *taskWorkflowFixture, taskID string) workflow.View {
	t.Helper()
	fixture.mustExecute("task", "run", taskID)
	return inspectCapturedWorktree(t, fixture, taskID)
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

func assertReviewUsesRetainedOutput(t *testing.T, fixture *taskWorkflowFixture, taskID string, checkout *memoryWorktree, reviewCommit string) {
	t.Helper()
	saved, _ := fixture.loadFinalTask(taskID)
	active := saved.Work.ActiveWorkflow()
	require.NotNil(t, active)
	ref, ok := active.LatestOutput()
	require.True(t, ok)
	output, err := active.Output(ref)
	require.NoError(t, err)
	assert.Equal(t, reviewCommit, checkout.refs[output.RetainedRef], "the pending review refers to retained output")
}

func inspectCapturedWorktree(t *testing.T, fixture *taskWorkflowFixture, taskID string) workflow.View {
	t.Helper()
	inspection, _ := fixture.mustExecute("task", "show", "workflow", taskID, "--json")
	var view workflow.View
	require.NoError(t, json.Unmarshal([]byte(inspection), &view))
	return view
}
