//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewProcessRecoveryKeepsThreadsAndUnverifiedVerdict(t *testing.T) {
	for _, test := range []struct {
		name       string
		liveness   agentexec.ProcessLiveness
		wantStatus taskstate.ReviewStatus
		guidance   string
	}{
		{"absent", agentexec.ProcessAbsent, taskstate.ReviewStatusFailed, "candidate may contain reviewer mutations"},
		{"live", agentexec.ProcessLive, taskstate.ReviewStatusRunning, "still active"},
		{"unknown", agentexec.ProcessUnknown, taskstate.ReviewStatusRunning, "process state unverifiable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout := fixture.withCapturedImplementation()
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
			// Orpheus stopped after the reviewer reported a finding, before it
			// recorded a process result. Model that persisted checkpoint.
			initialState, _ := fixture.loadFinalTask(taskID)
			output, ok := initialState.Work.ActiveWorkflow().LatestOutput()
			require.True(t, ok)
			attempt, err := fixture.taskStore.SeedReview("alpha", taskID, review.Reservation{
				Pipeline: "standard",
				Contract: work.ReviewContract{PipelineKey: "standard", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "ai-review"}}},
				Scope:    work.ReviewScope{Requirements: "Make the requested change.", Output: output, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: checkout.initial}},
			})
			require.NoError(t, err)
			execution := taskstate.AgentExecution{Purpose: taskstate.AgentExecutionPurposeReview, Status: taskstate.RunStatusRunning, Agent: "reviewer", StartedAt: attempt.StartedAt, SupervisorPID: 100, ChildPID: 101}
			started, err := fixture.taskStore.ObserveStep("alpha", taskID, attempt.Attempt, review.StepObservation{Address: attempt.Address, Kind: taskstate.ReviewStepKindAgentReview, Name: "ai-review", Execution: &execution, RequiresVerdict: true})
			require.NoError(t, err)
			actor := started.Steps[len(started.Steps)-1].Address
			runner := phaseexec.Runner{Paths: fixture.paths, Store: workstate.NewStore(fixture.paths), RepositoryID: "alpha", TaskID: taskID}
			var threadID string
			_, err = runner.Commit(context.Background(), review.AgentThreadChange(actor, review.ThreadOpen, "", "Do not repair automatically.", &threadID))
			require.NoError(t, err)
			_, err = runner.Commit(context.Background(), review.VerdictChange(actor, work.VerdictApprove))
			require.NoError(t, err)
			var inspected []int
			fixture.options.Dependencies.ProcessProbe = func(pid int) (agentexec.ProcessLiveness, error) {
				assert.Contains(t, []int{100, 101}, pid)
				inspected = append(inspected, pid)
				return test.liveness, nil
			}
			// Recovery must run even when replacement configuration is invalid.
			fixture.setConfig("reviews", map[string]any{"max_autonomous_review_attempts": 0})

			before, beforeTask := fixture.loadFinalTask(taskID)
			view := inspectTaskRunWorkflow(t, fixture, taskID)
			require.NotNil(t, view.Next.Recovery)
			condition := map[agentexec.ProcessLiveness]string{agentexec.ProcessAbsent: "recoverable", agentexec.ProcessLive: "live", agentexec.ProcessUnknown: "unverifiable"}[test.liveness]
			assert.Equal(t, condition, view.Next.Recovery.Condition)
			if test.liveness == agentexec.ProcessLive {
				assert.Equal(t, "supervisor_pid_live", view.Next.Recovery.Reason)
			}
			assert.Equal(t, "review_active", view.Next.Action)
			if condition == "unverifiable" {
				assert.Contains(t, view.Next.Advice, "is unverifiable")
				assert.Contains(t, view.Next.Advice, "orpheus doctor")
				assert.NotContains(t, view.Next.Advice, "wait for it to finish")
			}
			preserved, preservedTask := fixture.loadFinalTask(taskID)
			assert.Equal(t, before, preserved)
			assert.Equal(t, beforeTask, preservedTask)
			var stdout, stderr string
			if test.liveness == agentexec.ProcessAbsent {
				inspected = nil
				saveAttempts := 0
				receiptErr := errors.New("recovery receipt unavailable")
				fixture.rejectWorkWrite(taskID, receiptErr, func(w *work.Workflow) bool {
					phase, ok := w.LastPhase().(*work.ReviewPhase)
					if !ok || len(phase.Steps) == 0 {
						return false
					}
					step, ok := phase.Steps[0].(*work.AgentReviewStep)
					_, interrupted := step.Execution.Process.(*work.InterruptedProcess)
					if ok && interrupted {
						saveAttempts++
						return true
					}
					return false
				})
				_, _, err := fixture.runError("", "task", "run", taskID)
				require.ErrorIs(t, err, receiptErr)
				assert.Equal(t, 1, saveAttempts, "failed receipt save must not automatically retry persistence")
				probesDuringFailure := len(inspected)
				assert.GreaterOrEqual(t, probesDuringFailure, 2)
				unchanged, _ := fixture.loadFinalTask(taskID)
				assert.Equal(t, before, unchanged, "failed receipt save must leave running reviewer untouched")
				require.NoError(t, state.SetMemoryDataWriteError(fixture.paths, nil))

				stdout, stderr = fixture.run("", "task", "run", taskID)
				assert.Equal(t, []int{100, 101}, inspected[probesDuringFailure:], "fresh invocation re-probes process facts after receipt failure")
			} else {
				stdout, stderr = fixture.run("", "task", "run", taskID)
			}

			assert.Empty(t, stdout)
			assert.Contains(t, stderr, test.guidance)
			for _, want := range map[agentexec.ProcessLiveness][]string{
				agentexec.ProcessAbsent:  {"! Reviewer ai-review interrupted (", "outcome unknown", "candidate may contain reviewer mutations", "orpheus task dir " + taskID, "git status --short", "git diff", "task show review " + taskID},
				agentexec.ProcessLive:    {"! Reviewer ai-review still active (", "wait for it to finish", "task show review " + taskID},
				agentexec.ProcessUnknown: {"! Reviewer ai-review process state unverifiable (", "orpheus doctor", "task show review " + taskID},
			}[test.liveness] {
				assert.Contains(t, stderr, want)
			}
			assert.NotContains(t, stderr, "✓ Approved")
			assert.NotContains(t, stderr, "↩ Sent back")
			assert.NotContains(t, stderr, "Threads:")
			assert.NotContains(t, stderr, "Captured agent usage")
			loaded, task := fixture.loadFinalTask(taskID)
			require.Len(t, loaded.Reviews, 1)
			latest := loaded.Reviews[0]
			assert.Equal(t, test.wantStatus, latest.Status)
			if test.liveness != agentexec.ProcessAbsent {
				assert.Equal(t, before, loaded, "a live or unverifiable reviewer must remain untouched")
			}
			assert.Equal(t, "Do not repair automatically.", readThreadFixture(t, fixture, taskID).Comments[0].Body)
			assert.Equal(t, work.VerdictApprove, latest.Steps[0].Verdict.Decision)
			assert.Equal(t, test.liveness == agentexec.ProcessAbsent, taskstate.ReviewExecutionInterrupted(latest))
			assert.Len(t, fixture.agent.launches, 1, "only implementation launched")
			assertTaskNotPublished(t, loaded, task)
			if test.liveness == agentexec.ProcessAbsent {
				// Interrupted reviewer loses thread write authority once recovery commits.
				lateOpts := fixture.agent.childOptions(checkout.dir, map[string]string{
					"ORPHEUS_REPO_ID":        "alpha",
					"ORPHEUS_TASK_ID":        taskID,
					"ORPHEUS_WORKTREE":       checkout.dir,
					"ORPHEUS_BRANCH":         checkout.branch,
					"ORPHEUS_WORKFLOW":       strconv.Itoa(actor.Workflow),
					"ORPHEUS_PHASE":          strconv.Itoa(actor.Phase),
					"ORPHEUS_STEP_INDEX":     strconv.Itoa(*actor.Step),
					"ORPHEUS_AGENT_PURPOSE":  "review",
					"ORPHEUS_REVIEW_ATTEMPT": "1",
					"ORPHEUS_REVIEW_STEP":    "ai-review",
				})
				lateOpts.Dependencies.ReadAgentInputFile = func(string) ([]byte, error) {
					return []byte("After recovery"), nil
				}
				_, err := agentSubcommand(lateOpts, "agent", "thread", "reply", threadID, "--body-file", "/fixture/report/late.md")
				require.ErrorContains(t, err, "does not own the active last work")
				afterLate, _ := fixture.loadFinalTask(taskID)
				assert.Equal(t, loaded, afterLate)

				failed := inspectTaskRunWorkflow(t, fixture, taskID)
				assert.Equal(t, "start_review", failed.Next.Action)
				assert.Nil(t, failed.Next.Recovery, "unsuccessful but no longer running")
				assert.Nil(t, failed.Pending)
				history, _ := fixture.run("", "task", "show", "review", taskID)
				assert.Contains(t, history, "Attempt 1: failed")
				assert.NotContains(t, history, "Do not repair automatically.")
				stdout, _ := fixture.run("", "task", "show", "review", taskID, "1", "--step", "1")
				assert.Contains(t, stdout, "Verdict: approve")
				execution := latest.Steps[0].Execution
				interrupted, ok := execution.Process.(*work.InterruptedProcess)
				require.True(t, ok)
				assert.Contains(t, stdout, "Observed: "+interrupted.At.UTC().Format(time.RFC3339))
				for _, field := range []string{"Finished:", "Duration:", "Exit code:"} {
					assert.NotContains(t, stdout, field)
				}
				step := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1", "--step", "1")
				result, ok := step["result"].(map[string]any)
				require.True(t, ok)
				assert.Equal(t, "interrupted", result["kind"])
				assert.Equal(t, interrupted.At.UTC().Format(time.RFC3339Nano), result["observed_at"])
				assert.NotContains(t, result, "finished_at")
				assert.NotContains(t, result, "exit_code")
			}
			_, _, resetErr := fixture.runError("y\n", "task", "reset", taskID)
			afterReset, _ := fixture.loadFinalTask(taskID)
			if test.liveness == agentexec.ProcessAbsent {
				require.NoError(t, resetErr)
				assert.Len(t, afterReset.Work.Workflows, 2)
				assert.Equal(t, loaded.Work.Workflows[0], afterReset.Work.Workflows[0])
				assert.NotNil(t, afterReset.Work.ActiveWorkflow().ResetRequestedAt)
			} else {
				require.ErrorContains(t, resetErr, "cannot reset workflow")
				assert.Equal(t, loaded.Work, afterReset.Work)
			}
			assert.Len(t, fixture.agent.launches, 1, "only implementation launched")
		})
	}
}

