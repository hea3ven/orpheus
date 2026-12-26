//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRecordsExitAndUsageDespiteSharedContention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fixture := newCommandWorkflow(t).withTaskRunner()
		taskID := fixture.withOpenTask()
		fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		fixture.withAgentExitingWithoutCompletion(1)
		other := fixture.createOpenTask("Independent work")
		fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}
		fixture.agent.beforeStart = func() {
			holdMutationLock(t, fixture.paths)
			fixture.mustExecute("task", "start", other)
			fixture.mustExecute("task", "config", other, "--interactive")
			independent, _ := fixture.loadFinalTask(other)
			require.True(t, independent.Work.ActiveWorkflow().Config.Interactive)
			_, _, err := fixture.execute("task", "edit", taskID, "--title", "too early")
			var busy *state.LockAcquisitionError
			require.ErrorAs(t, err, &busy)
			running, _ := fixture.loadFinalTask(taskID)
			require.Len(t, running.Runs, 1)
			assert.Positive(t, running.Runs[0].Execution.SupervisorPID)
			assert.Zero(t, running.Runs[0].Execution.ChildPID)
		}

		_, stderr, err := fixture.execute("task", "run", taskID)

		require.NoError(t, err)
		assert.Contains(t, stderr, "-- STEP: implement (agent) --")
		final, _ := fixture.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status)
		assert.Equal(t, aCapturedPiUsage().Usage, final.Runs[0].Execution.Usage)
		assert.Equal(t, 4242, final.Runs[0].Execution.ChildPID)
		assertEventTypes(t, final.Events, taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventRunFinished)
	})
}

func TestIntegrationWorkflowTaskRunRecordsCanceledChildExitAfterSlowConfigChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.withAgentExitingWithoutCompletion(1)
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		edited := make(chan error, 1)
		f.agent.afterStart = func() error {
			// Hold a competing session across exit, beyond the agent command
			// retry window. Virtual time advances only when the supervisor waits.
			owner, err := f.taskStore.Workflows.Acquire(t.Context(), "alpha", id, "task config")
			require.NoError(t, err)
			current, err := owner.Load("alpha", id)
			require.NoError(t, err)
			time.AfterFunc(4*time.Second, func() {
				current.ActiveWorkflow().Config.Implementer = "recorder"
				_, err := owner.Save(current, current.Version)
				edited <- errors.Join(err, owner.Close())
			})
			cancel()
			return context.Canceled
		}

		command := cli.NewRootCommandWithOptions(f.options)
		command.SetContext(ctx)
		_, _, err := executeRootCommand(command, "task", "run", id)

		require.ErrorIs(t, err, context.Canceled)
		require.NoError(t, <-edited)
		final, _ := f.loadFinalTask(id)
		assert.Equal(t, "recorder", final.Work.ActiveWorkflow().Config.Implementer)
		require.Len(t, final.Runs, 1)
		execution := final.Runs[0].Execution
		require.IsType(t, &work.ExitedProcess{}, execution.Process)
		assert.Equal(t, 1, *execution.Process.(*work.ExitedProcess).Code)
		assert.Equal(t, aCapturedPiUsage().Usage, execution.Usage)
	})
}

func TestIntegrationWorkflowTaskRunAgentStartFailureRecordsFailedStartWithoutChildPID(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.configureImplementer("missing", agent.Profile{Command: "missing-agent"})
	startErr := &agentexec.StartError{Name: "missing", Err: errors.New("missing executable")}
	fixture.agent.outcomes = []semanticAgentOutcome{{startFailure: startErr}}
	captures := 0
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		captures++
		return aCapturedPiUsage()
	}

	// No child started, so setup, headers and the failure receipt all
	// run under one continuous ownership period.
	reads := 0
	require.NoError(t, state.SetMemoryDataReadError(fixture.paths, func(path string) error {
		if path == "repos/alpha/tasks/"+taskID+".yaml" {
			reads++
		}
		return nil
	}))
	stdout, stderr, err := fixture.execute("task", "run", taskID)

	assert.Equal(t, 1, reads)
	assert.ErrorIs(t, err, startErr)
	assert.Zero(t, captures)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "-- STEP: implement (agent) --")
	assert.Contains(t, stderr, "✗ Agent failed to start\n")
	assert.Contains(t, stderr, "Retry with: orpheus task run "+taskID)
	assert.NotContains(t, stderr, "Agent failed to start (")
	assert.NotContains(t, stderr, "Agent exited")
	assert.NotContains(t, stderr, "Captured agent usage")
	final, _ := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 1)
	assert.Equal(t, taskstate.RunStatusFailed, final.Runs[0].Status)
	assert.Zero(t, final.Runs[0].Execution.ChildPID)
	assert.NotNil(t, final.Runs[0].Execution.FinishedAt)
	assertEventTypes(t, final.Events, taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventRunStartFailed)
	assert.Contains(t, final.Events[2].Error, "missing executable")
}

