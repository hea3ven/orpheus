//go:build workflow

package cli_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agentexec"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunUnfinishedRepoRootContinuesThroughCompletion(t *testing.T) {
	for _, test := range []struct {
		name           string
		failure        error
		status         taskstate.RunStatus
		handoff        bool
		wantOutcome    string
		wantResumeText string
	}{
		{
			name:           "successful exit",
			status:         taskstate.RunStatusSucceeded,
			wantOutcome:    "✗ Agent exited successfully without completion (",
			wantResumeText: "Status: previous attempt exited without completion",
		},
		{
			name:           "failed exit with handoff",
			handoff:        true,
			failure:        errors.New("agent failed"),
			status:         taskstate.RunStatusFailed,
			wantOutcome:    "✗ Agent exited with error after submitting completion (",
			wantResumeText: "Status: previous attempt exited with error after submitting completion",
		},
		{
			name:           "failed exit",
			failure:        errors.New("agent failed"),
			status:         taskstate.RunStatusFailed,
			wantOutcome:    "✗ Agent exited with error without completion (",
			wantResumeText: "Status: previous attempt exited with error",
		},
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
			fixture.mustExecute("task", "start", "--repo-root", "--interactive", taskID)
			_, stderr, err := fixture.execute("task", "run", taskID)
			if test.failure != nil {
				require.ErrorIs(t, err, test.failure)
			} else {
				require.NoError(t, err, "stderr: %s", stderr)
			}
			assert.Contains(t, stderr, test.wantOutcome)
			assert.Contains(t, stderr, "Retry with: orpheus task run "+taskID)
			assert.NotContains(t, stderr, "✓ Agent finished successfully")

			before, _ := fixture.loadFinalTask(taskID)
			require.Len(t, before.Runs, 1)
			assert.Equal(t, test.status, before.Runs[0].Status)
			if test.handoff {
				assertCompletionRecorded(t, aCompletion(), before.Runs[0].Completion)
			} else {
				assert.Nil(t, before.Runs[0].Completion)
			}

			fixture.mustExecute("task", "config", taskID, "--interactive=false")
			completion := aCompletion()
			fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("result.txt", "completed\n") })

			stdout, stderr, err := fixture.execute("task", "run", taskID)

			require.NoError(t, err, "stderr: %s", stderr)
			assert.Contains(t, stdout, "Recorded completion for "+taskID)
			assert.Contains(t, stderr, "◆ IMPLEMENTATION · resumed\n  Attempt: 1\n  "+test.wantResumeText+"\n")
			assert.NotContains(t, stderr, test.wantOutcome, "resuming must not replay prior execution result")
			assert.Contains(t, stderr, "◆ IMPLEMENTATION\n  Attempt: 2\n")
			assert.Contains(t, stderr, "✓ Agent finished successfully (")
			final, item := fixture.loadFinalTask(taskID)
			require.Len(t, final.Runs, 2)
			assert.Equal(t, before.Runs[0], final.Runs[0])
			assert.True(t, final.Runs[0].Execution.Interactive)
			assert.False(t, final.Runs[1].Execution.Interactive)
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
	handoff := aCompletion()
	checkout := fixture.seedUnresolvedImplementation(taskID, repo, true, &handoff)
	checkout.write("draft.txt", "interrupted draft\n")
	before, _ := fixture.loadFinalTask(taskID)
	require.Len(t, before.Runs, 1)
	assertCompletionRecorded(t, aCompletion(), before.Runs[0].Completion)
	fixture.withAbsentProcesses(before.Runs[0].Execution.SupervisorPID, before.Runs[0].Execution.ChildPID)
	inspection := readWorkflowInspection(t, fixture.workflowFixture, taskID)
	assert.Equal(t, map[string]any{}, inspection["experiments"], "an unassigned workflow has no recorded selections")
	next := workflowJSONObject(t, inspection["next"])
	assert.Equal(t, map[string]any{"profile": before.Runs[0].Execution.Profile, "purpose": "implementation", "interactive": true}, inspection["execution"])
	assert.Equal(t, "implementation_active", next["action"])
	assert.Equal(t, float64(1), next["attempt"])
	assert.Equal(t, map[string]any{"condition": "recoverable", "reason": "supervisor_and_child_pids_absent"}, next["recovery"])
	assert.Contains(t, next["advice"], "orpheus task run "+taskID)
	assert.Nil(t, inspection["revision"], "an agent handoff is not a captured revision")
	assert.Nil(t, inspection["pending"])
	unchanged, _ := fixture.loadFinalTask(taskID)
	assert.Equal(t, before, unchanged)
	completion := aCompletion()
	fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("result.txt", "completed\n") })

	stdout, stderr, err := fixture.execute("task", "run", taskID)

	require.NoError(t, err, "stderr: %s", stderr)
	assert.Contains(t, stdout, "Recorded completion for "+taskID)
	interruptedIdx := strings.Index(stderr, "◆ IMPLEMENTATION · resumed\n  ! Attempt 1 interrupted (supervisor_and_child_pids_absent)\n")
	prepIdx := strings.Index(stderr, "◆ PREPARATION\n")
	attempt2Idx := strings.Index(stderr, "◆ IMPLEMENTATION\n  Attempt: 2\n")
	require.NotEqual(t, -1, interruptedIdx, "interruption must be reported under resumed Implementation")
	require.NotEqual(t, -1, prepIdx)
	require.NotEqual(t, -1, attempt2Idx)
	assert.Less(t, interruptedIdx, prepIdx, "interruption must be reported before retry preparation")
	assert.Less(t, prepIdx, attempt2Idx)
	assert.NotContains(t, stderr, "Attempt 1 interrupted (supervisor_and_child_pids_absent) (")
	assert.Contains(t, stderr, "✓ Agent finished successfully (")
	final, item := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 2)
	assert.Nil(t, final.Work.Workflows[0].Experiments, "process recovery must not enroll a historical workflow")
	require.Len(t, fixture.agent.contexts, 1)
	assert.Contains(t, fixture.agent.contexts[0], "- **Implementation attempt:** 2")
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
	assert.Equal(t, taskWorkflowRepoRoot, fixture.onlyAgentLaunch().dir)
	assert.Equal(t, "interrupted draft\n", checkout.files["draft.txt"])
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
				handoff := aCompletion()
				checkout := fixture.seedUnresolvedImplementation(taskID, repo, repoRoot, &handoff)
				checkout.write("draft.txt", "preserve this draft\n")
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
				view := inspectTaskRunWorkflow(t, fixture, taskID)
				require.NotNil(t, view.Next.Recovery)
				expectedCondition := "live"
				if test.supervisor == agentexec.ProcessUnknown || test.child == agentexec.ProcessUnknown {
					expectedCondition = "unverifiable"
				}
				assert.Equal(t, expectedCondition, view.Next.Recovery.Condition)
				assert.NotEmpty(t, view.Next.Recovery.Reason)
				inspection, _, err := fixture.execute("task", "show", "workflow", taskID)
				require.NoError(t, err)
				afterInspect, afterTask := fixture.loadFinalTask(taskID)
				assert.Equal(t, before, afterInspect, "read-only inspection must not reconcile or capture")
				assert.Equal(t, beforeTask, afterTask)

				stdout, stderr, err := fixture.execute("task", "run", taskID)

				require.NoError(t, err)
				assert.Empty(t, stdout)
				assert.Contains(t, stderr, "◆ IMPLEMENTATION · resumed\n")
				if expectedCondition == "live" {
					assert.Contains(t, stderr, "! Attempt 1 still active (")
					assert.Contains(t, stderr, "wait for it to finish")
					assert.Contains(t, inspection, "wait for it to finish")
				} else {
					assert.Contains(t, stderr, "! Attempt 1 process state unverifiable (")
					assert.Contains(t, stderr, "orpheus doctor")
					assert.Contains(t, inspection, "is unverifiable")
					assert.NotContains(t, stderr+inspection, "wait for it to finish")
					assert.NotContains(t, stderr+inspection, "is active")
				}
				assert.Len(t, repo.commits, 1)
				final, item := fixture.loadFinalTask(taskID)
				assert.Equal(t, before, final)
				assert.Equal(t, beforeTask, item)
				assert.Empty(t, fixture.agent.launches)
				assert.Equal(t, "preserve this draft\n", checkout.files["draft.txt"])
				assert.Len(t, fixture.backend.markCalls, mutations)
			})
		}
	}
}