func TestIntegrationWorkflowReviewFailedFollowUpCanRetry(t *testing.T) {
	for _, test := range []struct {
		name    string
		outcome semanticAgentOutcome
		status  taskstate.RunStatus
	}{
		{"runtime failure", semanticAgentOutcome{err: errors.New("repair failed")}, taskstate.RunStatusFailed},
		{"cancellation", semanticAgentOutcome{err: context.Canceled}, taskstate.RunStatusFailed},
		{"start failure", semanticAgentOutcome{startFailure: &agentexec.StartError{Err: errors.New("repair did not start")}}, taskstate.RunStatusFailed},
		{"no completion", semanticAgentOutcome{exitWithoutCompletion: true}, taskstate.RunStatusSucceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "initial\n") })
			fixture.captureImplementationBeforeReview(taskID, repo)
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}}})
			fixture.agent.outcomes = append(fixture.agent.outcomes, test.outcome)
			captures := 0
			fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				captures++
				assert.Contains(t, opts.SessionName, taskID)
				return aCapturedPiUsage()
			}

			_, _, err := fixture.runError("b\n", "task", "run", taskID)
			if test.outcome.exitWithoutCompletion {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			failed, _ := fixture.loadFinalTask(taskID)
			require.Len(t, failed.Runs, 2)
			assert.Equal(t, test.status, failed.Runs[1].Status)
			assert.Nil(t, failed.Runs[1].Completion)
			if test.outcome.startFailure != nil {
				assert.Zero(t, captures)
				assert.Nil(t, failed.Runs[1].Execution.Usage)
			} else {
				assert.Equal(t, 1, captures)
				assert.Equal(t, aCapturedPiUsage().Usage, failed.Runs[1].Execution.Usage)
			}
			assert.Equal(t, taskstate.ReviewStatusBlocked, failed.Reviews[0].Status)
			require.NotNil(t, failed.Runs[1].ReviewFollowUp)
			assert.Equal(t, 1, failed.Runs[1].ReviewFollowUp.ReviewAttempt)

			fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "repaired\n") })
			args := []string{"task", "run", taskID}
			if test.outcome.exitWithoutCompletion {
				fixture.pipelines("other", map[string][]map[string]any{
					"standard": {{"kind": "manual", "name": "approval"}},
					"other":    {{"kind": "check", "name": "wrong", "command": "must-not-run"}},
				})
				fixture.mustExecute("task", "config", taskID, "--pipeline", "standard")
				configured, _ := fixture.loadFinalTask(taskID)
				_, _, err := fixture.runError("", "task", "config", taskID, "--pipeline", "typo")
				require.ErrorContains(t, err, "does not match a configured review pipeline")
				retained, _ := fixture.loadFinalTask(taskID)
				require.Len(t, fixture.agent.launches, 2, "pipeline rejection must precede launch")
				assert.Equal(t, configured.Work, retained.Work, "pipeline rejection must precede repair reservation")

				fixture.pipelines("other", map[string][]map[string]any{"other": {{"kind": "check", "name": "wrong", "command": "must-not-run"}}})
				_, _, err = fixture.runError("", args...)
				require.ErrorContains(t, err, `review pipeline "standard" does not match a configured review pipeline`)
				retained, _ = fixture.loadFinalTask(taskID)
				require.Len(t, fixture.agent.launches, 2, "missing configured pipeline must stop the retry")
				assert.Equal(t, configured.Work, retained.Work)

				fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}}})
			}
			stdout, stderr := fixture.run("a\n", args...)

			assert.Contains(t, stdout, "Recorded completion for "+taskID)
			assert.Contains(t, stderr, "◆ PUBLICATION\n")
			retried, _ := fixture.loadFinalTask(taskID)
			require.Len(t, retried.Runs, 3)
			assert.Equal(t, failed.Runs[1], retried.Runs[1])
			require.NotNil(t, retried.Runs[2].ReviewFollowUp)
			assert.Equal(t, 1, retried.Runs[2].ReviewFollowUp.ReviewAttempt)
			assert.Empty(t, retried.Runs[2].ReviewFollowUp.FindingIndexes)
			assert.Equal(t, taskstate.ReviewStatusPassed, retried.Reviews[1].Status)
		})
	}
}

