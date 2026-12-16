//go:build integration

package cli_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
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
		})
	}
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
			} else {
				is.ErrorIs(err, test.runErr)
				is.NotContains(stdout, "Recorded completion for "+taskID)
				is.True(terminalAttempted, "usage persistence failure must not skip terminal bookkeeping")
				if test.failTerminal {
					is.ErrorIs(err, terminalWriteErr)
				}
			}
			is.NotContains(stdout, "Review passed for "+taskID)
			is.Contains(stderr, "Review blocked for "+taskID+" by check \"status\".")
			is.Contains(stderr, "Autonomous review follow-up for "+taskID+" targets review attempt 1 finding(s) 1.")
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
		name        string
		failProcess bool
		failUsage   bool
	}{
		{name: "usage write fails", failUsage: true},
		{name: "process write fails", failProcess: true},
		{name: "both writes fail", failProcess: true, failUsage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			reviewerErr := errors.New("reviewer failed")
			usageErr := errors.New("reviewer usage write failed")
			processErr := errors.New("reviewer process write failed")
			fixture.reviewers(semanticAgentOutcome{err: reviewerErr})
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

			_, _, err := fixture.runError("", "task", "run", taskID)

			require.ErrorIs(t, err, reviewerErr)
			if tc.failProcess {
				assert.ErrorIs(t, err, processErr)
			}
			if tc.failUsage {
				assert.ErrorIs(t, err, usageErr)
			}
			assert.False(t, failureAttempted, "a save failure must not trigger a general review failure write")
			assert.Equal(t, 1, checkoutChecks, "keep the normal reviewer checkout check but skip error-path verification")
			assert.Equal(t, 1, captures)
			loaded, task := fixture.loadFinalTask(taskID)
			require.Len(t, loaded.Reviews, 1)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			execution := loaded.Reviews[0].Steps[0].Execution
			require.NotNil(t, execution)
			if tc.failProcess {
				assert.Equal(t, taskstate.RunStatusRunning, execution.Status)
			} else {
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
