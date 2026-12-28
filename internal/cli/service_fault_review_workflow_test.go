//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Reject a specific proposed task fact, not the Nth write of an invocation.
func (f *taskWorkflowFixture) rejectWorkWrite(id string, fault error, reject func(*work.Workflow) bool) {
	f.t.Helper()
	require.NoError(f.t, state.SetMemoryDataWriteError(f.paths, func(path string, data []byte) error {
		if filepath.ToSlash(path) != "repos/alpha/tasks/"+id+".yaml" {
			return nil
		}
		snapshot, err := workstate.Decode(data)
		if err != nil {
			return err
		}
		if w := snapshot.ActiveWorkflow(); w != nil && reject(w) {
			return fault
		}
		return nil
	}))
	f.t.Cleanup(func() { require.NoError(f.t, state.SetMemoryDataWriteError(f.paths, nil)) })
}

func TestIntegrationWorkflowCheckNeedsDurableAdmissionReservationAndResult(t *testing.T) {
	for _, stop := range []string{"destination", "admission", "reservation", "result", "none"} {
		t.Run(stop, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, checkout := f.withCapturedImplementation()
			before, item := f.loadFinalTask(id)
			f.configureReviewPipeline("inspect", []review.Step{{Kind: review.KindCheck, Name: "lint", Command: "first"}, {Kind: review.KindCheck, Name: "tests", Command: "later"}})
			var calls []string
			f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
				seen, _ := f.loadFinalTask(id)
				p := seen.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
				require.Len(t, p.Steps, len(calls)+1)
				assert.Nil(t, p.Steps[len(calls)].(*work.CheckStep).Result)
				if len(calls) > 0 {
					require.NotNil(t, p.Steps[0].(*work.CheckStep).Result)
				}
				calls = append(calls, opts.Step.Command)
				return new(int), nil
			}
			fault := errors.New("write unavailable: " + stop)
			if stop == "destination" {
				f.options.Dependencies.ReviewCandidateGit = refusingReviewDestination{ReviewCandidateGit: f.options.Dependencies.ReviewCandidateGit, observe: func(dir, branch string) error {
					assert.Equal(t, checkout.dir, dir)
					assert.Equal(t, "main", branch)
					return fault
				}}
			}
			f.rejectWorkWrite(id, fault, func(w *work.Workflow) bool {
				p, ok := w.LastPhase().(*work.ReviewPhase)
				if !ok {
					return false
				}
				if len(p.Steps) == 0 {
					return stop == "admission"
				}
				c := p.Steps[0].(*work.CheckStep)
				return stop == "reservation" && c.Result == nil || stop == "result" && c.Result != nil
			})
			_, _, err := f.runError("", "task", "run", id)
			after, got := f.loadFinalTask(id)
			if stop == "none" {
				require.NoError(t, err)
				assert.Equal(t, []string{"first", "later"}, calls)
				assert.Equal(t, taskstate.ReviewStatusPassed, after.Reviews[0].Status)
				assert.Equal(t, fixturePRURL, got.OrpheusMetadata().PRURL)
				assert.Equal(t, before.Runs[0].Completion.Commit, assertPRDelivered(t, after).Input.Code.Commit)
				return
			}
			require.ErrorIs(t, err, fault)
			assert.Equal(t, item, got)
			assert.Equal(t, checkout.head, before.Runs[0].Completion.Commit)
			if stop == "admission" || stop == "destination" {
				assert.Empty(t, calls)
				assert.Equal(t, before, after)
				return
			}
			require.Len(t, after.Reviews, 1)
			p := after.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
			assert.Equal(t, before.Work.ActiveWorkflow().Phases, after.Work.ActiveWorkflow().Phases[:len(before.Work.ActiveWorkflow().Phases)])
			if stop == "reservation" {
				assert.Empty(t, calls)
				assert.Empty(t, p.Steps)
				return
			}
			assert.Equal(t, []string{"first"}, calls)
			require.Len(t, p.Steps, 1)
			assert.Nil(t, p.Steps[0].(*work.CheckStep).Result)

			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			script := f.withReviewCommands()
			script.check("first", checkResult{code: 7})
			f.run("p\n", "task", "run", id)

			retried, item := f.loadFinalTask(id)
			require.Len(t, retried.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusWaitingForAutomatedDecision, retried.Reviews[0].Status)
			require.Len(t, retried.Reviews[0].Steps, 2)
			assert.Equal(t, new(7), retried.Reviews[0].Steps[1].ExitCode)
			assert.Equal(t, []string{"first"}, script.checkCalls)
			assertTaskNotPublished(t, retried, item)
		})
	}
}

