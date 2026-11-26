//go:build integration

package cli_test

import (
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunBlockingReviewDispatchesTargetedRepair(t *testing.T) {
	is := assert.New(t)
	fixture := newTaskWorkflowFixture(t, anOpenTask("op-follow-up"))
	implementation, repair := aCompletion(), aRepairCompletion()
	finding := aBlockingFinding()
	fixture.withCompletingAgent(implementation, repair)
	fixture.withRealKeptBlockerThenManualReviewPipeline(finding)

	_, stderr, err := fixture.executeWithInput("k\n", "task", "run", "op-follow-up")
	require.NoError(t, err, "task run; stderr: %s", stderr)

	is.Equal(2, fixture.reviewPipelineRuns, "implementation and repair reviews")
	loaded, finalTask := fixture.loadFinalTask("op-follow-up")
	finalTaskIDs := fixture.loadFinalTaskIDs()
	require.Len(t, loaded.Runs, 2)
	is.Equal(taskstate.RunStatusSucceeded, loaded.Runs[0].Status)
	is.Equal(taskstate.RunStatusSucceeded, loaded.Runs[1].Status)
	assertCompletionRecorded(t, implementation, loaded.Runs[0].Completion)
	assertCompletionRecorded(t, repair, loaded.Runs[1].Completion)
	require.NotNil(t, loaded.Work.Workflows[0].Publication)
	is.Equal(implementation.CommitSubject, loaded.Work.Workflows[0].Publication.CommitSubject)
	is.Equal(implementation.CommitBody, loaded.Work.Workflows[0].Publication.CommitBody)
	is.Equal(implementation.PRDescription, loaded.Work.Workflows[0].Publication.PRDescription)
	require.Len(t, fixture.git.captured, 2)
	is.Equal("fix: handle missing repositories\n\nReturn an empty result for unknown repositories.", fixture.git.captured[1].Message)
	is.Contains(fixture.agent.contexts[1], "Users can limit results to one repository.")
	is.Contains(fixture.agent.contexts[1], implementation.CommitBody)
	is.Equal(4244, loaded.Runs[1].Execution.ChildPID, "repair child PID")
	followUp := loaded.Runs[1].ReviewFollowUp
	require.NotNil(t, followUp)
	is.Equal(1, followUp.ReviewAttempt)
	is.Equal([]int{0}, followUp.FindingIndexes)
	fixture.assertRepairContextContainsFinding(finding)
	fixture.assertRepairSession("op-follow-up", loaded.Runs[1].Execution)
	is.Equal(gitmeta.TaskWorktreeLifecycleReused, fixture.git.lastLifecycle())
	latest, ok := taskstate.LatestReview(loaded)
	require.True(t, ok, "review after repair")
	is.Equal(taskstate.ReviewStatusWaitingForManual, latest.Status)
	is.Equal(taskmodel.StatusInProgress, finalTask.Status)
	is.Equal([]string{"op-follow-up"}, finalTaskIDs, "repair must not create another task")
	assertTaskNotPublished(t, loaded, finalTask)
}
