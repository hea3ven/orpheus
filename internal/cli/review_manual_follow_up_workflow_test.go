//go:build integration

package cli_test

import (
	"context"
	"errors"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestIntegrationWorkflowManualReviewCreatesOnlySelectedFollowUp(t *testing.T) {
	for _, pauseFirst := range []bool{false, true} {
		name := "attached approval"
		if pauseFirst {
			name = "approval after pause"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			script := fixture.withReviewCommands()
			prior := script.check("prior", checkResult{})
			fixture.configureReviewPipeline("standard", []review.Step{
				{Kind: review.KindCheck, Name: "prior", Command: prior},
				{Kind: review.KindManual, Name: "inspect"},
			})
			const proposal = "t\nFollow-up\nExtract helper later\n\nExtract helper\nExtract the helper later.\nHelper extraction has tests.\n"
			var paused taskstate.ReviewAttempt
			if pauseFirst {
				fixture.run(proposal+"q\n", "task", "run", taskID)
				paused = loadLatestReview(t, fixture, taskID)
				require.Equal(t, taskstate.ReviewStatusWaitingForManual, paused.Status)
				assert.Empty(t, paused.Findings, "unsubmitted proposals are discarded")
				assert.Equal(t, []string{taskID}, fixture.loadFinalTaskIDs())
			}

			stdout, stderr := fixture.run(proposal+"a\n1\n", "task", "run", taskID)

			assert.Contains(t, stdout, "Review passed for "+taskID)
			assert.Contains(t, stderr, "Create follow-up tasks [numbers, a=all, n=none]")
			state, _ := fixture.loadFinalTask(taskID)
			require.Len(t, state.Reviews, 1)
			latest := state.Reviews[0]
			assert.Equal(t, taskstate.ReviewStatusPassed, latest.Status)
			if pauseFirst {
				assert.Equal(t, paused.StartedAt, latest.StartedAt)
				assert.Equal(t, paused.Steps[0], latest.Steps[0])
			}
			require.Len(t, latest.Findings, 1)
			followUp := latest.Findings[0].CreatedTaskID
			require.NotEmpty(t, followUp)
			assert.NotNil(t, latest.Findings[0].CreatedTaskAt)
			assert.Contains(t, stderr, "Created follow-up task "+followUp+" for review finding 1.")
			_, created := fixture.loadFinalTask(followUp)
			assert.Equal(t, "Extract helper", created.Title)
			assert.Equal(t, "Extract the helper later.\n\nProvenance:\nDiscovered during review of "+taskID+" in repository alpha (review attempt 1, finding 1). Review step: inspect.", created.Description)
			assert.Equal(t, "Helper extraction has tests.", created.AcceptanceCriteria)
			assert.Equal(t, taskmodel.StatusOpen, created.Status)
			assert.Equal(t, []string{"prior"}, script.checkCalls)
			assert.Len(t, fixture.agent.launches, 1)
			assertUnconsentedPublication(t, state)
			shown, _ := fixture.mustExecute("task", "show", taskID, "--history")
			assert.Contains(t, shown, latest.StartedAt.Format(time.RFC3339)+" Review attempt 1 started")
			assert.Contains(t, shown, latest.Findings[0].CreatedTaskAt.Format(time.RFC3339)+" Review attempt 1 finding 1 (workflow 1) created follow-up task "+followUp)

			_, stderr = fixture.run("", "task", "run", taskID)
			assert.NotContains(t, stderr, "Create follow-up tasks")
			assert.ElementsMatch(t, []string{taskID, followUp}, fixture.loadFinalTaskIDs())
		})
	}
}

func TestIntegrationWorkflowTaskReviewCanAbortWhenSeparateTaskCreationFails(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		return reviewCreateFailureBackend{memoryTaskBackend: fixture.backend, err: errors.New("database locked")}, nil
	}
	const proposal = "t\nFollow-up\nExtract helper later\n\nExtract helper\nExtract the helper later.\nHelper extraction has tests.\na\n1\n"
	headBefore := checkout.head
	_, _, err := fixture.runError(proposal, "task", "run", taskID)
	require.ErrorIs(t, err, review.ErrInteractionRequired, "EOF at failure confirmation preserves approval")
	assert.Equal(t, taskstate.ReviewStatusPassed, loadLatestReview(t, fixture, taskID).Status)
	assert.Equal(t, []string{taskID}, fixture.loadFinalTaskIDs())

	stdout, stderr := fixture.run("1\nn\n", "task", "run", taskID)

	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "Failed to create follow-up task for review finding 1")
	assert.Equal(t, headBefore, checkout.head)
	latest := loadLatestReview(t, fixture, taskID)
	assert.Equal(t, taskstate.ReviewStatusAborted, latest.Status)
	require.Len(t, latest.Findings, 1)
	assert.Empty(t, latest.Findings[0].CreatedTaskID)
	assert.Nil(t, latest.Findings[0].CreatedTaskAt)
	assert.Equal(t, []string{taskID}, fixture.loadFinalTaskIDs())
	state, item := fixture.loadFinalTask(taskID)
	assertTaskNotPublished(t, state, item)
}

type reviewCreateFailureBackend struct {
	*memoryTaskBackend
	err error
}

func (b reviewCreateFailureBackend) Create(context.Context, taskmodel.CreateOptions) (taskmodel.Task, error) {
	return taskmodel.Task{}, b.err
}