func TestIntegrationWorkflowTaskReviewFollowUpHeaderWriteFailureRecordsStartFailure(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "approval"}}})
	fixture.configureImplementer("followup-header", agent.Profile{Command: "unused-implementer"})

	captures := 0
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		captures++
		return aCapturedPiUsage()
	}
	command := cli.NewRootCommandWithOptions(fixture.options)
	command.SetIn(strings.NewReader("b\nManual blocker\nRepair before approval.\nFix it.\nf\n"))
	command.SetOut(io.Discard)
	command.SetErr(failingOutputWriter{trigger: "Follow-up: R1", err: errors.New("agent header output unavailable")})
	command.SetArgs([]string{"task", "run", taskID})
	err := command.Execute()
	must.Error(err)
	is.ErrorContains(err, "agent header output unavailable")
	is.Len(fixture.agent.launches, 1)
	is.Zero(captures)

	state, _ := fixture.loadFinalTask(taskID)
	must.Len(state.Runs, 2)
	latestRun, ok := taskstate.LatestRun(state)
	must.True(ok)
	is.Equal(taskstate.RunStatusFailed, latestRun.Status)
	must.NotNil(latestRun.ReviewFollowUp)
	must.NotEmpty(state.Events)
	lastEvent := state.Events[len(state.Events)-1]
	is.Equal(taskstate.EventRunStartFailed, lastEvent.Type)
	is.Contains(lastEvent.Error, "agent header output unavailable")
	latestReview, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusBlocked, latestReview.Status)
	is.Equal(latestReview.Attempt, latestRun.ReviewFollowUp.ReviewAttempt)
}

