package review

import (
	"context"
	"slices"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func endedWithAgentSendBack(attempt taskstate.ReviewAttempt) bool {
	return len(attempt.Steps) > 0 && attempt.Steps[len(attempt.Steps)-1].Verdict != nil &&
		attempt.Steps[len(attempt.Steps)-1].Verdict.Decision == work.VerdictSendBack
}

func savedAgentCapStop(attempt taskstate.ReviewAttempt) bool {
	return attempt.AutonomousBudgetExhausted && attempt.AgentHandoff == nil && endedWithAgentSendBack(attempt)
}

// openAgentHandoff saves the capped verdict's manual successor and its skipped
// requirements together. A nil stop uses the historical stop already recorded.
func openAgentHandoff(paths state.Paths, attempt taskstate.ReviewAttempt, stop *work.RepairBudgetStop) phaseexec.Operation {
	return phaseexec.Operation{Name: "open manual review at autonomous limit", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		w, phase, err := currentReview(current, attempt.Address)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
			pipeline, err := resolveRecordedTaskReviewPipeline(paths, attempt)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			contract, err := forwardContract(pipeline, w.ReviewContracts[phase.Contract], phase.Steps, attempt)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			return phaseexec.Result{Update: agentHandoffChange(attempt, contract, stop)}
		}}, nil
	}}
}

func agentHandoffChange(attempt taskstate.ReviewAttempt, contract work.ReviewContract, stop *work.RepairBudgetStop) phaseexec.Change {
	from := attempt.Steps[len(attempt.Steps)-1].Slot + 1
	manual := slices.IndexFunc(contract.Slots[from:], func(slot work.ReviewSlot) bool { return slot.Kind == work.ReviewManual })
	fallback := manual == -1
	if fallback {
		manual = len(contract.Slots) - from
		builtin := BuiltinManualPipeline().Steps[0]
		contract.Slots = append(contract.Slots, work.ReviewSlot{Kind: work.ReviewManual, ConfigKey: builtin.Name})
	}
	return func(current *work.State) (bool, error) {
		w, phase, err := currentReview(current, attempt.Address)
		if err != nil {
			return false, err
		}
		at := time.Now().UTC()
		if stop != nil {
			phase.RepairBudgetStops = append(phase.RepairBudgetStops, work.RepairBudgetStop{At: at, Used: stop.Used, Maximum: stop.Maximum})
		}
		if !slices.Equal(w.ReviewContracts[phase.Contract].Slots, contract.Slots) {
			phase.Contract = len(w.ReviewContracts)
			w.ReviewContracts = append(w.ReviewContracts, contract)
		}
		phase.AgentHandoff = &work.AgentReviewHandoff{At: at, ReviewerStep: len(phase.Steps) - 1, ManualStep: len(phase.Steps), BuiltinManual: fallback}
		phase.Steps = append(phase.Steps, &work.ManualReviewStep{Slot: from + manual, InspectionPending: new(false)})
		return true, nil
	}
}

// handoffFallbackStep resolves the recorded built-in assessment without
// looking up a configured step. A subsequent follow-up uses the real pipeline.
func handoffFallbackStep(attempt taskstate.ReviewAttempt) (Step, bool) {
	if h := attempt.AgentHandoff; h != nil && h.BuiltinManual {
		return BuiltinManualPipeline().Steps[0], true
	}
	return Step{}, false
}
