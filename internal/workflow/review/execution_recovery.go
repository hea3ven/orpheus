package review

import (
	"context"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

const reconcileReviewLockOperation = "reconcile review execution"

// Execution identifies the sole recoverable boundary: a running
// agent-review step in the latest running review attempt.
type Execution struct {
	Attempt   int
	StepName  string
	Execution taskstate.AgentExecution
}

// ActiveExecution returns an execution only when its containing review
// is the latest running attempt.
func ActiveExecution(taskState taskstate.TaskState) (Execution, bool) {
	latest, ok := taskstate.LatestReview(taskState)
	if !ok {
		return Execution{}, false
	}
	for index := len(latest.Steps) - 1; index >= 0; index-- {
		step := latest.Steps[index]
		if step.Kind != taskstate.ReviewStepKindAgentReview || step.Execution == nil {
			continue
		}
		if step.Execution.Purpose != taskstate.AgentExecutionPurposeReview || step.Execution.Status != taskstate.RunStatusRunning {
			continue
		}
		return Execution{Attempt: latest.Attempt, StepName: step.Name, Execution: *step.Execution}, true
	}
	return Execution{}, false
}

// ExecutionRecovery observes the current reviewer under the existing mutation
// scope. Its observation is invocation-local, not a persisted recovery cursor.
type ExecutionRecovery struct {
	Trigger  string
	Probe    phaseexec.ProcessProbe
	observed *phaseexec.AttachedExecutionInspection
}

// Next returns inspection work or its semantic recovery boundary.
func (s *ExecutionRecovery) Next(current work.State) (phaseexec.Selection[struct{}, phaseexec.AttachedExecutionInspection], error) {
	if s.observed != nil {
		return phaseexec.Return[struct{}](*s.observed), nil
	}
	projected, err := taskstate.Project(current)
	if err != nil {
		return phaseexec.Selection[struct{}, phaseexec.AttachedExecutionInspection]{}, err
	}
	execution, ok := ActiveExecution(projected)
	if !ok {
		return phaseexec.Return[struct{}](phaseexec.AttachedExecutionInspection{Condition: phaseexec.AttachedExecutionNotRunning}), nil
	}
	return phaseexec.Run[struct{}, phaseexec.AttachedExecutionInspection](s.reconcileOperation(execution)), nil
}

func (s *ExecutionRecovery) reconcileOperation(execution Execution) phaseexec.Operation {
	return phaseexec.Operation{
		Name: reconcileReviewLockOperation,
		Prepare: func(*work.State) (phaseexec.Prepared, error) {
			return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
				inspection := phaseexec.InspectAttachedExecution(execution.Execution, s.Probe)
				s.observed = &inspection
				if inspection.Condition != phaseexec.AttachedExecutionRecoverable {
					return phaseexec.Result{}
				}
				return phaseexec.Result{Update: InterruptionChange(execution.Execution.Address, inspection.Reason, s.Trigger)}
			}}, nil
		},
	}
}

// InterruptionChange retains a safely reconciled reviewer process observation.
// The containing review's failed outcome is derived from that same saved fact.
func InterruptionChange(owner work.AttemptRef, reason, trigger string) phaseexec.Change {
	at := time.Now().UTC()
	return func(current *work.State) (bool, error) {
		_, phase, err := currentReview(current, owner)
		if err != nil {
			return false, err
		}
		step := phase.Steps[*owner.Step].(*work.AgentReviewStep)
		step.Execution.Process = &work.InterruptedProcess{At: at, Reason: reason, Trigger: trigger}
		return true, nil
	}
}

// ReconcileExecution revalidates the latest review under task ownership.
// Its runner returns committed recovery observations directly to Next.
func ReconcileExecution(ctx context.Context, runner phaseexec.Runner, trigger string, probe phaseexec.ProcessProbe) (phaseexec.AttachedExecutionInspection, error) {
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