func TestIntegrationWorkflowReviewHeaderFailureDoesNotLaunchOrLosePendingAssessment(t *testing.T) {
	for _, kind := range []string{review.KindManual, review.KindCheck, review.KindAgentReview} {
		t.Run(kind, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, _ := f.withCapturedImplementation()
			step := review.Step{Kind: kind, Name: "inspect"}
			if kind == review.KindCheck {
				step.Command = "lint"
			} else if kind == review.KindAgentReview {
				f.configureAgentProfiles(agent.AgentDefaults{Implementer: "inspector", Reviewer: "inspector"}, map[string]agent.Profile{"inspector": {Command: "reviewer"}})
			}
			f.configureReviewPipeline("standard", []review.Step{step})
			if kind == review.KindManual {
				f.run("q\n", "task", "run", id)
			}
			before, item := f.loadFinalTask(id)
			verifyCalls := 0
			baseCapture := f.options.Dependencies.ReviewEffects.CaptureCandidate
			f.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
				check, err := baseCapture(ctx, dir, candidate, logger, attrs...)
				if err != nil {
					return nil, err
				}
				return func() error {
					verifyCalls++
					return check()
				}, nil
			}
			f.options.Dependencies.ReviewEffects.RunCommand = func(review.CommandOptions) (*int, error) {
				t.Fatal("check ran despite the failed review header")
				return nil, nil
			}
			failure := errors.New("review terminal disconnected")
			writer := failingOutputWriter{trigger: "  ◇ 1/1 · inspect · ", err: failure}
			if kind == review.KindManual {
				f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
					t.Fatal("manual screen opened despite failed step heading write")
					return review.ManualResult{}, nil
				}
			}
			err := f.runWithWriters("a\n", io.Discard, writer, "task", "run", id)
			require.ErrorIs(t, err, failure)
			require.ErrorIs(t, err, review.ErrPresentationUnavailable)
			assert.Equal(t, 0, verifyCalls, "step-heading write failure must not repeat checkout verification")
			after, got := f.loadFinalTask(id)
			assert.Equal(t, item, got)
			assert.Len(t, f.agent.launches, 1, "only the completed implementer was launched")
			if kind == review.KindManual {
				assert.Equal(t, before, after, "the unanswered assessment remains available to the next invocation")

				// The header worked on this invocation, but the assessment frontend failed.
				verifyCalls = 0
				f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
					return review.ManualResult{}, failure
				}
				_, stderr, err := f.runError("", "task", "run", id)
				require.ErrorIs(t, err, failure)
				assert.Equal(t, 1, verifyCalls, "assessment presentation failure after await still verifies checkout once")
				assert.NotContains(t, stderr, "✓ Approved")
				assert.NotContains(t, stderr, "↩ Sent back")
				assert.NotContains(t, stderr, "⏸ Review paused")
				assert.NotContains(t, stderr, "Submitted manual review")
				retained, _ := f.loadFinalTask(id)
				assert.Equal(t, before, retained, "presentation failure must not save a decision or mark the review failed")

				f.options.Dependencies.Terminal.AssessReview = scriptedAssessment
				f.run("a\n", "task", "run", id)
				assert.Equal(t, taskstate.ReviewStatusPassed, loadLatestReview(t, f, id).Status)
				return
			}
			phase := after.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
			assert.Nil(t, phase.ExecutionFailure)
			require.Len(t, phase.Steps, 1)
			if kind == review.KindCheck {
				check := phase.Steps[0].(*work.CheckStep)
				require.NotNil(t, check.StartFailure)
				assert.Contains(t, check.StartFailure.Reason, failure.Error())
				assert.Nil(t, check.Result)
			} else {
				execution := phase.Steps[0].(*work.AgentReviewStep).Execution
				require.IsType(t, &work.StartFailedProcess{}, execution.Process)
				assert.Contains(t, execution.Process.(*work.StartFailedProcess).Reason, failure.Error())
			}
			assert.Equal(t, taskstate.ReviewStatusFailed, loadLatestReview(t, f, id).Status)
		})
	}
}

