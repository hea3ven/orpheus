//go:build integration

package cli_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"testing"

	"github.com/hea3ven/orpheus/internal/agentexec"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunUnfinishedRepoRootContinuesThroughCompletion(t *testing.T) {
	for _, test := range []struct {
		name    string
		failure error
		status  taskstate.RunStatus
		handoff bool
	}{
		{name: "successful exit", status: taskstate.RunStatusSucceeded},
		{name: "failed exit with handoff", handoff: true, failure: errors.New("agent failed"), status: taskstate.RunStatusFailed},
		{name: "failed exit", failure: errors.New("agent failed"), status: taskstate.RunStatusFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			fixture.withAgentExitingWithoutCompletion(1)
			if test.handoff {
				handoff := aCompletion()
				fixture.agent.outcomes[0].completion = &handoff
			}

			fixture.agent.outcomes[0].err = test.failure
			fixture.agent.outcomes[0].editWorktree = func(dir string) error {
				checkout, err := repo.checkout(dir)
				if err == nil {
					checkout.write("draft.txt", "work from the first attempt\n")
				}
				return err
			}
			_, stderr, err := fixture.execute("task", "run", "--repo-root", taskID)
			if test.failure != nil {
				require.ErrorIs(t, err, test.failure)
			} else {
				require.NoError(t, err, "stderr: %s", stderr)
			}

			before, _ := fixture.loadFinalTask(taskID)
			require.Len(t, before.Runs, 1)
			assert.Equal(t, test.status, before.Runs[0].Status)
			if test.handoff {
				assertCompletionRecorded(t, aCompletion(), before.Runs[0].Completion)
			} else {
				assert.Nil(t, before.Runs[0].Completion)
			}

			completion := aCompletion()
			fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("result.txt", "completed\n") })

			stdout, stderr, err := fixture.execute("task", "run", taskID)

			require.NoError(t, err, "stderr: %s", stderr)
			assert.Contains(t, stdout, "Recorded completion for "+taskID)
			final, item := fixture.loadFinalTask(taskID)
			require.Len(t, final.Runs, 2)
			assert.Equal(t, before.Runs[0], final.Runs[0])
			assert.True(t, final.Runs[0].Execution.Interactive)
			assert.True(t, final.Runs[1].Execution.Interactive)
			assert.Equal(t, 2, final.Runs[1].Attempt)
			assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[1].Status)
			assertCompletionRecorded(t, completion, final.Runs[1].Completion)
			assertPersistedTaskTarget(t, final, item, "orpheus/"+taskID, taskWorkflowRepoRoot)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assertWaitingForManualReview(t, final)
			assertTaskNotPublished(t, final, item)
			require.Len(t, fixture.agent.launches, 2)
			for _, launch := range fixture.agent.launches {
				assert.Equal(t, taskWorkflowRepoRoot, launch.dir)
				assert.Equal(t, "orpheus/"+taskID, launch.environment["ORPHEUS_BRANCH"])
			}
			assert.Len(t, repo.worktrees, 1, "retry stays in the registered checkout")
			assert.Equal(t, "work from the first attempt\n", repo.worktrees[taskWorkflowRepoRoot].files["draft.txt"])
		})
	}
}

func TestIntegrationWorkflowTaskRunInterruptedRepoRootContinuesThroughCompletion(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("draft.txt", "interrupted draft\n") })
	fixture.agent.outcomes[0].loseExitObservation = true
	_, _, err := fixture.execute("task", "run", "--repo-root", taskID)
	require.ErrorContains(t, err, "without observing process exit")
	before, _ := fixture.loadFinalTask(taskID)
	require.Len(t, before.Runs, 1)
	assertCompletionRecorded(t, aCompletion(), before.Runs[0].Completion)
	fixture.withAbsentProcesses(before.Runs[0].Execution.SupervisorPID, before.Runs[0].Execution.ChildPID)
	inspection, _, err := fixture.execute("task", "show", "workflow", taskID, "--json")
	require.NoError(t, err)
	var view workflow.View
	require.NoError(t, json.Unmarshal([]byte(inspection), &view))
	require.NotNil(t, view.Next.Recovery)
	assert.Equal(t, phaseexec.AttachedExecutionRecoverable, view.Next.Recovery.Condition)
	assert.Contains(t, view.Next.Advice, "orpheus task run "+taskID)
	unchanged, _ := fixture.loadFinalTask(taskID)
	assert.Equal(t, before, unchanged)
	completion := aCompletion()
	fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("result.txt", "completed\n") })

	_, stderr, err := fixture.execute("task", "run", taskID)

	require.NoError(t, err, "stderr: %s", stderr)
	assert.Contains(t, stderr, "reconciled interrupted implementation attempt")
	final, item := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 2)
	assert.Equal(t, taskstate.RunStatusInterrupted, final.Runs[0].Status)
	assert.Equal(t, before.Runs[0].Completion, final.Runs[0].Completion)
	assert.Empty(t, final.Runs[0].Completion.Commit)
	var interruption *taskstate.Event
	for i := range final.Events {
		if final.Events[i].Type == taskstate.EventRunInterrupted {
			interruption = &final.Events[i]
		}
	}
	require.NotNil(t, interruption)
	assert.Equal(t, before.Runs[0].Address, interruption.Address)
	assert.Equal(t, "supervisor_and_child_pids_absent", interruption.InterruptionReason)
	assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[1].Status)
	assertCompletionRecorded(t, completion, final.Runs[1].Completion)
	assertPersistedTaskTarget(t, final, item, "orpheus/"+taskID, taskWorkflowRepoRoot)
	assertWaitingForManualReview(t, final)
	assertTaskNotPublished(t, final, item)
	require.Len(t, fixture.agent.launches, 2)
	assert.Equal(t, taskWorkflowRepoRoot, fixture.agent.launches[1].dir)
	assert.Equal(t, "interrupted draft\n", repo.worktrees[taskWorkflowRepoRoot].files["draft.txt"])
}

