//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	is.Contains(stderr, "    ✗ Failed to start\n      Retry with: orpheus task run "+taskID+"\n")
	is.NotContains(stderr, "Failed to start (")
	is.NotContains(stderr, "Failed with exit code")
	is.NotContains(stderr, "✓ Passed")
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
	is.Contains(stderr, "  Failed check: unit (exit code 7)\n")
	is.Contains(stderr, "  ✗ Finding 1 kept as blocker\n")
	is.Empty(extractStepHeadings(stderr))
	is.NotContains(stderr, "✓ Passed")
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
	is.Contains(firstStderr, "    ✗ Failed with exit code 7 (")
	is.Contains(firstStderr, "    ! Decision input unavailable\n      Resume with: orpheus task run "+taskID+"\n")
	is.NotContains(firstStderr, "✓ Passed")

	recoveryStdout, recoveryStderr := fixture.run("d\nStrict failure accepted.\n", "task", "run", taskID)

	is.NotContains(recoveryStdout, "strict pipeline", "the completed native check is not rerun")
	is.NotContains(recoveryStdout, "default pipeline")
	is.Contains(recoveryStdout, "Review passed for "+taskID)
	is.Contains(recoveryStderr, "Resuming review attempt 1 at automated blocker decision for step \"strict\".")
	is.Contains(recoveryStderr, "  Failed check: strict (exit code 7)\n")
	is.Contains(recoveryStderr, "  ! Finding 1 downgraded to advisory: Strict failure accepted.\n")
	is.Equal(1, strings.Count(recoveryStderr, "Strict failure accepted."))
	is.Empty(extractStepHeadings(recoveryStderr))
	is.NotContains(recoveryStderr, "✓ Passed")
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
	allReceipts := []string{
		"Kept as blocker",
		"Downgraded to advisory:",
		"Waived:",
		"Decision paused",
		"Decision input unavailable",
		"Decision canceled",
		"✓ Passed",
	}
	for _, test := range []struct {
		name, input               string
		manual, keep, interrupted bool
		noninteractive, cancel    bool
		wantErr                   error
		wantType                  taskstate.FindingType
		wantMarker                string
		waiver, downgrade, prompt string
	}{
		{name: "keep EOF", input: "k", interrupted: true, wantType: taskstate.FindingTypeBlocking, wantMarker: "Decision input unavailable", prompt: "Decision for finding 1"},
		{name: "keep", input: "k\n", keep: true, wantType: taskstate.FindingTypeBlocking, wantMarker: "Kept as blocker", prompt: "Decision for finding 1"},
		{name: "downgrade EOF", input: "d\nFalse positive for this task.", interrupted: true, wantType: taskstate.FindingTypeBlocking, wantMarker: "Decision input unavailable", prompt: "Downgrade reason"},
		{name: "waive EOF", input: "w\nKnown flaky check.", interrupted: true, wantType: taskstate.FindingTypeBlocking, wantMarker: "Decision input unavailable", prompt: "Waiver reason"},
		{name: "downgrade continues", input: "d\nFalse positive for this task.\na\n", manual: true, wantType: taskstate.FindingTypeAdvisory, wantMarker: "Downgraded to advisory:", downgrade: "False positive for this task.", prompt: "Downgrade reason"},
		{name: "waiver alias continues", input: "c\nKnown flaky check.\na\n", manual: true, wantType: taskstate.FindingTypeBlocking, wantMarker: "Waived:", waiver: "Known flaky check.", prompt: "Waiver reason"},
		{name: "non-interactive stdin", input: "k\n", noninteractive: true, wantErr: review.ErrInteractionRequired, wantType: taskstate.FindingTypeBlocking, wantMarker: "Decision input unavailable"},
		{name: "cancellation during prompt", input: "k\n", cancel: true, wantErr: context.Canceled, wantType: taskstate.FindingTypeBlocking, wantMarker: "Decision canceled", prompt: "Decision for finding 1"},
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
			if test.noninteractive {
				fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
			}

			fixture.mustExecute("task", "config", "--pipeline", "standard", taskID)
			var stdout, stderr string
			var err error
			if test.cancel {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var outBuf, errBuf bytes.Buffer
				command := cli.NewRootCommandWithOptions(fixture.options)
				command.SetContext(ctx)
				command.SetIn(cancelingAnswer{Reader: strings.NewReader(test.input), cancel: cancel})
				command.SetOut(&outBuf)
				command.SetErr(&errBuf)
				command.SetArgs([]string{"task", "run", taskID})
				err = command.Execute()
				stdout, stderr = outBuf.String(), errBuf.String()
			} else {
				stdout, stderr, err = fixture.runError(test.input, "task", "run", taskID)
			}

			if test.wantErr != nil {
				require.ErrorIs(t, err, test.wantErr)
			} else {
				require.NoError(t, err)
			}
			if test.prompt != "" {
				assert.Contains(t, stderr, test.prompt)
			}
			assert.Contains(t, stderr, "    ✗ Failed with exit code 7 (")
			assert.Contains(t, stderr, test.wantMarker)
			for _, excluded := range allReceipts {
				if excluded == test.wantMarker {
					continue
				}
				assert.NotContains(t, stderr, excluded)
			}
			if test.waiver != "" {
				assert.Contains(t, stderr, "    ! Waived: "+test.waiver+"\n")
				assert.Equal(t, 1, strings.Count(stderr, test.waiver))
			}
			if test.downgrade != "" {
				assert.Contains(t, stderr, "    ! Downgraded to advisory: "+test.downgrade+"\n")
				assert.Equal(t, 1, strings.Count(stderr, test.downgrade))
			}
			if test.interrupted || test.noninteractive || test.cancel {
				assert.Contains(t, stderr, "      Resume with: orpheus task run "+taskID+"\n")
			}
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
			switch {
			case test.cancel:
				assert.Equal(t, taskstate.ReviewStatusFailed, latest.Status)
				assertTaskNotPublished(t, state, fixture.backend.tasks[taskID])
			case test.interrupted || test.noninteractive:
				assert.Equal(t, taskstate.ReviewStatusWaitingForAutomatedDecision, latest.Status)
				assert.False(t, latest.AutomatedBlockerDecisionKept)
				assertTaskNotPublished(t, state, fixture.backend.tasks[taskID])
			case test.keep:
				assert.Empty(t, stdout)
				assert.Equal(t, taskstate.ReviewStatusBlocked, latest.Status)
				assert.True(t, latest.AutomatedBlockerDecisionKept)
				require.Len(t, state.Runs, 2)
				assert.Equal(t, 2, latest.Findings[0].TargetedByRunAttempt)
				assert.Empty(t, taskstate.FinalizationFacts(state).Commit)
			default:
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
	is.Contains(stderr, "    ✓ Passed (")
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
	is.Contains(stderr, "  Failed check: unit (exit code 7)\n")
	is.Contains(stderr, "  ! Decision input unavailable\n    Resume with: orpheus task run "+taskID+"\n")
	is.Empty(extractStepHeadings(stderr))
	is.NotContains(stderr, "Failed with exit code")
	is.NotContains(stderr, "✓ Passed")
	resumed, item := fixture.loadFinalTask(taskID)
	must.Len(resumed.Reviews, 1)
	is.Equal(latest, resumed.Reviews[0], "EOF on resume preserves the failed check and its exact finding")
	must.Len(resumed.Runs, 1)
	is.Zero(resumed.Reviews[0].Findings[0].TargetedByRunAttempt)
	is.Equal([]string{check}, script.checkCalls)
	assertTaskNotPublished(t, resumed, item)
}

type delayedInputReader struct {
	delay time.Duration
	inner io.Reader
	slept bool
}

func (r *delayedInputReader) Read(p []byte) (int, error) {
	if !r.slept && r.delay > 0 {
		r.slept = true
		time.Sleep(r.delay)
	}
	return r.inner.Read(p)
}

func TestIntegrationWorkflowTaskReviewCheckDurationExcludesUnrelatedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID, _ := f.withCapturedImplementation()
		f.configureReviewPipeline("standard", []review.Step{
			{Kind: review.KindCheck, Name: "first", Command: "timed-pass"},
			{Kind: review.KindCheck, Name: "second", Command: "timed-fail"},
		})

		baseCapture := f.options.Dependencies.ReviewEffects.CaptureCandidate
		f.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
			time.Sleep(4 * time.Second)
			check, err := baseCapture(ctx, dir, candidate, logger, attrs...)
			if err != nil {
				return nil, err
			}
			return func() error {
				time.Sleep(3 * time.Second)
				return check()
			}, nil
		}
		f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
			if opts.Step.Command == "timed-pass" {
				time.Sleep(12 * time.Second)
				return fixtureExitCode(0), nil
			}
			time.Sleep(8 * time.Second)
			return fixtureExitCode(7), checkExit(7)
		}

		var stderr1 bytes.Buffer
		command := cli.NewRootCommandWithOptions(f.options)
		command.SetIn(&delayedInputReader{delay: 20 * time.Second, inner: strings.NewReader("p\n")})
		command.SetOut(io.Discard)
		command.SetErr(&stderr1)
		command.SetArgs([]string{"task", "run", taskID})
		require.NoError(t, command.Execute())

		out1 := stderr1.String()
		assert.Contains(t, out1, "    ✓ Passed (12s)\n")
		assert.Contains(t, out1, "    ✗ Failed with exit code 7 (8s)\n")
		assert.NotContains(t, out1, "(15s)")
		assert.NotContains(t, out1, "(19s)")
		assert.NotContains(t, out1, "(28s)")

		// Resuming the paused decision must not time operator wait or the prior check.
		var stderr2 bytes.Buffer
		resumeCmd := cli.NewRootCommandWithOptions(f.options)
		resumeCmd.SetIn(&delayedInputReader{delay: 15 * time.Second, inner: strings.NewReader("w\nKnown flaky.\n")})
		resumeCmd.SetOut(io.Discard)
		resumeCmd.SetErr(&stderr2)
		resumeCmd.SetArgs([]string{"task", "run", taskID})
		require.NoError(t, resumeCmd.Execute())

		out2 := stderr2.String()
		assert.Contains(t, out2, "  Failed check: second (exit code 7)\n")
		assert.Contains(t, out2, "  ! Finding 1 waived: Known flaky.\n")
		assert.NotContains(t, out2, "(15s)")
		assert.NotContains(t, out2, "(8s)")
		assert.NotContains(t, out2, "(<1s)")
	})
}

