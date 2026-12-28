package implementation

import (
	"context"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// InspectRun applies the shared attached-execution policy to a running implementer.
func InspectRun(run taskstate.RunAttempt, probe phaseexec.ProcessProbe) phaseexec.AttachedExecutionInspection {
	if run.Status != taskstate.RunStatusRunning {
		return phaseexec.AttachedExecutionInspection{Condition: phaseexec.AttachedExecutionNotRunning}
	}
	return phaseexec.InspectAttachedExecution(run.Execution, probe)
}

// ExecutionRecovery selects one process inspection and records only a proven
// interruption. The observation is transient; restart inspects saved facts again.
type ExecutionRecovery struct {
	Trigger  string
	Probe    phaseexec.ProcessProbe
	observed *phaseexec.AttachedExecutionInspection
}

func (s *ExecutionRecovery) Next(current work.State) (phaseexec.Selection[struct{}, phaseexec.AttachedExecutionInspection], error) {
	if s.observed != nil {
		return phaseexec.Return[struct{}](*s.observed), nil
	}
	run, active, err := activeRecoveryRun(current)
	if err != nil {
		return phaseexec.Selection[struct{}, phaseexec.AttachedExecutionInspection]{}, err
	}
	if !active {
		return phaseexec.Return[struct{}](phaseexec.AttachedExecutionInspection{Condition: phaseexec.AttachedExecutionNotRunning}), nil
	}
	return phaseexec.Run[struct{}, phaseexec.AttachedExecutionInspection](s.reconcileOperation(run)), nil
}

func (s *ExecutionRecovery) reconcileOperation(run taskstate.RunAttempt) phaseexec.Operation {
	return phaseexec.Operation{
		Name: "reconcile implementation run",
		Prepare: func(*work.State) (phaseexec.Prepared, error) {
			return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
				inspection := InspectRun(run, s.Probe)
				s.observed = &inspection
				if inspection.Condition != phaseexec.AttachedExecutionRecoverable {
					return phaseexec.Result{}
				}
				return phaseexec.Result{Update: InterruptionChange(run.Address, inspection.Reason, s.Trigger)}
			}}, nil
		},
	}
}

func activeRecoveryRun(current work.State) (taskstate.RunAttempt, bool, error) {
	projected, err := taskstate.Project(current)
	if err != nil {
		return taskstate.RunAttempt{}, false, err
	}
	run, ok := taskstate.ActiveRun(projected)
	return run, ok, nil
}

// InterruptionChange preserves process identity while retaining a safely
// reconciled disappearance, rather than fabricating a native exit.
func InterruptionChange(owner work.AttemptRef, reason, trigger string) phaseexec.Change {
	at := time.Now().UTC()
	return func(current *work.State) (bool, error) {
		phase, err := currentImplementation(current, owner)
		if err != nil {
			return false, err
		}
		phase.Execution.Process = &work.InterruptedProcess{At: at, Reason: reason, Trigger: trigger}
		return true, nil
	}
}

// ReconcileRun keeps the existing mutation scope and returns actual inspection
// evidence even if its receipt fails. It never retries an external observation.
func ReconcileRun(ctx context.Context, runner phaseexec.Runner, trigger string, probe phaseexec.ProcessProbe) (phaseexec.AttachedExecutionInspection, error) {
	phase := ExecutionRecovery{Trigger: trigger, Probe: probe}
	current, err := runner.Load(ctx)
	if err != nil {
		return phaseexec.AttachedExecutionInspection{}, err
	}
	for {
		selected, err := phase.Next(current)
		if err != nil {
			return phaseexec.AttachedExecutionInspection{}, err
		}
		if op, ok := selected.Operation(); ok {
			current, err = runner.Execute(ctx, current, op)
			if err != nil {
				var inspection phaseexec.AttachedExecutionInspection
				if phase.observed != nil {
					inspection = *phase.observed
				}
				return inspection, err
			}
			continue
		}
		inspection, _ := selected.Outcome()
		return inspection, nil
	}
}
