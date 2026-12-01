//go:build integration

package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunPreservesCheckoutChangesWhileAwaitingReview(t *testing.T) {
	const file = "filters.conf"
	const reviewed = "alpha\n"
	const staged = "operator's staged edit\n"
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write(file, reviewed) })
	repo.writeAfterNextCommit("hook.txt", "keep hook output\n")

	_, _, err := fixture.execute("task", "run", taskID)

	require.ErrorContains(t, err, "uncommitted changes")
	checkout := fixture.requireTaskWorktree(repo, taskID)
	captured := inspectTaskRunWorkflow(t, fixture, taskID)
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
	assert.Equal(t, pausedReview, inspectTaskRunWorkflow(t, fixture, taskID).Pending)
	assert.Equal(t, staged, checkout.index[file])
	assert.Equal(t, reviewed, checkout.files[file])

	checkout.stageWorkingFiles()
	resumed := runWithoutReviewDecision(t, fixture, taskID)
	resumedReview := requirePendingManualReview(t, resumed)
	assert.Equal(t, paused.PhaseNumber, resumed.PhaseNumber, "review resumes the same phase")
	assert.Equal(t, paused.Step, resumed.Step, "review resumes the same manual assessment")
	assert.NotEmpty(t, resumedReview.ID)
	assert.Equal(t, paused.Revision, resumed.Revision)
	assert.Len(t, checkout.commits, 2, "retry must not create another commit")
}
