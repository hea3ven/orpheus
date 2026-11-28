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

func TestIntegrationWorkflowTaskRunReviewsAndRepairsIgnoreNewEligibilityProblems(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	parentID := fixture.createOpenTask("Parent", "--type", "epic")
	fixture.mustExecute("task", "start", parentID)
	taskID := fixture.createOpenTask("Child", "--parent", parentID)
	dependency := fixture.createOpenTask("New prerequisite")
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "initial\n") })
	fixture.captureImplementationBeforeReview(taskID, repo)
	parent := fixture.backend.tasks[parentID]
	parent.Status = taskmodel.StatusOpen
	fixture.backend.tasks[parentID] = parent
	child := fixture.backend.tasks[taskID]
	child.Relations.DependencyIDs = []string{dependency}
	fixture.backend.tasks[taskID] = child
	fixture.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{aBlockingFinding()}})
	fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "fixed\n") })
	fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{review: true})
	fixture.configureReviewPipeline("inspect", []review.Step{
		{Kind: review.KindAgentReview, Name: "correctness"}, {Kind: review.KindManual, Name: "accept"},
	})

	_, stderr, err := fixture.executeWithInput("k\n", "task", "run", taskID)

	require.NoError(t, err, "stderr: %s", stderr)
	state, item := fixture.loadFinalTask(taskID)
	require.Len(t, state.Runs, 2)
	assert.NotNil(t, state.Runs[1].ReviewFollowUp)
	latest, ok := taskstate.LatestReview(state)
	require.True(t, ok)
	assert.Equal(t, taskstate.ReviewStatusWaitingForManual, latest.Status)
	assert.Equal(t, taskmodel.StatusInProgress, item.Status)
	launches := len(fixture.agent.launches)

	_, stderr, err = fixture.execute("task", "run", item.ID)

	require.NoError(t, err, "resume review; stderr: %s", stderr)
	resumed, _ := fixture.loadFinalTask(item.ID)
	latest, ok = taskstate.LatestReview(resumed)
	require.True(t, ok)
	assert.Equal(t, taskstate.ReviewStatusWaitingForManual, latest.Status)
	assert.Len(t, resumed.Runs, 2)
	assert.Len(t, fixture.agent.launches, launches)
}
