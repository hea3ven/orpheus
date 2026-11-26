//go:build integration

package cli_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRetainsAgentEditsForManualReview(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()

	baseline := map[string]string{"filters.conf": "all\n", "obsolete.conf": "legacy\n"}
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, baseline)
	fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) {
		checkout.write("filters.conf", "alpha\n")
		checkout.remove("obsolete.conf")
		checkout.write("README.md", "Filter by repository.\n")
	})

	view := runWithoutReviewDecision(t, fixture, taskID)

	checkout := fixture.requireTaskWorktree(repo, taskID)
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

func TestIntegrationWorkflowTaskRunRecoversInterruptedCaptureWithoutRecommitting(t *testing.T) {
	const file = "filters.conf"
	const implemented = "alpha\n"
	const operatorEdit = "operator's staged filter\n"
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{file: "all\n"})
	fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write(file, implemented) })
	lostResult := errors.New("lost Git commit result")
	repo.loseNextCommitResult(lostResult)

	_, _, err := fixture.execute("task", "run", taskID)

	require.ErrorIs(t, err, lostResult)
	checkout := fixture.requireTaskWorktree(repo, taskID)
	originalCommit := checkout.head
	require.NotEqual(t, checkout.initial, originalCommit, "Git committed before the result was lost")
	assert.Equal(t, map[string]string{file: "all\n"}, checkout.filesAt(checkout.initial), "worktree starts from origin/main")
	interrupted := inspectCapturedWorktree(t, fixture, taskID)
	assert.Equal(t, workflow.TaskRunActionFinishImplementation, interrupted.Next.Action)
	assert.Nil(t, interrupted.Next.Recovery)
	assert.Nil(t, interrupted.Revision, "the commit has not been recorded in the workflow")
	assert.Nil(t, interrupted.Pending)
	before, _ := fixture.loadFinalTask(taskID)
	require.Len(t, before.Runs, 1)
	require.Equal(t, taskstate.RunStatusSucceeded, before.Runs[0].Status)
	assertCompletionRecorded(t, aCompletion(), before.Runs[0].Completion)

	checkout.write(file, operatorEdit)
	checkout.stageWorkingFiles()
	_, _, err = fixture.execute("task", "run", taskID)

	require.ErrorContains(t, err, "uncommitted changes")
	recovered := inspectCapturedWorktree(t, fixture, taskID)
	assert.Equal(t, originalCommit, assertCapturedFiles(t, recovered, checkout, map[string]string{file: implemented}))
	assert.Nil(t, recovered.Pending, "review waits for a clean checkout")
	assert.Equal(t, operatorEdit, checkout.files[file], "the operator's edit remains in the worktree")
	assert.Equal(t, operatorEdit, checkout.index[file], "the operator's edit remains staged")

	checkout.write(file, implemented)
	checkout.stageWorkingFiles()
	review := runWithoutReviewDecision(t, fixture, taskID)

	requirePendingManualReview(t, review)
	assert.Equal(t, recovered.Revision, review.Revision, "review uses the recovered revision")
	assertReviewUsesRetainedOutput(t, fixture, taskID, checkout, originalCommit)
	assert.Equal(t, originalCommit, checkout.head)
	assert.Len(t, checkout.commits, 2, "neither retry creates another commit")
	fixture.onlyAgentLaunch()
	final, item := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 1, "recovery does not replace the successful run")
	wantRun := before.Runs[0]
	wantCompletion := *wantRun.Completion
	wantCompletion.Commit = originalCommit
	wantRun.Completion = &wantCompletion
	assert.Equal(t, wantRun, final.Runs[0], "recovery only adds the captured commit to the successful run")
	assertTaskNotPublished(t, final, item)
}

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
