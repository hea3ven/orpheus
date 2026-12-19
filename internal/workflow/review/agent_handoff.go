package review

import (
	"slices"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

const LimitInputKind = "repair_limit"

type RouteAnswer struct{ Route work.LimitRoute }

func (RouteAnswer) reviewAnswer() {}

type RouteOption struct {
	Route                    work.LimitRoute
	Label, Next, Unavailable string
	Skipped                  []string
}

func endedWithAgentSendBack(attempt taskstate.ReviewAttempt) bool {
	return len(attempt.Steps) > 0 && attempt.Steps[len(attempt.Steps)-1].Verdict != nil && attempt.Steps[len(attempt.Steps)-1].Verdict.Decision == work.VerdictSendBack
}

func savedAgentCapStop(attempt taskstate.ReviewAttempt) bool {
	if attempt.Status != taskstate.ReviewStatusBlocked || !endedWithAgentSendBack(attempt) {
		return false
	}
	last := attempt.Steps[len(attempt.Steps)-1]
	return last.BudgetStop != nil && last.LimitDecision == nil
}

// Stop before selecting a successor. On retry the verified verdict still owns
// this question, even when the operator changes the configured budget.
func recordLimit(attempt taskstate.ReviewAttempt, used, maximum int) phaseexec.Operation {
	return phaseexec.Operation{Name: "record autonomous repair limit", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		_, p, err := currentReview(current, attempt.Address)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		p.RepairBudgetStops = append(p.RepairBudgetStops, work.RepairBudgetStop{At: time.Now().UTC(), Used: used, Maximum: maximum, ReviewerStep: len(p.Steps) - 1})
		return phaseexec.Prepared{Changed: true}, nil
	}}
}

func limitRoutes(w *work.Workflow, p *work.ReviewPhase) []RouteOption {
	sender := p.Steps[len(p.Steps)-1].(*work.AgentReviewStep)
	slots := w.ReviewContracts[p.Contract].Slots
	routes := []RouteOption{{Route: work.LimitRepair, Label: "Send back to implementer"}}
	remaining := slots[sender.Slot+1:]
	if len(remaining) > 0 && remaining[0].Kind != work.ReviewManual {
		routes = append(routes, RouteOption{Route: work.LimitContinue, Label: "Override " + slots[sender.Slot].ConfigKey + " only", Next: remaining[0].ConfigKey})
	}
	manual := RouteOption{Route: work.LimitManual, Label: "Go straight to manual", Next: BuiltinManualPipeline().Steps[0].Name + " (built-in)"}
	for _, slot := range remaining {
		if slot.Kind == work.ReviewManual {
			manual.Next = slot.ConfigKey
			break
		}
		manual.Skipped = append(manual.Skipped, slot.ConfigKey)
	}
	return append(routes, manual)
}

func applyRoute(current *work.State, owner work.AttemptRef, route work.LimitRoute, at time.Time) (bool, error) {
	w, p, err := currentReview(current, owner)
	if err != nil {
		return false, err
	}
	sender := p.Steps[*owner.Step].(*work.AgentReviewStep)
	sender.LimitDecision = &work.LimitDecision{At: at, Route: route}
	if route != work.LimitManual {
		return true, nil
	}
	contract := w.ReviewContracts[p.Contract]
	slot := sender.Slot + 1
	for slot < len(contract.Slots) && contract.Slots[slot].Kind != work.ReviewManual {
		slot++
	}
	fallback := slot == len(contract.Slots)
	if fallback {
		builtin := BuiltinManualPipeline().Steps[0]
		contract.Slots = append(slices.Clone(contract.Slots), work.ReviewSlot{Kind: work.ReviewManual, ConfigKey: builtin.Name})
		p.Contract = len(w.ReviewContracts)
		w.ReviewContracts = append(w.ReviewContracts, contract)
	}
	p.AgentHandoff = &work.AgentReviewHandoff{At: at, ReviewerStep: *owner.Step, ManualStep: len(p.Steps), BuiltinManual: fallback}
	p.Steps = append(p.Steps, &work.ManualReviewStep{Slot: slot, InspectionPending: new(false)})
	return true, nil
}

func handoffFallbackStep(attempt taskstate.ReviewAttempt) (Step, bool) {
	if h := attempt.AgentHandoff; h != nil && h.BuiltinManual {
		return BuiltinManualPipeline().Steps[0], true
	}
	return Step{}, false
}
