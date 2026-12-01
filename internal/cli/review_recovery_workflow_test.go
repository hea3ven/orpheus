//go:build integration

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewProcessRecoveryKeepsFindingsForAudit(t *testing.T) {
	for _, test := range []struct {
		name       string
		liveness   agentexec.ProcessLiveness
		wantStatus taskstate.ReviewStatus
		guidance   string
	}{
		{"absent", agentexec.ProcessAbsent, taskstate.ReviewStatusFailed, "candidate may contain reviewer mutations"},
		{"live", agentexec.ProcessLive, taskstate.ReviewStatusRunning, "still active"},
		{"unknown", agentexec.ProcessUnknown, taskstate.ReviewStatusRunning, "cannot automatically recover"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout := fixture.withCapturedImplementation()
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
			// Orpheus stopped after the reviewer reported a finding, before it
			// recorded a process result. Model that persisted checkpoint.
			state, _ := fixture.loadFinalTask(taskID)
			output, ok := state.Work.ActiveWorkflow().LatestOutput()
			require.True(t, ok)
			attempt, err := fixture.taskStore.SeedReview("alpha", taskID, review.Reservation{
				Pipeline: "standard",
				Contract: work.ReviewContract{PipelineKey: "standard", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "ai-review"}}},
				Scope:    work.ReviewScope{Requirements: "Make the requested change.", Output: output, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: checkout.initial}},
			})
			require.NoError(t, err)
			execution := taskstate.AgentExecution{Purpose: taskstate.AgentExecutionPurposeReview, Status: taskstate.RunStatusRunning, Agent: "reviewer", StartedAt: attempt.StartedAt, SupervisorPID: 100, ChildPID: 101}
			started, err := fixture.taskStore.ObserveStep("alpha", taskID, attempt.Attempt, review.StepObservation{Address: attempt.Address, Kind: taskstate.ReviewStepKindAgentReview, Name: "ai-review", Execution: &execution})
			require.NoError(t, err)
			actor := started.Steps[len(started.Steps)-1].Address
			_, err = (phaseexec.Runner{Paths: fixture.paths, Store: workstate.NewStore(fixture.paths), RepositoryID: "alpha", TaskID: taskID}).CommitHeld(context.Background(), review.FindingChange(actor, review.FindingInput{Classification: work.FindingBlocking, Title: "Unfinished finding", Description: "Do not repair automatically."}))
			require.NoError(t, err)
			fixture.options.Dependencies.ProcessProbe = func(pid int) (agentexec.ProcessLiveness, error) {
				assert.Contains(t, []int{100, 101}, pid)
				return test.liveness, nil
			}
			// Recovery must run even when replacement configuration is invalid.
			fixture.setConfig("reviews", map[string]any{"max_autonomous_review_attempts": 0})

			before, beforeTask := fixture.loadFinalTask(taskID)
			inspection, _ := fixture.run("", "task", "show", "workflow", taskID, "--json")
			var view workflow.View
			require.NoError(t, json.Unmarshal([]byte(inspection), &view))
			require.NotNil(t, view.Next.Recovery)
			condition := map[agentexec.ProcessLiveness]phaseexec.AttachedExecutionCondition{agentexec.ProcessAbsent: phaseexec.AttachedExecutionRecoverable, agentexec.ProcessLive: phaseexec.AttachedExecutionLive, agentexec.ProcessUnknown: phaseexec.AttachedExecutionUnverifiable}[test.liveness]
			assert.Equal(t, condition, view.Next.Recovery.Condition)
			assert.NotEmpty(t, view.Next.Recovery.Reason)
			assert.Equal(t, workflow.TaskRunActionReviewActive, view.Next.Action)
			if condition == phaseexec.AttachedExecutionUnverifiable {
				assert.Contains(t, view.Next.Advice, "is unverifiable")
				assert.Contains(t, view.Next.Advice, "orpheus doctor")
				assert.NotContains(t, view.Next.Advice, "wait for it to finish")
			}
			preserved, preservedTask := fixture.loadFinalTask(taskID)
			assert.Equal(t, before, preserved)
			assert.Equal(t, beforeTask, preservedTask)
			stdout, stderr := fixture.run("", "task", "run", taskID)

			assert.Contains(t, stdout+stderr, test.guidance)
			for _, want := range map[agentexec.ProcessLiveness][]string{
				agentexec.ProcessAbsent:  {"orpheus task dir " + taskID, "git status --short", "git diff", "task show review " + taskID},
				agentexec.ProcessLive:    {"wait for it to finish", "task show review " + taskID},
				agentexec.ProcessUnknown: {"orpheus doctor", "task show review " + taskID},
			}[test.liveness] {
				assert.Contains(t, stdout+stderr, want)
			}
			loaded, task := fixture.loadFinalTask(taskID)
			require.Len(t, loaded.Reviews, 1)
			latest := loaded.Reviews[0]
			assert.Equal(t, test.wantStatus, latest.Status)
			require.Len(t, latest.Findings, 1)
			assert.Equal(t, "Unfinished finding", latest.Findings[0].Title)
			assert.Zero(t, latest.Findings[0].TargetedByRunAttempt)
			assert.Equal(t, test.liveness == agentexec.ProcessAbsent, taskstate.ReviewExecutionInterrupted(latest))
			assert.Len(t, fixture.agent.launches, 1, "only implementation launched")
			assertTaskNotPublished(t, loaded, task)
			if test.liveness == agentexec.ProcessAbsent {
				stdout, _ := fixture.run("", "task", "show", "review", taskID, "1", "--step", "1")
				assert.Contains(t, stdout, "Audit-only: interrupted reviewer")
				assert.Contains(t, stdout, "Unfinished finding")
				execution := latest.Steps[0].Execution
				interrupted, ok := execution.Process.(*work.InterruptedProcess)
				require.True(t, ok)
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

func TestIntegrationWorkflowReviewFailedRepairCanRetryWithoutLosingBlocker(t *testing.T) {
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
			fixture.budget(1)
			fixture.run("b\nBlocker\nFix it.\nRepair it.\nf\n", "task", "run", taskID)
			fixture.budget(2)
			fixture.agent.outcomes = append(fixture.agent.outcomes, test.outcome)
			captures := 0
			fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				captures++
				assert.Contains(t, opts.SessionName, taskID)
				return aCapturedPiUsage()
			}

			_, _, err := fixture.runError("", "task", "run", taskID)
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
			indexes, eligible := taskstate.UntargetedBlockingFindingIndexesForFollowUpInState(failed, failed.Reviews[0])
			assert.True(t, eligible)
			assert.Equal(t, []int{0}, indexes)

			fixture.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "repaired\n") })
			stdout, _ := fixture.run("a\n", "task", "run", taskID)

			assert.Contains(t, stdout, "Review passed for "+taskID)
			retried, _ := fixture.loadFinalTask(taskID)
			require.Len(t, retried.Runs, 3)
			assert.Equal(t, failed.Runs[1], retried.Runs[1])
			require.NotNil(t, retried.Runs[2].ReviewFollowUp)
			assert.Equal(t, []int{0}, retried.Runs[2].ReviewFollowUp.FindingIndexes)
			assert.Equal(t, 3, retried.Reviews[0].Findings[0].TargetedByRunAttempt)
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
	fixture.budget(1)
	fixture.configureImplementer("followup-header", agent.Profile{Command: "unused-implementer"})
	fixture.run("b\nManual blocker\nRepair before approval.\nFix it.\nf\n", "task", "run", taskID)
	fixture.budget(2)

	captures := 0
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		captures++
		return aCapturedPiUsage()
	}
	command := cli.NewRootCommandWithOptions(fixture.options)
	command.SetIn(strings.NewReader(""))
	command.SetOut(io.Discard)
	command.SetErr(failingReviewHeaderWriter{})
	command.SetArgs([]string{"task", "run", taskID})
	err := command.Execute()
	must.Error(err)
	is.ErrorContains(err, "render workflow context")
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
	indexes, eligible := taskstate.UntargetedBlockingFindingIndexesForFollowUpInState(state, latestReview)
	is.True(eligible)
	is.Equal([]int{0}, indexes)
}

type failingReviewHeaderWriter struct{}

func (failingReviewHeaderWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "-- STEP: repair-findings (agent)") {
		return 0, errors.New("agent header output unavailable")
	}
	return len(p), nil
}