func TestIntegrationWorkflowTaskRunRetriesOnlyInterruptedCheckAfterRepeatedResultLoss(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, _ := f.withCapturedImplementation()
	script := f.withReviewCommands()
	f.configureReviewPipeline("inspect", []review.Step{
		{Kind: review.KindCheck, Name: "lint", Command: script.check("lint", checkResult{code: 1})},
		{Kind: review.KindCheck, Name: "tests", Command: script.check("tests", checkResult{}, checkResult{code: 7}, checkResult{})},
		{Kind: review.KindManual, Name: "approval"},
	})
	writeErr := errors.New("check result write unavailable")
	f.rejectWorkWrite(id, writeErr, func(w *work.Workflow) bool {
		p, ok := w.LastPhase().(*work.ReviewPhase)
		if !ok || len(p.Steps) == 0 {
			return false
		}
		check, ok := p.Steps[len(p.Steps)-1].(*work.CheckStep)
		return ok && check.Slot == 1 && check.Result != nil
	})

	_, stderr1, err := f.runError("w\nAccepted lint exception.\n", "task", "run", id)
	require.ErrorIs(t, err, writeErr)
	assert.Contains(t, stderr1, "    ! Check result not saved; outcome unknown (")
	assert.Equal(t, 1, strings.Count(stderr1, "Check result not saved; outcome unknown"))
	assert.Contains(t, stderr1, "confirm the command has stopped, then retry `orpheus task run "+id+"`")
	assert.NotContains(t, stderr1, "✓ Passed", "unsaved check result must not claim pass")
	assert.Equal(t, []string{"lint", "tests"}, script.checkCalls)
	before, _ := f.loadFinalTask(id)
	original := before.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	require.Len(t, original.Steps, 2)
	assert.Nil(t, original.Steps[1].(*work.CheckStep).Result)
	next := workflowJSONObject(t, readWorkflowInspection(t, f.workflowFixture, id)["next"])
	assert.Equal(t, "resume_review", next["action"])
	assert.Equal(t, "tests", next["step"])
	assert.Contains(t, next["advice"], "original command has stopped")

	// Cancel after checkout admission, before the next mutation lock can
	// be acquired to reserve the retry.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	options := f.options
	capture := options.Dependencies.ReviewEffects.CaptureCandidate
	options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
		check, err := capture(ctx, dir, candidate, logger, attrs...)
		require.NoError(t, err)
		cancel()
		return check, nil
	}
	var canceledStderr bytes.Buffer
	command := cli.NewRootCommandWithOptions(options)
	command.SetContext(ctx)
	command.SetOut(io.Discard)
	command.SetErr(&canceledStderr)
	command.SetArgs([]string{"task", "run", id})
	err = command.Execute()
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, canceledStderr.String(), "  ! Previous tests check interrupted; outcome unknown\n")
	assert.Empty(t, extractStepHeadings(canceledStderr.String()))
	assert.Equal(t, []string{"lint", "tests"}, script.checkCalls)
	interrupted := loadLatestReview(t, f, id)
	require.Len(t, interrupted.Steps, 2)
	assert.Equal(t, work.StepInterrupted, interrupted.Steps[1].Outcome)
	require.Equal(t, work.ReviewPending, interrupted.Outcome)

	_, stderr3, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, writeErr)
	assert.Contains(t, stderr3, "  ! Previous tests check interrupted; outcome unknown\n")
	assert.Equal(t, 1, strings.Count(stderr3, "Previous tests check interrupted; outcome unknown"))
	assert.Contains(t, stderr3, "  ◇ 2/3 · tests · check · attempt 2\n")
	assert.Equal(t, []string{"lint", "tests", "tests"}, script.checkCalls)
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

	// Losing the mutation lock during result recording can also leave a
	// separately saved bookkeeping error alongside the pending check.
	again, _ := f.loadFinalTask(id)
	failure := &work.ReviewExecutionFailure{At: time.Now().UTC(), Reason: "mutation lock unavailable"}
	again.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase).ExecutionFailure = failure
	_, err = workstate.NewStore(f.paths).Save(*again.Work, again.Work.Version)
	require.NoError(t, err)

	_, stderr := f.run("", "task", "run", id)
	assert.Contains(t, stderr, "  ! Previous tests check interrupted; outcome unknown\n")
	assert.Equal(t, 1, strings.Count(stderr, "Previous tests check interrupted; outcome unknown"))
	assert.Contains(t, stderr, "  ◇ 2/3 · tests · check · attempt 3\n")
	assert.Contains(t, stderr, "    ✓ Passed (")
	assert.NotContains(t, stderr, "Failed with exit code")
	assert.Equal(t, []string{"lint", "tests", "tests", "tests"}, script.checkCalls)
	after, item := f.loadFinalTask(id)
	require.Len(t, after.Runs, 1)
	require.Len(t, after.Reviews, 1)
	assert.Equal(t, taskstate.ReviewStatusWaitingForManual, after.Reviews[0].Status)
	assertTaskNotPublished(t, after, item)
	phase := after.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	assert.Equal(t, original.Scope, phase.Scope)
	require.Len(t, phase.Steps, 5)
	assert.Equal(t, original.Steps[0], phase.Steps[0])
	require.Len(t, after.Reviews[0].Findings, 1)
	assert.Equal(t, "Accepted lint exception.", after.Reviews[0].Findings[0].Waiver)
	for _, number := range []string{"2", "3"} {
		step := readReviewInspectionJSON(t, f.workflowFixture, id, "1", "--step", number)
		assert.Equal(t, "interrupted", step["outcome"])
		assert.Equal(t, true, step["superseded"])
		assert.Equal(t, float64(2), step["requirement"])
		assert.NotContains(t, step, "result")
		assert.NotContains(t, step, "exit_code")
	}
	assert.Equal(t, failure, phase.Steps[2].(*work.CheckStep).Interruption)
	assert.Equal(t, new(0), after.Reviews[0].Steps[3].ExitCode)

	f.run("a\n", "task", "run", id)
	delivered, _ := f.loadFinalTask(id)
	assertPRDelivered(t, delivered)
}