func TestIntegrationWorkflowTaskReviewSignalTerminatedCheckReportsSignalNotNegativeExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID, _ := f.withCapturedImplementation()
		f.configureReviewPipeline("standard", []review.Step{
			{Kind: review.KindCheck, Name: "unit", Command: "signal-killed"},
		})

		calls := 0
		f.options.Dependencies.ReviewEffects.RunCommand = func(review.CommandOptions) (*int, error) {
			calls++
			time.Sleep(6 * time.Second)
			return fixtureExitCode(-1), checkExit(-1)
		}

		_, stderr1 := f.run("p\n", "task", "run", taskID)
		assert.Equal(t, 1, calls)
		assert.Contains(t, stderr1, "    ✗ Terminated by signal (6s)\n")
		assert.NotContains(t, stderr1, "exit code -1")
		assert.NotContains(t, stderr1, "Failed with exit code")

		_, stderr2 := f.run("w\nExternal OOM killer.\n", "task", "run", taskID)
		assert.Equal(t, 1, calls)
		assert.Contains(t, stderr2, "  Failed check: unit (terminated by signal)\n")
		assert.Contains(t, stderr2, "  ! Finding 1 waived: External OOM killer.\n")
		assert.NotContains(t, stderr2, "exit code -1")
		assert.NotContains(t, stderr2, "(6s)")
		assert.NotContains(t, stderr2, "(<1s)")
		assert.NotContains(t, stderr2, "✓ Passed")

		saved, _ := f.loadFinalTask(taskID)
		latest, ok := taskstate.LatestReview(saved)
		require.True(t, ok)
		assert.Equal(t, taskstate.ReviewStatusPassed, latest.Status)
		require.Len(t, latest.Steps, 1)
		assert.Equal(t, fixtureExitCode(-1), latest.Steps[0].ExitCode)
		require.Len(t, latest.Findings, 1)
		assert.Equal(t, "External OOM killer.", latest.Findings[0].Waiver)
	})
}

