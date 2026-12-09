//go:build integration

package cli_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskReviewAgentReviewStepLaunchesReviewerAndPassesWithoutFindings(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.reviewers(semanticAgentOutcome{})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	stdout, stderr, err := fixture.runError("p\n", "task", "run", taskID)
	must.ErrorIs(err, review.ErrInteractionRequired)

	is.Contains(stdout, "Review passed for "+taskID)
	must.Len(fixture.agent.launches, 2)
	launch := fixture.agent.launches[1]
	is.Equal(checkout.dir, launch.dir)
	is.Equal("review", launch.environment["ORPHEUS_AGENT_PURPOSE"])
	is.Equal("1", launch.environment["ORPHEUS_REVIEW_ATTEMPT"])
	is.Equal("ai-review", launch.environment["ORPHEUS_REVIEW_STEP"])
	is.Contains(launch.environment["ORPHEUS_AGENT_PROMPT"], "You are an agent dispatched by Orpheus.")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	must.Len(latest.Steps, 1)
	is.Equal("agent_review", latest.Steps[0].Kind)
	is.Equal("ai-review", latest.Steps[0].Name)
	must.NotNil(latest.Steps[0].Execution)
	is.Equal(taskstate.RunStatusSucceeded, latest.Steps[0].Execution.Status)
	is.Equal("review-agent", latest.Steps[0].Execution.Command)
	must.NotNil(latest.Steps[0].Execution.FinishedAt)
	is.GreaterOrEqual(latest.Steps[0].Execution.DurationMillis, int64(0))
	is.Equal(4243, latest.Steps[0].Execution.ChildPID)
	is.Equal(taskstate.UsageCaptureUnknown, latest.Steps[0].Execution.UsageCapture.Status)
	is.Equal("not supplied by scenario", latest.Steps[0].Execution.UsageCapture.Reason)
	must.Len(latest.Steps[0].Execution.Args, 1)
	is.Contains(latest.Steps[0].Execution.Args[0], "Reviewing "+taskID+" An open task - ")
	is.Contains(latest.Steps[0].Execution.Args[0], "You are an agent dispatched by Orpheus.")
	is.Empty(latest.Findings)
	assertUnconsentedPublication(t, state)
	pending := inspectTaskRunWorkflow(t, fixture, taskID)
	must.NotNil(pending.Pending)
	is.Equal("publication_consent", pending.Pending.Kind)
	for _, fact := range []string{"PUBLICATION", "PUBLICATION COMMIT", aCompletion().CommitSubject, "FLOW", "DESTINATION", "EFFECTS"} {
		is.Contains(stderr, fact)
	}
	_, item := fixture.loadFinalTask(taskID)
	is.Equal(taskmodel.StatusInProgress, item.Status)
	is.Empty(item.OrpheusMetadata().PRURL)
}

func TestIntegrationWorkflowTaskReviewAgentOperationalFailureCapturesOnlyStartedUsage(t *testing.T) {
	runtimeErr := errors.New("exit status 7")
	signaled := checkExit(-1)
	for _, tt := range []struct {
		name        string
		outcome     semanticAgentOutcome
		cause       error
		started     bool
		interrupted bool
	}{
		{name: "runtime failure after reporting", outcome: semanticAgentOutcome{err: runtimeErr, findings: []taskstate.ReviewFinding{aBlockingFinding()}}, cause: runtimeErr, started: true},
		{name: "signal after approval", outcome: semanticAgentOutcome{err: signaled, runCommands: func(opts cli.CommandOptions) error {
			return recordThreadFixture(opts, "Retain this note despite the signal.")
		}}, cause: signaled, started: true, interrupted: true},
		{name: "canceled", outcome: semanticAgentOutcome{err: context.Canceled}, cause: context.Canceled, started: true},
		{name: "start failure", outcome: semanticAgentOutcome{startFailure: &agentexec.StartError{Err: context.Canceled}}, cause: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			fixture.reviewers(tt.outcome)
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "review"}}})
			captures := 0
			fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				captures++
				return aCapturedPiUsage()
			}

			_, _, err := fixture.runError("", "task", "run", taskID)

			require.ErrorIs(t, err, tt.cause)
			assert.ErrorContains(t, err, "run agent_review step \"review\"")
			loaded, task := fixture.loadFinalTask(taskID)
			require.Len(t, loaded.Runs, 1, "a failed reviewer cannot trigger repair")
			require.Len(t, loaded.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			if len(tt.outcome.findings) > 0 {
				assert.Contains(t, readThreadFixture(t, fixture, taskID).Comments[0].Body, aBlockingFinding().Title)
			} else {
				assert.Empty(t, loaded.Reviews[0].Findings)
			}
			assert.Equal(t, "agent_review", loaded.Reviews[0].Steps[0].Kind)
			execution := loaded.Reviews[0].Steps[0].Execution
			require.NotNil(t, execution)
			if tt.interrupted {
				assert.Equal(t, taskstate.RunStatusInterrupted, execution.Status)
				step := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1", "--step", "1")
				assert.Equal(t, "approve", step["verdict"].(map[string]any)["decision"])
				assert.Equal(t, "interrupted", step["result"].(map[string]any)["kind"])
				assert.Equal(t, "Retain this note despite the signal.", readThreadFixture(t, fixture, taskID).Comments[0].Body)
			} else {
				assert.Equal(t, taskstate.RunStatusFailed, execution.Status)
			}
			if tt.started {
				assert.Equal(t, 1, captures)
				assert.Equal(t, aCapturedPiUsage().Usage, execution.Usage)
			} else {
				assert.Zero(t, captures)
				assert.Nil(t, execution.Usage)
				assert.Equal(t, taskstate.UsageCaptureUnknown, execution.UsageCapture.Status)
			}
			assertTaskNotPublished(t, loaded, task)
		})
	}
}
