//go:build integration

package cli_test

import (
	"errors"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestIntegrationWorkflowTaskReviewCheckBlockerReasonEOFRecordsInterrupted(t *testing.T) {
	tests := []struct {
		name  string
		input string
		label string
	}{
		{name: "downgrade", input: "d\n", label: "Downgrade reason"},
		{name: "waive", input: "w\n", label: "Waiver reason"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()

			check := fixture.withReviewCommands().check("check", checkResult{code: 7})
			fixture.pipelines("standard", map[string][]map[string]any{
				"standard": []map[string]any{{"kind": "check", "name": "unit", "command": check}},
			})

			fixture.mustExecute("task", "config", "--pipeline", "standard", taskID)
			stdout, stderr := fixture.run(test.input, "task", "run", taskID)

			is.Empty(stdout)
			is.Contains(stderr, test.label)
			is.Contains(stderr, "Automated blocker decisions for "+taskID+" were interrupted")
			is.NotContains(stderr, "Review blocked for "+taskID+" by check \"unit\".")

			state, _ := fixture.loadFinalTask(taskID)
			latest, ok := taskstate.LatestReview(state)
			must.True(ok)
			is.Equal(taskstate.ReviewStatusWaitingForAutomatedDecision, latest.Status)
			is.True(latest.AutomatedBlockerDecisionInterrupted)
			is.False(latest.AutomatedBlockerDecisionKept)
			must.Len(latest.Findings, 1)
			is.Equal(taskstate.FindingTypeBlocking, latest.Findings[0].Type)
			is.Empty(latest.Findings[0].DowngradeReason)
			is.Empty(latest.Findings[0].Waiver)
			is.Empty(taskstate.FinalizationFacts(state).Commit)
		})
	}
}

func TestIntegrationWorkflowTaskReviewCheckStartFailureMarksOperationalFailure(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.withReviewCommands().check("definitely-missing-orpheus-check", checkResult{err: errors.New("executable not found")})
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": []map[string]any{
			{"kind": "check", "name": "missing", "command": "definitely-missing-orpheus-check"},
		},
	})

	fixture.mustExecute("task", "config", "--pipeline", "standard", taskID)
	holdMutationLock(t, fixture.paths)
	stdout, stderr, err := fixture.runError("", "task", "run", taskID)

	must.Error(err)
	is.Empty(stdout)
	is.Contains(stderr, "-- STEP: missing (check) --")
	is.ErrorContains(err, "start check step \"missing\"")

	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusFailed, latest.Status)
	must.Len(latest.Steps, 1)
	is.Nil(latest.Steps[0].ExitCode)
	is.Empty(latest.Findings)
}

func TestIntegrationWorkflowTaskRunRecoversHardStoppedAutomatedBlockerDecision(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "check", "name": "unit", "command": "must-not-run"}},
	})

	// A hard stop can leave the check result recorded but no pause or answer.
	stateStore := fixture.taskStore
	state, _ := fixture.loadFinalTask(taskID)
	workflow := state.Work.ActiveWorkflow()
	output, ok := workflow.LatestOutput()
	must.True(ok)
	destination := &work.Destination{Remote: "origin", Branch: "main", Commit: checkout.initial}
	reviewAttempt, err := stateStore.SeedReview("alpha", taskID, review.Reservation{
		Pipeline: "standard",
		Contract: work.ReviewContract{PipelineKey: "standard", Slots: []work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "unit"}}},
		Scope:    work.ReviewScope{Requirements: "Make the requested change.", Output: output, Destination: destination},
	})
	must.NoError(err)
	_, err = stateStore.ObserveStep("alpha", taskID, reviewAttempt.Attempt, review.StepObservation{Address: reviewAttempt.Address, Kind: taskstate.ReviewStepKindCheck, Name: "unit", ExitCode: fixtureExitCode(7), Findings: []taskstate.ReviewFinding{{Type: taskstate.FindingTypeBlocking, Step: "unit", Title: "Check \"unit\" failed", Description: "Fix the failing check."}}})
	must.NoError(err)
	fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true})

	stdout, stderr := fixture.run("k\n", "task", "run", taskID)

	is.Empty(stdout)
	is.Contains(stderr, "Resuming review attempt 1 at automated blocker decision")
	is.Contains(stderr, "Finding 1:")
	is.NotContains(stderr, "== Agent run: implementation")
	is.Len(fixture.agent.launches, 2)

	state, _ = fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	must.Len(state.Reviews, 1)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusBlocked, latest.Status)
	is.True(latest.AutomatedBlockerDecisionKept)
	is.False(latest.AutomatedBlockerDecisionInterrupted)
	must.Len(latest.Findings, 1)
	is.Equal(taskstate.FindingTypeBlocking, latest.Findings[0].Type)
	is.Equal(2, latest.Findings[0].TargetedByRunAttempt)
}

