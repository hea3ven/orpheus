package review

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// ContinueHeld selects the effective mode for an existing Review. The caller
// holds the mutation lock and validates invocation options against that mode
// before Review captures forward requirements. Replacement leaves the old
// contract alone and defers checkout admission to the fresh Review.
func ContinueHeld(ctx context.Context, runner phaseexec.Runner, current work.State, owner work.AttemptRef, git ReviewCandidateGit, validate func(AdmissionMode) error) (work.State, AdmissionMode, error) {
	replace, err := pausedCheckCommitChanged(ctx, current, owner, git)
	if err != nil {
		return current, AdmissionResume, err
	}
	mode := AdmissionResume
	if replace {
		mode = AdmissionReplacePausedCheck
	}
	if err := validate(mode); err != nil || replace {
		return current, mode, err
	}
	updated, err := runner.ExecuteHeld(ctx, current, captureForwardRequirements(runner.Paths, owner))
	return updated, mode, err
}

func captureForwardRequirements(paths state.Paths, owner work.AttemptRef) phaseexec.Operation {
	return phaseexec.Operation{Name: "capture forward review requirements", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		w, phase, err := currentReview(current, owner)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		paused, err := reviewAt(*current, owner)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		if _, forced := repairAssessmentStep(paused); forced {
			return phaseexec.Prepared{}, nil
		}
		return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
			pipeline, err := resolveRecordedTaskReviewPipeline(paths, paused)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			contract, err := forwardContract(pipeline, w.ReviewContracts[phase.Contract], phase.Steps, paused)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			return phaseexec.Result{Update: continueChange(owner, contract, current.Version)}
		}}, nil
	}}
}

func forwardContract(pipeline Pipeline, prior work.ReviewContract, steps []work.ReviewStep, paused taskstate.ReviewAttempt) (work.ReviewContract, error) {
	start, err := ContinuationIndex(pipeline, paused)
	if err != nil {
		return work.ReviewContract{}, err
	}
	if len(steps) == 0 && prior.Slots[0].Kind != work.ReviewStepKind(pipeline.Steps[start].Kind) {
		return work.ReviewContract{}, fmt.Errorf("%w: current review step %q changed type from %q; restore its type in config.yaml", ErrInvalidExecution, paused.Step, prior.Slots[0].Kind)
	}
	// Slot addresses belong to retained history, not the live configuration's
	// prefix. A restarted slot can have several actual attempts at one address.
	prefix := 0
	for _, step := range steps {
		var slot int
		switch step := step.(type) {
		case *work.CheckStep:
			slot = step.Slot
		case *work.AgentReviewStep:
			slot = step.Slot
		case *work.ManualReviewStep:
			slot = step.Slot
		}
		prefix = max(prefix, slot+1)
	}
	contract := prior
	contract.Slots = append([]work.ReviewSlot(nil), prior.Slots[:prefix]...)
	if len(steps) > 0 {
		start++
	}
	for _, step := range pipeline.Steps[start:] {
		contract.Slots = append(contract.Slots, work.ReviewSlot{Kind: work.ReviewStepKind(step.Kind), ConfigKey: step.Name})
	}
	return contract, nil
}

// The existing version check protects the selected saved input. No started
// slot or historical definition is rewritten when the forward contract changes.
func continueChange(owner work.AttemptRef, contract work.ReviewContract, expected work.StateVersion) phaseexec.Change {
	contract.Slots = append([]work.ReviewSlot(nil), contract.Slots...)
	return func(current *work.State) (bool, error) {
		if current.Version != expected {
			return false, errors.New("review continuation is stale; inspect current work before retrying")
		}
		w, phase, err := currentReview(current, owner)
		if err != nil {
			return false, err
		}
		if reflect.DeepEqual(w.ReviewContracts[phase.Contract], contract) {
			return false, nil
		}
		phase.Contract = len(w.ReviewContracts)
		w.ReviewContracts = append(w.ReviewContracts, contract)
		return true, nil
	}
}

func reviewAt(current work.State, owner work.AttemptRef) (taskstate.ReviewAttempt, error) {
	if _, _, err := currentReview(&current, owner); err != nil {
		return taskstate.ReviewAttempt{}, err
	}
	projected, err := taskstate.Project(current)
	if err != nil {
		return taskstate.ReviewAttempt{}, err
	}
	latest, ok := taskstate.LatestReview(projected)
	if !ok {
		return taskstate.ReviewAttempt{}, fmt.Errorf("%w: current review phase is missing", ErrInvalidExecution)
	}
	return latest, nil
}
