//go:build integration

package cli_test

import (
	"errors"
	"testing"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunAgentFailureRecordsFailedAttempt(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	agentFailure := errors.New("agent failed")
	fixture.withFailingAgent(agentFailure)

	stdout, stderr, err := fixture.execute("task", "run", taskID)

	is.ErrorIs(err, agentFailure)
	is.Empty(stdout)
	is.Contains(stderr, "-- STEP: implement (agent) --")
	finalState, finalTask := fixture.loadFinalTask(taskID)
	require.Len(t, finalState.Runs, 1)
	run := finalState.Runs[0]
	is.Equal(taskstate.RunStatusFailed, run.Status)
	is.Equal(taskstate.RunStatusFailed, run.Execution.Status)
	is.NotNil(run.Execution.FinishedAt)
	is.Nil(run.Completion)
	is.Len(repo.commits, 1)
	is.Equal(taskmodel.StatusInProgress, finalTask.Status)
	is.Empty(finalState.Reviews)
	assertTaskNotPublished(t, finalState, finalTask)
	assertEventTypes(t, finalState.Events,
		taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventRunFinished,
	)
	require.Len(t, finalState.Events, 3)
	is.Equal(taskstate.RunStatusFailed, finalState.Events[2].Status)
}

func TestIntegrationWorkflowTaskRunSuccessfulExitWithoutCompletionAllowsOrdinaryRetry(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.withAgentExitingWithoutCompletion(2)

	_, stderr, err := fixture.execute("task", "run", taskID)
	require.NoError(t, err, "first task run; stderr: %s", stderr)
	first, _ := fixture.loadFinalTask(taskID)
	require.Len(t, first.Runs, 1)
	is.Equal(taskstate.RunStatusSucceeded, first.Runs[0].Status)
	is.Nil(first.Runs[0].Completion)
	is.Empty(first.Reviews)

	_, stderr, err = fixture.execute("task", "run", taskID)
	require.NoError(t, err, "retry task run; stderr: %s", stderr)

	retried, finalTask := fixture.loadFinalTask(taskID)
	require.Len(t, retried.Runs, 2)
	is.Equal(first.Runs[0], retried.Runs[0], "retry must preserve the first attempt")
	is.Equal(2, retried.Runs[1].Attempt)
	is.Equal(taskstate.RunStatusSucceeded, retried.Runs[1].Status)
	is.Nil(retried.Runs[1].Completion)
	is.Equal(first.GitFacts, retried.GitFacts)
	is.Equal(first.WorkDirectory, retried.WorkDirectory)
	is.Len(repo.worktrees, 2, "retry uses the original checkout")
	is.Equal(taskmodel.StatusInProgress, finalTask.Status)
	is.Empty(retried.Reviews)
	assertTaskNotPublished(t, retried, finalTask)
	assertEventTypes(t, retried.Events,
		taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventRunFinished,
		taskstate.EventRunStarted, taskstate.EventRunFinished,
	)
}

func TestIntegrationWorkflowTaskRunAbsentProcessesInterruptPreviousAttemptBeforeRetry(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.withAgentExitingWithoutCompletion(1)
	fixture.agent.outcomes[0].loseExitObservation = true
	_, _, err := fixture.execute("task", "run", taskID)
	require.ErrorContains(t, err, "without observing process exit")
	before, _ := fixture.loadFinalTask(taskID)
	require.Len(t, before.Runs, 1)
	require.Equal(t, taskstate.RunStatusRunning, before.Runs[0].Status)
	supervisorPID, childPID := before.Runs[0].Execution.SupervisorPID, before.Runs[0].Execution.ChildPID
	fixture.withAbsentProcesses(supervisorPID, childPID)
	fixture.withAgentExitingWithoutCompletion(1)

	_, stderr, err := fixture.execute("task", "run", taskID)
	require.NoError(t, err, "task run; stderr: %s", stderr)

	is.Contains(stderr, "reconciled interrupted implementation attempt")
	recovered, finalTask := fixture.loadFinalTask(taskID)
	require.Len(t, recovered.Runs, 2)
	is.Equal(taskstate.RunStatusInterrupted, recovered.Runs[0].Status)
	is.Equal(childPID, recovered.Runs[0].Execution.ChildPID)
	is.Equal(2, recovered.Runs[1].Attempt)
	is.Equal(taskstate.RunStatusSucceeded, recovered.Runs[1].Status)
	is.Len(repo.worktrees, 2, "retry uses the original checkout")
	require.GreaterOrEqual(t, len(recovered.Events), 2)
	interruption := recovered.Events[2]
	is.Equal(taskstate.EventRunInterrupted, interruption.Type)
	is.Equal(1, interruption.Attempt)
	is.Equal("task_run", interruption.InterruptionTrigger)
	is.Equal("supervisor_and_child_pids_absent", interruption.InterruptionReason)
	is.Contains(fixture.probedPIDs, supervisorPID)
	is.Contains(fixture.probedPIDs, childPID)
	is.Empty(recovered.Reviews)
	assertTaskNotPublished(t, recovered, finalTask)
}