func TestIntegrationWorkflowTaskReviewInterruptedAutomatedBlockerRecoveryReusesRecordedPipeline(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	defaultCheck := "must-not-run"
	strictCheck := fixture.withReviewCommands().check("strict", checkResult{code: 7, stdout: "strict pipeline\n"})
	fixture.pipelines("default", map[string][]map[string]any{
		"default": {{"kind": "check", "name": "default", "command": defaultCheck}},
		"strict":  {{"kind": "check", "name": "strict", "command": strictCheck}},
	})

	fixture.mustExecute("repo", "config", "set", "alpha", "review-pipeline", "default")
	fixture.mustExecute("task", "config", "--pipeline", "strict", taskID)
	firstStdout, firstStderr := fixture.run("", "task", "run", taskID)
	is.Contains(firstStdout, "strict pipeline")
	is.NotContains(firstStdout, "default pipeline")
	is.Contains(firstStderr, "Automated blocker decisions for "+taskID+" were interrupted")

	recoveryStdout, recoveryStderr := fixture.run("d\nStrict failure accepted.\n", "task", "run", taskID)

	is.NotContains(recoveryStdout, "strict pipeline", "the completed native check is not rerun")
	is.NotContains(recoveryStdout, "default pipeline")
	is.Contains(recoveryStdout, "Review passed for "+taskID)
	is.Contains(recoveryStderr, "Resuming review attempt 1 at automated blocker decision for step \"strict\".")
	is.Contains(recoveryStderr, "Finding 1:")
	is.Contains(recoveryStderr, "Title: Check \"strict\" failed")
	is.Contains(recoveryStderr, "-- STEP: strict (check) --")
	is.NotContains(recoveryStderr, "-- STEP: default (check) --")

	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Reviews, 1)
	is.Equal("strict", state.Reviews[0].Pipeline)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.Equal("strict", latest.Pipeline)
	must.Len(latest.Findings, 1)
	is.Equal(taskstate.FindingTypeAdvisory, latest.Findings[0].Type)
	is.Equal("Strict failure accepted.", latest.Findings[0].DowngradeReason)
}

func TestIntegrationWorkflowTaskReviewCheckDecisionsPersistDispositionAndContinuePipeline(t *testing.T) {
	for _, test := range []struct {
		name, input               string
		manual, keep, interrupted bool
		wantType                  taskstate.FindingType
		waiver, downgrade, prompt string
	}{
		{name: "keep EOF", input: "k", interrupted: true, wantType: taskstate.FindingTypeBlocking, prompt: "Decision for finding 1"},
		{name: "keep", input: "k\n", keep: true, wantType: taskstate.FindingTypeBlocking, prompt: "Decision for finding 1"},
		{name: "downgrade EOF", input: "d\nFalse positive for this task.", interrupted: true, wantType: taskstate.FindingTypeBlocking, prompt: "Downgrade reason"},
		{name: "waive EOF", input: "w\nKnown flaky check.", interrupted: true, wantType: taskstate.FindingTypeBlocking, prompt: "Waiver reason"},
		{name: "downgrade continues", input: "d\nFalse positive for this task.\na\n", manual: true, wantType: taskstate.FindingTypeAdvisory, downgrade: "False positive for this task.", prompt: "Downgrade reason"},
		{name: "waiver alias continues", input: "c\nKnown flaky check.\na\n", manual: true, wantType: taskstate.FindingTypeBlocking, waiver: "Known flaky check.", prompt: "Waiver reason"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			check := fixture.withReviewCommands().check("check", checkResult{code: 7})
			steps := []map[string]any{{"kind": "check", "name": "unit", "command": check}}
			if test.manual {
				steps = append(steps, map[string]any{"kind": "manual", "name": "approval"})
			}
			fixture.pipelines("standard", map[string][]map[string]any{"standard": steps})
			if test.keep {
				fixture.repairExitsWithoutCompletion()
				// Continuing in the dedicated checkout needs no shared Git setup.
				holdMutationLock(t, fixture.paths)
			}

			fixture.mustExecute("task", "config", "--pipeline", "standard", taskID)
			stdout, stderr := fixture.run(test.input, "task", "run", taskID)

			assert.Contains(t, stderr, test.prompt)
			if !test.interrupted {
				assert.NotContains(t, stderr, "Automated blocker decisions for "+taskID+" were interrupted")
			}
			state, _ := fixture.loadFinalTask(taskID)
			latest, ok := taskstate.LatestReview(state)
			require.True(t, ok)
			require.Len(t, latest.Findings, 1)
			assert.Equal(t, test.wantType, latest.Findings[0].Type)
			assert.Equal(t, test.downgrade, latest.Findings[0].DowngradeReason)
			assert.Equal(t, test.waiver, latest.Findings[0].Waiver)
			assert.Equal(t, test.interrupted, latest.AutomatedBlockerDecisionInterrupted)
			if test.interrupted {
				assert.Equal(t, taskstate.ReviewStatusWaitingForAutomatedDecision, latest.Status)
				assert.False(t, latest.AutomatedBlockerDecisionKept)
				assertTaskNotPublished(t, state, fixture.backend.tasks[taskID])
			} else if test.keep {
				assert.Empty(t, stdout)
				assert.Equal(t, taskstate.ReviewStatusBlocked, latest.Status)
				assert.True(t, latest.AutomatedBlockerDecisionKept)
				require.Len(t, state.Runs, 2)
				assert.Equal(t, 2, latest.Findings[0].TargetedByRunAttempt)
				assert.Empty(t, taskstate.FinalizationFacts(state).Commit)
			} else {
				assert.Equal(t, taskstate.ReviewStatusPassed, latest.Status)
				assert.Contains(t, stdout, "Review passed for "+taskID)
				assertPRDelivered(t, state)
				assertCheckException(t, fixture, taskID, test.waiver, test.downgrade)
				if test.manual {
					assert.Contains(t, stderr, "-- STEP: approval (manual)")
				}
			}
		})
	}
}