func TestIntegrationWorkflowDoctorRecoversImplementationRunExecution(t *testing.T) {
	at := workflowTime("2026-07-07T10:00:00Z")
	for _, tc := range []struct {
		name          string
		supervisorPID int
		childPID      int
		probe         phaseexec.ProcessProbe
		wantDryRun    string
		wantFixed     string
		wantReason    string
		wantRecovered bool
	}{
		{
			name:          "absent supervisor and child recover on fix",
			supervisorPID: 10,
			childPID:      11,
			probe: func(int) (agentexec.ProcessLiveness, error) {
				return agentexec.ProcessAbsent, nil
			},
			wantDryRun:    "recoverable",
			wantFixed:     "interrupted",
			wantReason:    "supervisor_and_child_pids_absent",
			wantRecovered: true,
		},
		{
			name:          "absent supervisor with missing child PID recovers as not started",
			supervisorPID: 10,
			childPID:      0,
			probe: func(int) (agentexec.ProcessLiveness, error) {
				return agentexec.ProcessAbsent, nil
			},
			wantDryRun:    "recoverable",
			wantFixed:     "interrupted",
			wantReason:    "supervisor_absent_child_pid_not_recorded_assume_not_started",
			wantRecovered: true,
		},
		{
			name:          "live supervisor stays running",
			supervisorPID: 10,
			childPID:      0,
			probe: func(int) (agentexec.ProcessLiveness, error) {
				return agentexec.ProcessLive, nil
			},
			wantDryRun: "live",
			wantFixed:  "live",
			wantReason: "supervisor_pid_live",
		},
		{
			name:          "live child stays running",
			supervisorPID: 10,
			childPID:      11,
			probe: func(pid int) (agentexec.ProcessLiveness, error) {
				if pid == 11 {
					return agentexec.ProcessLive, nil
				}
				return agentexec.ProcessAbsent, nil
			},
			wantDryRun: "live",
			wantFixed:  "live",
			wantReason: "child_pid_live",
		},
		{
			name:          "legacy run without supervisor PID is unverifiable",
			supervisorPID: 0,
			childPID:      0,
			probe: func(int) (agentexec.ProcessLiveness, error) {
				return agentexec.ProcessAbsent, nil
			},
			wantDryRun: "unverifiable",
			wantFixed:  "unverifiable",
			wantReason: "missing_supervisor_pid_legacy_run",
		},
		{
			name:          "probe error is unverifiable",
			supervisorPID: 10,
			childPID:      11,
			probe: func(int) (agentexec.ProcessLiveness, error) {
				return agentexec.ProcessUnknown, errors.New("permission denied")
			},
			wantDryRun: "unverifiable",
			wantFixed:  "unverifiable",
			wantReason: "supervisor_pid_probe_failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id := f.withOpenTask()
			f.options.Dependencies.ProcessProbe = tc.probe
			snapshot := workmodel.State{
				RepositoryID: "alpha",
				TaskID:       id,
				Workflows: []workmodel.Workflow{{
					Phases: []workmodel.Phase{
						&workmodel.PreparationPhase{
							Context: &workmodel.WorkContext{
								Directory:     taskWorkflowRepoRoot,
								TaskBranch:    "orpheus/" + id,
								CheckpointRef: "refs/orpheus/baselines/" + id + "/0",
								Baseline:      workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"},
							},
							EstablishedAt: &at,
						},
						&workmodel.ImplementationPhase{
							Execution: workmodel.AgentExecution{
								Profile:       "implementer",
								Command:       "agent",
								StartedAt:     at,
								SupervisorPID: tc.supervisorPID,
								ChildPID:      tc.childPID,
								Process:       &workmodel.RunningProcess{},
							},
						},
					},
				}},
			}
			_, err := workstate.NewStore(f.paths).Save(snapshot, 0)
			require.NoError(t, err)

			dryOut, stderr := f.mustExecute("doctor")
			assert.Empty(t, stderr)
			assert.Contains(t, dryOut, tc.wantDryRun)
			assert.Contains(t, dryOut, tc.wantReason)
			afterDry, _ := f.loadFinalTask(id)
			require.Len(t, afterDry.Runs, 1)
			assert.Equal(t, taskstate.RunStatusRunning, afterDry.Runs[0].Status, "dry run must never mutate running execution")

			fixOut, stderr := f.mustExecute("doctor", "--fix")
			assert.Empty(t, stderr)
			assert.Contains(t, fixOut, tc.wantFixed)
			assert.Contains(t, fixOut, tc.wantReason)
			afterFix, _ := f.loadFinalTask(id)
			require.Len(t, afterFix.Runs, 1)
			if tc.wantRecovered {
				assert.Equal(t, taskstate.RunStatusInterrupted, afterFix.Runs[0].Status)
				interrupted, ok := afterFix.Runs[0].Execution.Process.(*workmodel.InterruptedProcess)
				require.True(t, ok)
				assert.Equal(t, tc.wantReason, interrupted.Reason)
			} else {
				assert.Equal(t, taskstate.RunStatusRunning, afterFix.Runs[0].Status)
			}
		})
	}
}