func TestIntegrationWorkflowTaskRunRepoRootContinuationBlocksUnresolvedProcesses(t *testing.T) {
	for _, repoRoot := range []bool{false, true} {
		for _, test := range []struct {
			name       string
			supervisor agentexec.ProcessLiveness
			child      agentexec.ProcessLiveness
		}{
			{name: "live supervisor", supervisor: agentexec.ProcessLive},
			{name: "unverifiable supervisor", supervisor: agentexec.ProcessUnknown},
			{name: "live child", supervisor: agentexec.ProcessAbsent, child: agentexec.ProcessLive},
			{name: "unverifiable child", supervisor: agentexec.ProcessAbsent, child: agentexec.ProcessUnknown},
		} {
			t.Run(fmt.Sprintf("repo_root_%t/%s", repoRoot, test.name), func(t *testing.T) {
				fixture := newCommandWorkflow(t).withTaskRunner()
				taskID := fixture.withOpenTask()
				repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
				fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("draft.txt", "preserve this draft\n") })
				fixture.agent.outcomes[0].loseExitObservation = true
				args := []string{"task", "run", taskID}
				if repoRoot {
					args = append(args, "--repo-root")
				}
				_, _, err := fixture.execute(args...)
				require.ErrorContains(t, err, "without observing process exit")
				before, beforeTask := fixture.loadFinalTask(taskID)
				require.Len(t, before.Runs, 1)
				assertCompletionRecorded(t, aCompletion(), before.Runs[0].Completion)
				fixture.options.Dependencies.ProcessProbe = func(pid int) (agentexec.ProcessLiveness, error) {
					switch pid {
					case before.Runs[0].Execution.SupervisorPID:
						return test.supervisor, nil
					case before.Runs[0].Execution.ChildPID:
						return test.child, nil
					default:
						return agentexec.ProcessUnknown, fmt.Errorf("unexpected process probe for PID %d", pid)
					}
				}
				mutations := len(fixture.backend.markCalls)
				inspection, _, err := fixture.execute("task", "show", "workflow", taskID, "--json")
				require.NoError(t, err)
				var view workflow.View
				require.NoError(t, json.Unmarshal([]byte(inspection), &view))
				require.NotNil(t, view.Next.Recovery)
				expectedCondition := phaseexec.AttachedExecutionLive
				if test.supervisor == agentexec.ProcessUnknown || test.child == agentexec.ProcessUnknown {
					expectedCondition = phaseexec.AttachedExecutionUnverifiable
				}
				assert.Equal(t, expectedCondition, view.Next.Recovery.Condition)
				assert.NotEmpty(t, view.Next.Recovery.Reason)
				inspection, _, err = fixture.execute("task", "show", "workflow", taskID)
				require.NoError(t, err)
				afterInspect, afterTask := fixture.loadFinalTask(taskID)
				assert.Equal(t, before, afterInspect, "read-only inspection must not reconcile or capture")
				assert.Equal(t, beforeTask, afterTask)

				stdout, stderr, err := fixture.execute("task", "run", taskID)

				require.NoError(t, err)
				assert.Contains(t, stderr, "IMPLEMENTATION")
				if expectedCondition == phaseexec.AttachedExecutionLive {
					assert.Contains(t, stdout, "implementation attempt 1 is still active")
					assert.Contains(t, inspection, "wait for it to finish")
				} else {
					assert.Contains(t, stdout, "implementation attempt 1 is unverifiable")
					assert.Contains(t, stdout, "orpheus doctor")
					assert.Contains(t, inspection, "is unverifiable")
					assert.NotContains(t, stdout+inspection, "wait for it to finish")
					assert.NotContains(t, stdout+inspection, "is active")
				}
				assert.Len(t, repo.commits, 1)
				final, item := fixture.loadFinalTask(taskID)
				assert.Equal(t, before, final)
				assert.Equal(t, beforeTask, item)
				assert.Len(t, fixture.agent.launches, 1)
				assert.Len(t, fixture.backend.markCalls, mutations)
			})
		}
	}
}
