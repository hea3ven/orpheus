package work

import "time"

// RepairBudgetStop records that an agent send-back reached the autonomous limit.
type RepairBudgetStop struct {
	At      time.Time
	Used    int
	Maximum int
}

// AgentReviewHandoff records the manual assessment opened at a budget stop.
// The two actual attempts bound the skipped slots in the captured contract.
// The manual decision is the sole authority for accepting the skips and override.
type AgentReviewHandoff struct {
	At            time.Time
	ReviewerStep  int
	ManualStep    int
	BuiltinManual bool
}

// SkippedSlots returns the contract positions not run due to the handoff.
func (p *ReviewPhase) SkippedSlots() []int {
	h := p.AgentHandoff
	if h == nil {
		return nil
	}
	from, _ := reviewSlot(p.Steps[h.ReviewerStep])
	to, _ := reviewSlot(p.Steps[h.ManualStep])
	var slots []int
	for slot := from + 1; slot < to; slot++ {
		slots = append(slots, slot)
	}
	return slots
}

// AutomatedDecisionPauseKind distinguishes an explicit pause from unavailable
// input. Neither kind blocks the task in its authoritative task source.
type AutomatedDecisionPauseKind string

const (
	DecisionPaused           AutomatedDecisionPauseKind = "operator_paused"
	DecisionInputUnavailable AutomatedDecisionPauseKind = "input_unavailable"
)

// AutomatedDecisionPause is an observation owned by the automated step whose
// reported blockers were awaiting disposition, not a generic interaction record.
type AutomatedDecisionPause struct {
	At   time.Time
	Kind AutomatedDecisionPauseKind
}

func decisionPauses(step ReviewStep) []AutomatedDecisionPause {
	switch step := step.(type) {
	case *CheckStep:
		if step != nil {
			return step.DecisionPauses
		}
	case *AgentReviewStep:
		if step != nil {
			return step.DecisionPauses
		}
	}
	return nil
}

func (v *validator) agentHandoff(p *ReviewPhase, contract *ReviewContract) {
	h := p.AgentHandoff
	if h == nil {
		return
	}
	v.check(len(p.RepairBudgetStops) > 0 && !h.At.Before(p.RepairBudgetStops[len(p.RepairBudgetStops)-1].At), "agent review handoff requires a preceding budget stop")
	reviewer, err := element(p.Steps, h.ReviewerStep)
	manual, manualErr := element(p.Steps, h.ManualStep)
	if err != nil || manualErr != nil || h.ManualStep != h.ReviewerStep+1 {
		v.check(false, "agent review handoff requires adjacent reviewer and manual attempts")
		return
	}
	from, agent := (*reviewer).(*AgentReviewStep)
	to, operator := (*manual).(*ManualReviewStep)
	if !agent || from == nil || !operator || to == nil || from.Slot >= to.Slot || from.Slot < 0 || to.Slot >= len(contract.Slots) {
		v.check(false, "agent review handoff requires a reviewer followed by a later manual slot")
		return
	}
	v.check(!h.At.IsZero() && from.Verdict != nil && from.Verdict.Decision == VerdictSendBack && stepOutcome(from, h.At) == StepChangesRequired, "agent review handoff requires a verified send-back")
	v.check(to.Decision == nil || !stepTime(to).Before(h.At), "handoff assessment predates the handoff")
	v.check(!contract.Slots[to.Slot].RepairAssessment, "agent review handoff cannot use a kept-check assessment")
	for _, slot := range contract.Slots[from.Slot+1 : to.Slot] {
		v.check(slot.Kind != ReviewManual, "agent review handoff must use the next manual slot")
	}
	for _, step := range p.Steps {
		slot, _ := reviewSlot(step)
		v.check(slot <= from.Slot || slot >= to.Slot, "a slot skipped at the agent review handoff cannot have run")
	}
	if h.BuiltinManual {
		v.check(to.Slot == len(contract.Slots)-1, "built-in handoff assessment must be the final slot")
	}
}

func (v *validator) reviewPolicy(p *ReviewPhase) {
	previous := p.StartedAt
	for _, stop := range p.RepairBudgetStops {
		v.check(!stop.At.IsZero() && !stop.At.Before(previous), "repair budget stops require ordered observation times after review entry")
		v.check(stop.Maximum > 0 && stop.Used >= stop.Maximum, "repair budget stop requires actual consumed and maximum attempts")
		previous = stop.At
	}
	for _, step := range p.Steps {
		previous = p.StartedAt
		for _, pause := range decisionPauses(step) {
			v.check(pause.Kind == DecisionPaused || pause.Kind == DecisionInputUnavailable, "unknown automated decision pause kind")
			v.check(!pause.At.IsZero() && !pause.At.Before(previous), "decision pauses require ordered observation times after review entry")
			previous = pause.At
		}
	}
}
