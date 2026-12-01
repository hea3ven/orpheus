//go:build integration

package cli_test

import (
	"testing"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunBlockingReviewDispatchesTargetedRepair(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	baselineReview := checkout.head
	implementation, repair := aCompletion(), aRepairCompletion()
	finding := aBlockingFinding()
	fixture.configureReviewPipeline("inspect", []review.Step{
		{Kind: review.KindAgentReview, Name: finding.Step}, {Kind: review.KindManual, Name: "accept"},
	})
	fixture.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{finding}})
	fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{completion: &repair, editWorktree: func(dir string) error {
		require.Equal(t, checkout.dir, dir)
		inspection := readWorkflowInspection(t, fixture.workflowFixture, taskID)
		assert.Equal(t, "implementation", inspection["phase"])
		assert.Equal(t, float64(2), inspection["phase_attempt"])
		assert.Equal(t, []any{map[string]any{"workflow": float64(1), "attempt": float64(1), "step": float64(1), "finding": float64(1), "report_number": nil}}, inspection["findings"])
		start := workflowJSONObject(t, inspection["start_revision"])
		assert.Equal(t, map[string]any{"commit": baselineReview, "tree": memoryTreeID(checkout.filesAt(baselineReview))}, start["code"])
		checkout.write("filters.conf", "repaired\n")
		return nil
	}}, semanticAgentOutcome{review: true})

	_, stderr, err := fixture.executeWithInput("k\n", "task", "run", taskID)
	require.NoError(t, err, "task run; stderr: %s", stderr)

	loaded, finalTask := fixture.loadFinalTask(taskID)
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
	require.Len(t, loaded.Reviews, 2)
	commit := loaded.Runs[1].Completion.Commit
	is.Equal(baselineReview, checkout.commits[commit].parent)
	is.Equal("fix: handle missing repositories\n\nReturn an empty result for unknown repositories.", checkout.commits[commit].message)
	is.Contains(fixture.agent.contexts[1], "Users can limit results to one repository.")
	is.Contains(fixture.agent.contexts[1], implementation.CommitBody)
	is.Equal(4244, loaded.Runs[1].Execution.ChildPID, "repair child PID")
	followUp := loaded.Runs[1].ReviewFollowUp
	require.NotNil(t, followUp)
	is.Equal(1, followUp.ReviewAttempt)
	is.Equal([]int{0}, followUp.FindingIndexes)
	fixture.assertRepairContextContainsFinding(finding)
	is.Equal("Resolving issues in "+taskID+" An open task", loaded.Runs[1].Execution.SessionName)
	is.Equal(checkout.dir, fixture.agent.launches[2].dir)
	latest, ok := taskstate.LatestReview(loaded)
	require.True(t, ok, "review after repair")
	is.Equal(taskstate.ReviewStatusWaitingForManual, latest.Status)
	is.Equal(taskmodel.StatusInProgress, finalTask.Status)
	is.Equal([]string{taskID}, finalTaskIDs, "repair must not create another task")
	assertTaskNotPublished(t, loaded, finalTask)
}