func TestIntegrationWorkflowTaskReviewMultipleCheckBlockersIdentifyFindingsOnlyAfterSave(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := f.withCapturedImplementation()
	f.configureReviewPipeline("standard", []review.Step{
		{Kind: review.KindCheck, Name: "unit", Command: "must-not-run"},
	})

	stateBefore, _ := f.loadFinalTask(taskID)
	output, ok := stateBefore.Work.ActiveWorkflow().LatestOutput()
	require.True(t, ok)
	destination := &work.Destination{Remote: "origin", Branch: "main", Commit: checkout.initial}
	attempt, err := f.taskStore.SeedReview("alpha", taskID, review.Reservation{
		Pipeline: "standard",
		Contract: work.ReviewContract{PipelineKey: "standard", Slots: []work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "unit"}}},
		Scope:    work.ReviewScope{Requirements: "Check both blockers.", Output: output, Destination: destination},
	})
	require.NoError(t, err)
	_, err = f.taskStore.ObserveStep("alpha", taskID, attempt.Attempt, review.StepObservation{
		Address:  attempt.Address,
		Kind:     taskstate.ReviewStepKindCheck,
		Name:     "unit",
		ExitCode: fixtureExitCode(7),
		Findings: []taskstate.ReviewFinding{
			{Type: taskstate.FindingTypeBlocking, Step: "unit", Title: "Lint check failed", Description: "First issue."},
			{Type: taskstate.FindingTypeBlocking, Step: "unit", Title: "Format check failed", Description: "Second issue."},
		},
	})
	require.NoError(t, err)

	saveErr := errors.New("disposition save failed")
	f.rejectWorkWrite(taskID, saveErr, func(w *work.Workflow) bool {
		p, ok := w.LastPhase().(*work.ReviewPhase)
		if !ok || len(p.Steps) == 0 {
			return false
		}
		check, ok := p.Steps[0].(*work.CheckStep)
		return ok && len(check.Findings) == 2 && len(check.Findings[0].Dispositions) > 1
	})
	_, failedStderr, err := f.runError("w\nPre-existing lint.\nd\nFormatting only.\n", "task", "run", taskID)
	require.ErrorIs(t, err, saveErr)
	assert.NotContains(t, failedStderr, "Finding 1 waived")
	assert.NotContains(t, failedStderr, "Finding 2 downgraded")

	afterReject, item := f.loadFinalTask(taskID)
	latestReject, ok := taskstate.LatestReview(afterReject)
	require.True(t, ok)
	assert.Equal(t, taskstate.ReviewStatusWaitingForAutomatedDecision, latestReject.Status)
	require.Len(t, latestReject.Findings, 2)
	assert.Empty(t, latestReject.Findings[0].Waiver)
	assert.Empty(t, latestReject.Findings[1].DowngradeReason)
	assertTaskNotPublished(t, afterReject, item)

	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	_, stderr := f.run("w\nPre-existing lint.\nd\nFormatting only.\n", "task", "run", taskID)
	assert.Contains(t, stderr, "  Failed check: unit (exit code 7)\n")
	assert.Contains(t, stderr, "  ! Finding 1 waived: Pre-existing lint.\n  ! Finding 2 downgraded to advisory: Formatting only.\n")
	assert.Equal(t, 1, strings.Count(stderr, "Pre-existing lint."))
	assert.Equal(t, 1, strings.Count(stderr, "Formatting only."))
	assert.NotContains(t, stderr, "✓ Passed")

	afterSave, _ := f.loadFinalTask(taskID)
	latestSaved, ok := taskstate.LatestReview(afterSave)
	require.True(t, ok)
	assert.Equal(t, taskstate.ReviewStatusPassed, latestSaved.Status)
	require.Len(t, latestSaved.Findings, 2)
	assert.Equal(t, "Pre-existing lint.", latestSaved.Findings[0].Waiver)
	assert.Equal(t, taskstate.FindingTypeAdvisory, latestSaved.Findings[1].Type)
	assert.Equal(t, "Formatting only.", latestSaved.Findings[1].DowngradeReason)
}