func TestIntegrationWorkflowTaskRunHeaderFailurePreventsLaunchAndRecordsFailedStart(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.configureImplementer("recorder", agent.Profile{Command: "unused-agent"})
	captures := 0
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		captures++
		return aCapturedPiUsage()
	}
	command := cli.NewRootCommandWithOptions(fixture.options)
	command.SetIn(bytes.NewReader(nil))
	command.SetOut(new(bytes.Buffer))
	command.SetErr(failingReviewHeaderWriter{"implement", errors.New("output unavailable")})
	command.SetArgs([]string{"task", "run", taskID})

	err := command.Execute()

	assert.ErrorContains(t, err, "render workflow context")
	assert.ErrorContains(t, err, "output unavailable")
	assert.Zero(t, captures)
	assert.Empty(t, fixture.agent.launches)
	final, _ := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 1)
	assert.Equal(t, taskstate.RunStatusFailed, final.Runs[0].Status)
	assert.NotNil(t, final.Runs[0].Execution.FinishedAt)
	assertEventTypes(t, final.Events, taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventRunStartFailed)
	assert.Contains(t, final.Events[2].Error, "output unavailable")
}

func TestIntegrationWorkflowTaskRunExecutionBookkeepingUnknownStatesAndOutcomeWriteErrors(t *testing.T) {
	t.Run("unresolved exit reports unknown process outcome without duration and still confirms saved usage", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.configureImplementer("builder", agent.Profile{Command: "builder"})
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}
		f.options.Dependencies.AgentLauncher = progressTestLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
			if opts.OnStart != nil {
				if err := opts.OnStart(4242); err != nil {
					return err
				}
			}
			// Deliberately omit OnExit so the process outcome remains unresolved.
			return nil
		})

		_, stderr, err := f.execute("task", "run", taskID)
		require.ErrorContains(t, err, "unresolved")
		assert.Contains(t, stderr, "  ! Agent process outcome unknown\n")
		assert.Contains(t, stderr, "    Inspect: orpheus task show workflow "+taskID+"\n")
		assert.NotContains(t, stderr, "Agent process outcome unknown (")
		assert.NotContains(t, stderr, "Agent failed to start")
		assert.NotContains(t, stderr, "Agent exited")
		assert.Contains(t, stderr, "  ✓ Captured agent usage and costs\n")

		final, _ := f.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, taskstate.RunStatusRunning, final.Runs[0].Status, "unresolved exit must keep RunningProcess")
		assert.Equal(t, aCapturedPiUsage().Usage, final.Runs[0].Execution.Usage, "usage remains recorded despite unresolved exit")
		assert.Empty(t, final.Reviews, "unresolved exit must not proceed to capture or review")
	})

	t.Run("failed state reads after observed exit report unknown completion state instead of missing completion", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			agentErr    error
			wantOutcome string
			forbid      []string
		}{
			{
				name:        "zero exit",
				wantOutcome: "  ! Agent exited successfully; completion state unknown (",
				forbid:      []string{"without completion", "Agent exited with error", "Captured agent usage"},
			},
			{
				name:        "nonzero exit",
				agentErr:    errors.New("agent crashed"),
				wantOutcome: "  ✗ Agent exited with error; completion state unknown (",
				forbid:      []string{"without completion", "after submitting completion", "Agent exited successfully", "Captured agent usage"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				taskID := f.withOpenTask()
				repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
				readErr := errors.New("state file unreadable")
				f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("work.txt", "done\n") })
				f.agent.outcomes[0].err = tc.agentErr
				f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
					require.NoError(t, state.SetMemoryDataReadError(f.paths, func(path string) error {
						if path == "repos/alpha/tasks/"+taskID+".yaml" {
							return readErr
						}
						return nil
					}))
					return aCapturedPiUsage()
				}

				_, stderr, err := f.execute("task", "run", taskID)
				require.NoError(t, state.SetMemoryDataReadError(f.paths, nil))
				require.ErrorIs(t, err, readErr)
				if tc.agentErr != nil {
					require.ErrorIs(t, err, tc.agentErr)
				}
				assert.Contains(t, stderr, tc.wantOutcome)
				assert.Contains(t, stderr, "    Inspect: orpheus task show workflow "+taskID+"\n")
				for _, forbidden := range tc.forbid {
					assert.NotContains(t, stderr, forbidden)
				}

				final, _ := f.loadFinalTask(taskID)
				require.Len(t, final.Runs, 1)
				assert.Equal(t, taskstate.RunStatusRunning, final.Runs[0].Status, "failed state reads must leave process running")
				assert.Nil(t, final.Runs[0].Execution.Usage, "failed state reads must leave usage unsaved")
				assert.Empty(t, final.Reviews, "bookkeeping failure must not proceed to capture or review")
			})
		}
	})

	t.Run("usage save failure after zero exit with completion keeps zero-exit outcome without usage confirmation", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("work.txt", "done\n") })
		usageSaveErr := errors.New("usage write failed")
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}
		f.rejectWorkWrite(taskID, usageSaveErr, func(w *work.Workflow) bool {
			p, ok := w.LastPhase().(*work.ImplementationPhase)
			return ok && p.Execution.Usage != nil
		})

		_, stderr, err := f.execute("task", "run", taskID)
		require.ErrorIs(t, err, usageSaveErr)
		assert.Contains(t, stderr, "  ✓ Agent finished successfully (")
		assert.NotContains(t, stderr, "Agent exited with error", "bookkeeping error must not imply nonzero exit")
		assert.NotContains(t, stderr, "Captured agent usage", "failed usage write must not claim saved usage")

		final, _ := f.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status, "process observation still commits after usage save failure")
		assert.NotNil(t, final.Runs[0].Completion)
		assert.Nil(t, final.Runs[0].Execution.Usage, "failed usage write must leave usage unsaved")
		assert.Empty(t, final.Reviews, "bookkeeping failure must not proceed to capture")
	})

	t.Run("process save failure after usage commit keeps completed zero-exit outcome and saved usage", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("work.txt", "done\n") })
		processSaveErr := errors.New("process exit write failed")
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}
		f.rejectWorkWrite(taskID, processSaveErr, func(w *work.Workflow) bool {
			p, ok := w.LastPhase().(*work.ImplementationPhase)
			if !ok {
				return false
			}
			_, exited := p.Execution.Process.(*work.ExitedProcess)
			return exited
		})

		_, stderr, err := f.execute("task", "run", taskID)
		require.ErrorIs(t, err, processSaveErr)
		assert.Contains(t, stderr, "  ✓ Agent finished successfully (")
		assert.NotContains(t, stderr, "completion state unknown", "committed usage state still proves completion was recorded")
		assert.NotContains(t, stderr, "Agent exited with error", "process save error must not imply nonzero exit")
		assert.Contains(t, stderr, "  ✓ Captured agent usage and costs\n")

		final, _ := f.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, aCapturedPiUsage().Usage, final.Runs[0].Execution.Usage, "usage remains persisted despite process save failure")
		assert.Equal(t, taskstate.RunStatusRunning, final.Runs[0].Status, "failed process save must leave process running")
		assert.NotNil(t, final.Runs[0].Completion, "completion remains preserved")
		assert.Empty(t, final.Reviews, "process save failure must not proceed to capture or review")
	})

	t.Run("outcome write failures during execution or capture do not interrupt saving or review", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			trigger string
		}{
			{name: "execution outcome", trigger: "Agent finished successfully"},
			{name: "capture outcome", trigger: "Committed R1 for review"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				taskID := f.withOpenTask()
				repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
				f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("work.txt", "done\n") })
				f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
					return aCapturedPiUsage()
				}

				writeErr := errors.New("stderr outcome write failed")
				writeHits := 0
				err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: tc.trigger, err: writeErr, hits: &writeHits}, "task", "run", taskID)
				require.NoError(t, err, "outcome write failure must be logged without failing workflow")
				assert.Equal(t, 1, writeHits, "injected outcome write error must fire")
				final, _ := f.loadFinalTask(taskID)
				require.Len(t, final.Runs, 1)
				assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status)
				assert.NotEmpty(t, final.Runs[0].Completion.Commit)
				assert.Equal(t, aCapturedPiUsage().Usage, final.Runs[0].Execution.Usage)
				assert.IsType(t, &work.ReviewPhase{}, final.Work.ActiveWorkflow().LastPhase(), "workflow still saved output and entered Review")
			})
		}
	})
}

type progressTestLauncherFunc func(context.Context, agentexec.Command, agentexec.LaunchOptions) error

func (f progressTestLauncherFunc) Run(ctx context.Context, command agentexec.Command, opts agentexec.LaunchOptions) error {
	return f(ctx, command, opts)
}