type refusingReviewDestination struct {
	review.ReviewCandidateGit
	observe func(dir, branch string) error
}

func (g refusingReviewDestination) ObserveRemoteBranch(_ context.Context, dir, branch string) (string, error) {
	return "", g.observe(dir, branch)
}

func TestIntegrationWorkflowTaskReviewUsageWriteErrorPreservesFollowUpOutcomeAndTerminalAttempts(t *testing.T) {
	for _, test := range []struct {
		name         string
		runErr       error
		failTerminal bool
	}{
		{name: "successful repair"},
		{name: "failed repair", runErr: errors.New("repair failed")},
		{name: "failed repair and terminal write", runErr: errors.New("repair failed"), failTerminal: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "initial\n") })
			fixture.captureImplementationBeforeReview(taskID, repo)
			fixture.checkFixtureFile(repo, "filters.conf", "repaired\n")
			paths := fixture.paths
			fixture.pipelines("standard", map[string][]map[string]any{
				"standard": {{"kind": "check", "name": "status", "command": "candidate-check"}},
			})
			fixture.budget(4)
			fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "repaired\n") })
			if test.runErr != nil {
				fixture.agent.outcomes[0] = semanticAgentOutcome{err: test.runErr}
			}
			fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				is.Contains(opts.SessionName, taskID)
				return taskstate.RecordRunUsageOptions{
					Session: &taskstate.AgentSession{ID: "follow-up-session", LogPath: "/fixture/follow-up-session.jsonl"},
					Usage: &taskstate.AgentUsage{
						InputTokens: 111, OutputTokens: 222, TotalTokens: 333,
					},
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "semantic_follow_up_usage"},
				}
			}
			usageWriteErr := errors.New("injected usage write failure")
			failOnce := false
			terminalAttempted := false
			terminalWriteErr := errors.New("injected terminal write failure")
			must.NoError(state.SetMemoryDataWriteError(paths, func(relativeDataPath string, proposedYAML []byte) error {
				if filepath.ToSlash(relativeDataPath) != "repos/alpha/tasks/"+taskID+".yaml" {
					return nil
				}
				var proposed taskstate.TaskState
				if err := yaml.Unmarshal(proposedYAML, &proposed); err != nil {
					return err
				}
				if len(proposed.Runs) == 2 && proposed.Runs[1].Status == taskstate.RunStatusFailed {
					terminalAttempted = true
					if test.failTerminal {
						return terminalWriteErr
					}
				}
				for _, run := range proposed.Runs {
					if !failOnce && run.Execution.Usage != nil && run.Execution.Usage.TotalTokens == 333 &&
						run.Execution.UsageCapture.Reason == "semantic_follow_up_usage" {
						failOnce = true
						return usageWriteErr
					}
				}
				return nil
			}))
			t.Cleanup(func() { require.NoError(t, state.SetMemoryDataWriteError(paths, nil)) })

			stdout, stderr, err := fixture.runError("k\n", "task", "run", taskID)

			must.Error(err)
			is.ErrorIs(err, usageWriteErr)
			is.Contains(err.Error(), "record implementation usage")
			if test.runErr == nil {
				is.Contains(stdout, "Recorded completion for "+taskID)
				is.Contains(stderr, "  ✓ Agent finished successfully (")
				is.NotContains(stderr, "Agent exited with error", "bookkeeping error must not imply nonzero exit")
				is.NotContains(stderr, "Captured agent usage", "failed usage write must not claim saved usage")
			} else {
				is.ErrorIs(err, test.runErr)
				is.NotContains(stdout, "Recorded completion for "+taskID)
				is.True(terminalAttempted, "usage persistence failure must not skip terminal bookkeeping")
				if test.failTerminal {
					is.ErrorIs(err, terminalWriteErr)
				}
			}
			is.Contains(stderr, "    ✗ Kept as blocker\n")
			is.Contains(stderr, "◆ IMPLEMENTATION\n  Attempt: 2\n")
			is.Contains(stderr, "  Follow-up: R1 · finding 1\n")
			must.True(failOnce, "usage write fault was not consumed")
			must.Len(fixture.agent.launches, 2)

			taskState, _ := fixture.loadFinalTask(taskID)
			must.Len(taskState.Runs, 2)
			latestRun, ok := taskstate.LatestRun(taskState)
			must.True(ok)
			is.Equal(2, latestRun.Attempt)
			switch {
			case test.failTerminal:
				is.Equal(taskstate.RunStatusRunning, latestRun.Status)
				is.Nil(latestRun.Completion)
			case test.runErr != nil:
				is.Equal(taskstate.RunStatusFailed, latestRun.Status)
				is.Nil(latestRun.Completion)
			default:
				is.Equal(taskstate.RunStatusSucceeded, latestRun.Status)
				must.NotNil(latestRun.Completion)
			}
			is.Nil(latestRun.Execution.Usage)
			is.Empty(latestRun.Execution.UsageCapture.Reason)
			must.NotNil(latestRun.ReviewFollowUp)
			is.Equal(1, latestRun.ReviewFollowUp.ReviewAttempt)
			is.Equal([]int{0}, latestRun.ReviewFollowUp.FindingIndexes)
			must.Len(taskState.Reviews, 1)
			latestReview, ok := taskstate.LatestReview(taskState)
			must.True(ok)
			is.Equal(taskstate.ReviewStatusBlocked, latestReview.Status)
			must.Len(latestReview.Findings, 1)
			is.Equal(2, latestReview.Findings[0].TargetedByRunAttempt)
			is.Empty(taskstate.FinalizationFacts(taskState).Commit)
			is.Nil(taskState.Finalization)
		})
	}
}

