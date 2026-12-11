//go:build integration

package cli_test

import (
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestIntegrationWorkflowTaskReviewApprovalRecordsPassedAttemptWithoutPublishing(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()

	fixture.run("q\n", "task", "run", taskID)
	fixture.pipelines("default", map[string][]map[string]any{"default": {{"kind": "check", "name": "unrelated", "command": "must-not-run"}}})

	stdout, stderr := fixture.run("x\na\n", "task", "run", taskID)

	is.Contains(stderr, taskID+" - An open task")
	is.Contains(stderr, "● LATEST COMPLETION\nfeat: add search filters")
	is.Contains(stderr, "LOCAL COMMIT BODY\nFilter search results by repository.")
	is.Contains(stderr, "TECHNICAL EXPLANATION\nApply the repository filter before paginating results.")
	is.NotContains(stderr, "Original completion:")
	is.NotContains(stderr, "Latest fix completion:")
	is.Contains(stderr, "≡ GIT STATUS --SHORT")
	is.Contains(stderr, "(clean)")
	is.NotContains(stderr, "git diff --stat:")
	is.Contains(stderr, "-- STEP: local-review (manual)")
	is.Contains(stdout, "Review passed for "+taskID)

	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.Equal("default", latest.Pipeline)
	must.Len(latest.Steps, 1)
	is.Equal("local-review", latest.Steps[0].Name)
	is.Empty(latest.Findings)
	assertUnconsentedPublication(t, state)
	_, task := fixture.loadFinalTask(taskID)
	is.Equal(taskmodel.StatusInProgress, task.Status)
	is.False(task.OrpheusMetadata().HasPRURL)
}

func TestIntegrationWorkflowTaskReviewResumesManualWaitingAttempt(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	check := fixture.withReviewCommands().check("lint", checkResult{stdout: "lint ran\n"})
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {
			{"kind": "check", "name": "lint", "command": check},
			{"kind": "manual", "name": "inspect"},
		},
	})
	fixture.run("q\n", "task", "run", taskID)
	paused := loadLatestReview(t, fixture, taskID)
	must.Equal(taskstate.ReviewStatusWaitingForManual, paused.Status)

	stdout, stderr := fixture.run("a\n", "task", "run", taskID)

	is.Contains(stdout, "Review passed for "+taskID)
	is.Contains(stderr, "Resuming review attempt 1 at manual step \"inspect\".")
	is.Contains(stderr, "-- STEP: inspect (manual)")
	is.NotContains(stdout, "lint ran")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(paused.Attempt, latest.Attempt)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.Equal(paused.Steps[0], latest.Steps[0])
	is.Equal(paused.Steps[1].Address, latest.Steps[1].Address)
}

func TestIntegrationWorkflowTaskReviewRejectsConflictingPipelineForManualWaitingAttempt(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "manual", "name": "inspect"}},
		"other":    {{"kind": "manual", "name": "other-inspect"}},
	})
	fixture.run("q\n", "task", "run", taskID)
	paused := loadLatestReview(t, fixture, taskID)
	must.Equal(taskstate.ReviewStatusWaitingForManual, paused.Status)

	stdout, _, err := fixture.runError("", "task", "run", "--pipeline", "other", taskID)
	must.Error(err)
	is.Empty(stdout)
	is.ErrorContains(err, "unknown flag: --pipeline")

	// Updating workflow config while paused records the override for future fresh
	// reviews without replacing the paused review attempt's recorded pipeline.
	fixture.mustExecute("task", "config", "--pipeline", "other", taskID)
	fixture.run("q\n", "task", "run", taskID)
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusWaitingForManual, latest.Status)
	is.Equal("standard", latest.Pipeline)
	is.Equal("inspect", latest.Step)
	is.Equal(paused, latest)
}
