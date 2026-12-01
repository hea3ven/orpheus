//go:build integration

package cli_test

import (
	"fmt"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowFailedCheckDowngradeContinuesToManualReview(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	capturedCommit := checkout.head
	const checkName = "unit"
	const checkCommand = "run-unit-tests"
	const checkOutput = "TestLegacyFilter: optional index unavailable"
	const reason = "The legacy index is out of scope for this change."
	fixture.configureReviewPipeline("standard", []review.Step{
		{Kind: review.KindCheck, Name: checkName, Command: checkCommand},
		{Kind: review.KindManual, Name: "inspect"},
	})
	fixture.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
		require.Equal(t, checkCommand, opts.Step.Command)
		require.Equal(t, checkout.dir, opts.Workdir, "the check runs in the implemented checkout")
		if _, err := fmt.Fprintln(opts.Stderr, checkOutput); err != nil {
			return nil, err
		}
		code := 7
		return &code, checkExit(code)
	}

	stdout, stderr, err := fixture.executeWithInput("d\n"+reason+"\n", "task", "run", taskID)

	require.NoError(t, err, "task run; stderr: %s", stderr)
	assert.Contains(t, stderr, checkOutput)
	assert.Contains(t, stderr, `Check "unit" failed`)
	assert.Contains(t, stderr, "Downgrade reason")
	assert.NotContains(t, stdout, "Review passed")
	view := inspectTaskRunWorkflow(t, fixture, taskID)
	requirePendingManualReview(t, view)
	require.NotNil(t, view.Revision)
	assert.Equal(t, capturedCommit, view.Revision.Code.Commit)
	assert.Nil(t, view.Publication)
	assert.Nil(t, view.Published)

	state, item := fixture.loadFinalTask(taskID)
	require.Len(t, state.Reviews, 1)
	assessment := state.Reviews[0]
	assert.Equal(t, taskstate.ReviewStatusWaitingForManual, assessment.Status)
	require.Len(t, assessment.Steps, 2)
	check, manual := assessment.Steps[0], assessment.Steps[1]
	assert.Equal(t, checkName, check.Name)
	require.NotNil(t, check.ExitCode)
	assert.Equal(t, 7, *check.ExitCode, "the disposition does not rewrite the failed check")
	assert.Equal(t, "inspect", manual.Name)
	require.NotNil(t, view.Step)
	assert.Equal(t, 2, view.Step.Number, "the manual assessment follows the failed check")
	require.Len(t, assessment.Findings, 1)
	finding := assessment.Findings[0]
	assert.Equal(t, checkName, finding.Step)
	assert.Equal(t, taskstate.FindingTypeBlocking, finding.ReportedType)
	assert.Equal(t, taskstate.FindingTypeAdvisory, finding.Type)
	assert.Equal(t, reason, finding.DowngradeReason)
	assertTaskNotPublished(t, state, item)
}
