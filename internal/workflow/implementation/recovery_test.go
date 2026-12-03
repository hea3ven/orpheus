package implementation_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInspectImplementationRun(t *testing.T) {
	tests := []struct {
		name      string
		run       taskstate.RunAttempt
		probe     phaseexec.ProcessProbe
		condition phaseexec.AttachedExecutionCondition
		reason    string
	}{
		{name: "legacy run is unverifiable", run: runningRecoveryRun(0, 0), condition: phaseexec.AttachedExecutionUnverifiable, reason: "missing_supervisor_pid_legacy_run"},
		{name: "missing probe is unverifiable", run: runningRecoveryRun(10, 20), condition: phaseexec.AttachedExecutionUnverifiable, reason: "process_observation_unavailable"},
		{name: "live supervisor blocks recovery", run: runningRecoveryRun(10, 0), probe: recoveryProbe(map[int]agentexec.ProcessLiveness{10: agentexec.ProcessLive}), condition: phaseexec.AttachedExecutionLive, reason: "supervisor_pid_live"},
		{name: "missing child is assumed not started", run: runningRecoveryRun(10, 0), probe: recoveryProbe(map[int]agentexec.ProcessLiveness{10: agentexec.ProcessAbsent}), condition: phaseexec.AttachedExecutionRecoverable, reason: "supervisor_absent_child_pid_not_recorded_assume_not_started"},
		{name: "live child blocks recovery", run: runningRecoveryRun(10, 11), probe: recoveryProbe(map[int]agentexec.ProcessLiveness{10: agentexec.ProcessAbsent, 11: agentexec.ProcessLive}), condition: phaseexec.AttachedExecutionLive, reason: "child_pid_live"},
		{name: "missing supervisor and child recover", run: runningRecoveryRun(10, 11), probe: recoveryProbe(map[int]agentexec.ProcessLiveness{10: agentexec.ProcessAbsent, 11: agentexec.ProcessAbsent}), condition: phaseexec.AttachedExecutionRecoverable, reason: "supervisor_and_child_pids_absent"},
		{name: "probe error is unverifiable", run: runningRecoveryRun(10, 11), probe: func(int) (agentexec.ProcessLiveness, error) {
			return agentexec.ProcessUnknown, errors.New("permission denied")
		}, condition: phaseexec.AttachedExecutionUnverifiable, reason: "supervisor_pid_probe_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := implementation.InspectRun(tt.run, tt.probe)
			if got.Condition != tt.condition || got.Reason != tt.reason {
				t.Fatalf("inspection = %#v, want condition=%q reason=%q", got, tt.condition, tt.reason)
			}
		})
	}
}

func TestReconcileImplementationRunRequiresExpectedActiveAttempt(t *testing.T) {
	runner, _, run := runningImplementationFixture(t)

	inspection, err := implementation.ReconcileRun(t.Context(), runner, run.Attempt+1, "doctor_fix", recoveryProbe(map[int]agentexec.ProcessLiveness{10: agentexec.ProcessAbsent}))
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if inspection.Condition != phaseexec.AttachedExecutionNotRunning {
		t.Fatalf("inspection = %#v, want not running due to attempt mismatch", inspection)
	}
	loaded, err := workfixture.NewStore(runner.Paths).Load("alpha", "op-1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.Runs[0].Status != taskstate.RunStatusRunning {
		t.Fatalf("run status = %q, want unchanged running", loaded.Runs[0].Status)
	}
}

func TestImplementationRecoveryAdoptsExitRecordedAfterSelection(t *testing.T) {
	runner, initial, run := runningImplementationFixture(t)
	probed := false
	recovery := implementation.ExecutionRecovery{Trigger: "task_run", Probe: func(int) (agentexec.ProcessLiveness, error) {
		probed = true
		return agentexec.ProcessAbsent, nil
	}}
	selected, err := recovery.Next(initial)
	require.NoError(t, err)
	op, ok := selected.Operation()
	require.True(t, ok)
	store := workfixture.NewStore(runner.Paths)
	_, err = store.CompleteImplementation(run.Address, taskstate.CompleteRunOptions{CommitSubject: "fix: complete the task", CommitBody: "Record completed work.", PRDescription: "Completed work."})
	require.NoError(t, err)
	_, err = store.ObserveProcess(run.Address, &workmodel.ExitedProcess{Code: new(0), At: time.Now().UTC()}, 11)
	require.NoError(t, err)
	committed, err := runner.Load(t.Context())
	require.NoError(t, err)

	current, err := runner.Execute(t.Context(), initial, op)

	require.NoError(t, err)
	assert.False(t, probed, "recorded exit makes PID inspection unnecessary")
	assert.Equal(t, committed, current, "the next turn receives the independent handoff and exit")
	saved, err := runner.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, committed, saved, "recovery cannot overwrite the terminal checkpoint")
	selected, err = recovery.Next(current)
	require.NoError(t, err)
	inspection, ok := selected.Outcome()
	require.True(t, ok)
	assert.Equal(t, phaseexec.AttachedExecutionNotRunning, inspection.Condition)
	assert.NoError(t, current.CheckOutputCapture(run.Address), "the completed effort can proceed to capture")
}

func runningImplementationFixture(t *testing.T) (phaseexec.Runner, workmodel.State, taskstate.RunAttempt) {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	runner := phaseexec.Runner{Paths: paths, Store: workstate.NewStore(paths), RepositoryID: "alpha", TaskID: "op-1"}
	run, err := workfixture.NewStore(paths).SeedImplementation("alpha", "op-1", implementation.Reservation{Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "implementer", SupervisorPID: 10})
	require.NoError(t, err)
	initial, err := runner.Load(t.Context())
	require.NoError(t, err)
	return runner, initial, run
}

func runningRecoveryRun(supervisorPID, childPID int) taskstate.RunAttempt {
	return taskstate.RunAttempt{Attempt: 1, Status: taskstate.RunStatusRunning, Execution: taskstate.AgentExecution{
		SupervisorPID: supervisorPID,
		ChildPID:      childPID,
	}}
}

func recoveryProbe(values map[int]agentexec.ProcessLiveness) phaseexec.ProcessProbe {
	return func(pid int) (agentexec.ProcessLiveness, error) {
		return values[pid], nil
	}
}