func TestIntegrationWorkflowReviewerWriteFailureStopsRecoveryButKeepsIndependentRecords(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cleanApprove bool
		failProcess  bool
		failUsage    bool
	}{
		{name: "usage write fails", failUsage: true},
		{name: "clean exit usage write fails", cleanApprove: true, failUsage: true},
		{name: "process write fails", failProcess: true},
		{name: "both writes fail", failProcess: true, failUsage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			reviewerErr := errors.New("reviewer failed")
			usageErr := errors.New("reviewer usage write failed")
			processErr := errors.New("reviewer process write failed")
			outcome := semanticAgentOutcome{
				runCommands: func(opts cli.CommandOptions) error {
					return recordThreadFixture(opts, "Review note.")
				},
			}
			if tc.cleanApprove {
				outcome.verdict = "approve"
			} else {
				outcome.err = reviewerErr
			}
			fixture.reviewers(outcome)
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "review"}}})
			captures := 0
			fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				captures++
				return aCapturedPiUsage()
			}
			checkoutChecks := 0
			capture := fixture.options.Dependencies.ReviewEffects.CaptureCandidate
			fixture.options.Dependencies.ReviewEffects.CaptureCandidate = func(ctx context.Context, dir string, candidate review.CommittedCandidate, logger *slog.Logger, attrs ...slog.Attr) (review.CandidateCheck, error) {
				check, err := capture(ctx, dir, candidate, logger, attrs...)
				if err != nil {
					return nil, err
				}
				return func() error {
					checkoutChecks++
					return check()
				}, nil
			}
			failureAttempted := false
			require.NoError(t, state.SetMemoryDataWriteError(fixture.paths, func(path string, data []byte) error {
				if filepath.ToSlash(path) != "repos/alpha/tasks/"+taskID+".yaml" {
					return nil
				}
				var proposed taskstate.TaskState
				if err := yaml.Unmarshal(data, &proposed); err != nil {
					return err
				}
				latest, ok := taskstate.LatestReview(proposed)
				if !ok {
					return nil
				}
				phase := proposed.Work.ActiveWorkflow().LastPhase()
				if reviewPhase, ok := phase.(*work.ReviewPhase); ok && reviewPhase.ExecutionFailure != nil {
					failureAttempted = true
				}
				if len(latest.Steps) != 1 || latest.Steps[0].Execution == nil {
					return nil
				}
				execution := latest.Steps[0].Execution
				if tc.failUsage && execution.Usage != nil {
					return usageErr
				}
				if tc.failProcess && execution.Status == taskstate.RunStatusFailed {
					return processErr
				}
				return nil
			}))
			t.Cleanup(func() { require.NoError(t, state.SetMemoryDataWriteError(fixture.paths, nil)) })

			_, stderr, err := fixture.runError("", "task", "run", taskID)

			if !tc.cleanApprove {
				require.ErrorIs(t, err, reviewerErr)
			}
			if tc.failProcess {
				assert.ErrorIs(t, err, processErr)
			}
			if tc.failUsage {
				assert.ErrorIs(t, err, usageErr)
			}
			assert.NotContains(t, stderr, "✓ Approved")
			assert.NotContains(t, stderr, "↩ Sent back")
			switch {
			case tc.failProcess:
				assert.Contains(t, stderr, "    ! Reviewer result not saved; outcome unknown (")
				assert.Equal(t, 1, strings.Count(stderr, "Reviewer result not saved; outcome unknown"))
				assert.Contains(t, stderr, "      Next: confirm the reviewer has stopped, then inspect `orpheus task show review "+taskID+"` before retrying `orpheus task run "+taskID+"`")
				assert.NotContains(t, stderr, "Reviewer exited with error")
				if tc.failUsage {
					assert.NotContains(t, stderr, "Captured agent usage")
				} else {
					threadsIdx := strings.Index(stderr, "    Threads: 1 opened\n")
					usageIdx := strings.Index(stderr, "    ✓ Captured agent usage and costs\n")
					require.NotEqual(t, -1, threadsIdx)
					require.NotEqual(t, -1, usageIdx)
					assert.Less(t, threadsIdx, usageIdx)
					assert.Equal(t, 1, strings.Count(stderr, "Captured agent usage"))
				}
			case tc.cleanApprove:
				assert.Contains(t, stderr, "    ! Reviewer usage not saved; review stopped (")
				assert.Equal(t, 1, strings.Count(stderr, "Reviewer usage not saved; review stopped"))
				assert.Contains(t, stderr, "      Retry with: orpheus task run "+taskID)
				assert.Contains(t, stderr, "    Threads: 1 opened\n")
				assert.NotContains(t, stderr, "Captured agent usage")
				assert.NotContains(t, stderr, "Reviewer exited with error")
			default:
				assert.Contains(t, stderr, "    ✗ Reviewer exited with error (")
				assert.Equal(t, 1, strings.Count(stderr, "Reviewer exited with error"))
				assert.Contains(t, stderr, "      Retry with: orpheus task run "+taskID)
				assert.Contains(t, stderr, "    Threads: 1 opened\n")
				assert.NotContains(t, stderr, "Reviewer usage not saved")
				assert.NotContains(t, stderr, "Captured agent usage")
			}
			assert.False(t, failureAttempted, "a save failure must not trigger a general review failure write")
			assert.Equal(t, 1, checkoutChecks, "keep the normal reviewer checkout check but skip error-path verification")
			assert.Equal(t, 1, captures)
			loaded, task := fixture.loadFinalTask(taskID)
			require.Len(t, loaded.Reviews, 1)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			execution := loaded.Reviews[0].Steps[0].Execution
			require.NotNil(t, execution)
			switch {
			case tc.failProcess:
				assert.Equal(t, taskstate.RunStatusRunning, execution.Status)
			case tc.cleanApprove:
				assert.Equal(t, taskstate.RunStatusSucceeded, execution.Status)
			default:
				assert.Equal(t, taskstate.RunStatusFailed, execution.Status)
			}
			if tc.failUsage {
				assert.Nil(t, execution.Usage)
			} else {
				assert.Equal(t, aCapturedPiUsage().Usage, execution.Usage)
			}
			assertTaskNotPublished(t, loaded, task)
		})
	}
}