func TestIntegrationWorkflowReviewProgressWriteFailureStopsBeforeSteps(t *testing.T) {
	t.Run("failed phase heading write stops before review reservation", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.configureReviewPipeline("standard", []review.Step{{Kind: review.KindCheck, Name: "unit", Command: "go test"}})
		checkRan := false
		f.options.Dependencies.ReviewEffects.RunCommand = func(review.CommandOptions) (*int, error) {
			checkRan = true
			return nil, nil
		}

		writeErr := errors.New("stderr closed before review")
		err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "◆ REVIEW", err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, workflow.ErrProgressUnavailable)
		require.ErrorIs(t, err, writeErr)
		assert.False(t, checkRan, "review check must not run after failed phase heading write")
		final, _ := f.loadFinalTask(id)
		assert.Empty(t, final.Reviews, "review phase must not be reserved after failed heading write")
		assert.IsType(t, &work.ImplementationPhase{}, final.Work.ActiveWorkflow().LastPhase())
	})

	t.Run("failed review scope write stops before starting steps and leaves review resumable", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		script := f.withReviewCommands()
		f.configureReviewPipeline("standard", []review.Step{
			{Kind: review.KindCheck, Name: "unit", Command: script.check("unit", checkResult{})},
		})

		writeErr := errors.New("stderr closed before review scope")
		err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "Pipeline: standard", err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, review.ErrPresentationUnavailable)
		require.ErrorIs(t, err, writeErr)
		assert.Empty(t, script.checkCalls, "check must not run after failed review scope write")
		state, _ := f.loadFinalTask(id)
		require.Len(t, state.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusRunning, state.Reviews[0].Status)
		assert.Empty(t, state.Reviews[0].Steps)

		_, stderr := f.run("", "task", "run", id)
		assert.Equal(t, []string{"  ◇ 1/1 · unit · check"}, extractStepHeadings(stderr))
		assert.Equal(t, []string{"unit"}, script.checkCalls)
	})
}