func assertCheckException(t *testing.T, f *taskWorkflowFixture, id, waiver, downgrade string) {
	t.Helper()
	kind, reason := "waive", waiver
	if downgrade != "" {
		kind, reason = "downgrade", downgrade
	}
	step := readReviewInspectionJSON(t, f.workflowFixture, id, "1", "--step", "1")
	decision := reviewInspectionArray(t, step, "check_decisions", 1)[0].(map[string]any)
	assert.Equal(t, kind, decision["kind"])
	assert.Equal(t, reason, decision["reason"])
	assert.NotEmpty(t, decision["at"])
	assert.NotContains(t, step, "findings")
	plain, _ := f.mustExecute("task", "show", "review", id, "1", "--step", "1")
	assert.Contains(t, plain, "Check decision: "+kind)
	assert.Contains(t, plain, "Reason: "+reason)
}

func TestIntegrationWorkflowTaskReviewPassingCheckContinuesToManualStep(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	script := fixture.withReviewCommands()
	check := script.check("check", checkResult{stdout: "check stdout 1 unit\n", stderr: "check stderr review\n"})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "unit", "command": check}, {"kind": "manual", "name": "approval"}}})

	fixture.mustExecute("task", "config", "--pipeline", "standard", taskID)
	stdout, stderr := fixture.run("a\n", "task", "run", taskID)

	is.Contains(stdout, "check stdout 1 unit")
	is.Contains(stdout, "Review passed for "+taskID)
	is.Contains(stderr, "-- STEP: unit (check) --")
	is.Contains(stderr, "-- STEP: approval (manual)")
	is.Contains(stderr, "check stderr review")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	must.Len(latest.Steps, 2)
	is.Equal("unit", latest.Steps[0].Name)
	must.NotNil(latest.Steps[0].ExitCode)
	is.Equal(0, *latest.Steps[0].ExitCode)
	is.Equal("approval", latest.Steps[1].Name)
	is.Empty(latest.Findings)
}

func TestIntegrationWorkflowTaskReviewNonZeroCheckRecordsBlockingFindingAndStops(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	script := fixture.withReviewCommands()
	check := script.check("check", checkResult{code: 7, stdout: "failing check output\n"})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "unit", "command": check}, {"kind": "manual", "name": "approval"}}})

	fixture.mustExecute("task", "config", "--pipeline", "standard", taskID)
	stdout, stderr := fixture.run("", "task", "run", taskID)

	is.Contains(stdout, "failing check output")
	is.Contains(stderr, "-- STEP: unit (check) --")
	is.Contains(stderr, "Automated blocker decisions for "+taskID+" were interrupted")
	is.NotContains(stderr, "Review blocked for "+taskID+" by check \"unit\".")
	is.NotContains(stderr, "Review action")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusWaitingForAutomatedDecision, latest.Status)
	is.True(latest.AutomatedBlockerDecisionInterrupted)
	must.Len(latest.Steps, 1)
	must.NotNil(latest.Steps[0].ExitCode)
	is.Equal(7, *latest.Steps[0].ExitCode)
	must.Len(latest.Findings, 1)
	is.Equal(taskstate.FindingTypeBlocking, latest.Findings[0].Type)
	is.Equal("unit", latest.Findings[0].Step)
	read := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1")
	failed := reviewInspectionArray(t, read, "steps", 1)[0].(map[string]any)
	is.Equal("unit", failed["name"])
	is.Equal(`"check"`, failed["command"])
	is.Equal(float64(7), failed["exit_code"])
	is.Equal("failed", failed["outcome"])
	threads, _ := fixture.mustExecute("task", "show", "thread", taskID, "--json")
	is.JSONEq(`[]`, threads)
	is.Empty(taskstate.FinalizationFacts(state).Commit)

	_, stderr = fixture.run("", "task", "run", taskID)
	is.Contains(stderr, "Automated blocker decisions for "+taskID+" were interrupted")
	resumed, item := fixture.loadFinalTask(taskID)
	must.Len(resumed.Reviews, 1)
	is.Equal(latest, resumed.Reviews[0], "EOF on resume preserves the failed check and its exact finding")
	must.Len(resumed.Runs, 1)
	is.Zero(resumed.Reviews[0].Findings[0].TargetedByRunAttempt)
	is.Equal([]string{check}, script.checkCalls)
	assertTaskNotPublished(t, resumed, item)
}
