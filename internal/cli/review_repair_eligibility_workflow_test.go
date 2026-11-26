//go:build integration

package cli_test

import (
	"testing"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunReviewsAndRepairsIgnoreNewEligibilityProblems(t *testing.T) {
	parent := anInProgressEpic("op-parent")
	fixture := newTaskWorkflowFixture(t, parent, anOpenChildTask("op-repair", parent.ID))
	fixture.withCompletingAgent(aCompletion(), aRepairCompletion())
	fixture.withRealKeptBlockerThenManualReviewPipeline(aBlockingFinding())
	fixture.agent.afterStart = func() error {
		fixture.backend.tasks[parent.ID] = anOpenEpic(parent.ID)
		item := fixture.backend.tasks["op-repair"]
		item.Relations.DependencyIDs = []string{"op-dependency"}
		fixture.backend.tasks[item.ID] = item
		fixture.backend.tasks["op-dependency"] = anOpenTask("op-dependency")
		return nil
	}

	_, stderr, err := fixture.executeWithInput("k\n", "task", "run", "op-repair")

	require.NoError(t, err, "stderr: %s", stderr)
	state, item := fixture.loadFinalTask("op-repair")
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
