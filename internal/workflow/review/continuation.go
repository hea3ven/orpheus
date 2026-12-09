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

// Continue selects the effective admission mode under the mutation lock.
// A replacement leaves the paused review's contract unchanged. Validate the
// operator's options before capturing any forward requirements.
func Continue(paths state.Paths, owner work.AttemptRef, git ReviewCandidateGit, validate func(AdmissionMode) error, selected func(AdmissionMode)) phaseexec.Operation {
	return phaseexec.Operation{Name: "capture forward review requirements", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			replace, err := pausedCheckCommitChanged(ctx, *current, owner, git)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			mode := AdmissionResume
			if replace {
				mode = AdmissionReplacePausedCheck
			}
			if err := validate(mode); err != nil {
				return phaseexec.Result{Err: err}
			}
			selected(mode)
			if replace {
				return phaseexec.Result{}
			}
			return captureForwardRequirements(paths, current, owner)
		}}, nil
	}}
}

func captureForwardRequirements(paths state.Paths, current *work.State, owner work.AttemptRef) phaseexec.Result {
	w, phase, err := currentReview(current, owner)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	paused, err := reviewAt(*current, owner)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	if _, forced := repairAssessmentStep(paused); forced {
		return phaseexec.Result{}
	}
	if _, fallback := handoffFallbackStep(paused); fallback {
		return phaseexec.Result{}
	}
	pipeline, err := resolveRecordedTaskReviewPipeline(paths, paused)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	contract, err := forwardContract(pipeline, w.ReviewContracts[phase.Contract], phase.Steps, paused)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	return phaseexec.Result{Update: continueChange(owner, contract, current.Version)}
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
