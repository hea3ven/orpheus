package work

import "time"

// RepairBudgetStop records that an agent send-back reached the autonomous limit.
type RepairBudgetStop struct {
	At           time.Time
	Used         int
	Maximum      int
	ReviewerStep int // -1 for phase-level observations in pre-thread history.
}

// LimitDecision belongs to one verified send-back. A later reviewer may
// independently reach the limit on the same revision.
type LimitDecision struct {
	At    time.Time
	Route LimitRoute
}

type LimitRoute string

const (
	LimitRepair   LimitRoute = "repair"
	LimitContinue LimitRoute = "skip_sender"
	LimitManual   LimitRoute = "to_manual"
)

// AgentReviewHandoff records the manual assessment opened at a budget stop.
// The two actual attempts bound the skipped slots in the captured contract.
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
	v.check(hasBudgetStopFor(p.RepairBudgetStops, h.ReviewerStep, h.At), "agent review handoff requires a preceding budget stop")
	v.check(from.LimitDecision != nil && from.LimitDecision.Route == LimitManual && !h.At.Before(from.LimitDecision.At), "agent review handoff requires a direct manual limit decision")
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

func hasBudgetStopFor(stops []RepairBudgetStop, reviewerStep int, at time.Time) bool {
	for _, stop := range stops {
		if stop.ReviewerStep == reviewerStep && !at.Before(stop.At) {
			return true
		}
	}
	return false
}

func (v *validator) validateBudgetStop(p *ReviewPhase, stop RepairBudgetStop, previous time.Time, seen map[int]struct{}) {
	v.check(!stop.At.IsZero() && !stop.At.Before(previous), "repair budget stops require ordered observation times after review entry")
	v.check(stop.Maximum > 0 && stop.Used >= stop.Maximum, "repair budget stop requires actual consumed and maximum attempts")
	if v.historical && stop.ReviewerStep == -1 {
		return
	}
	step, err := element(p.Steps, stop.ReviewerStep)
	if err != nil {
		v.check(false, "repair budget stop requires a valid reviewer attempt")
		return
	}
	agent, ok := (*step).(*AgentReviewStep)
	if !ok || agent == nil || agent.Verdict == nil || agent.Verdict.Decision != VerdictSendBack || stepOutcome(agent, stop.At) != StepChangesRequired {
		v.check(false, "repair budget stop requires a verified reviewer send-back")
		return
	}
	_, duplicate := seen[stop.ReviewerStep]
	v.check(!duplicate, "repair budget stop cannot repeat for the same reviewer attempt")
	seen[stop.ReviewerStep] = struct{}{}
}

func (v *validator) reviewPolicy(p *ReviewPhase) {
	previous := p.StartedAt
	seenStops := make(map[int]struct{}, len(p.RepairBudgetStops))
	for _, stop := range p.RepairBudgetStops {
		v.validateBudgetStop(p, stop, previous, seenStops)
		previous = stop.At
	}
	for i, step := range p.Steps {
		if agent, ok := step.(*AgentReviewStep); ok && agent != nil && agent.LimitDecision != nil {
			d := agent.LimitDecision
			v.check(hasBudgetStopFor(p.RepairBudgetStops, i, d.At) && stepOutcome(agent, d.At) == StepChangesRequired && agent.Verdict != nil && agent.Verdict.Decision == VerdictSendBack, "limit decision requires a capped send-back")
			switch d.Route {
			case LimitManual:
				v.check(p.AgentHandoff != nil && p.AgentHandoff.ReviewerStep == i, "direct route requires a manual successor")
			case LimitRepair:
				v.check(i == len(p.Steps)-1, "repair ends this review")
			case LimitContinue:
				if c, err := element(v.w.ReviewContracts, p.Contract); err == nil {
					v.check(agent.Slot+1 < len(c.Slots), "sender-only override requires a successor")
				}
			default:
				v.check(false, "invalid repair limit route")
			}
		}
		previous = p.StartedAt
		for _, pause := range decisionPauses(step) {
			v.check(pause.Kind == DecisionPaused || pause.Kind == DecisionInputUnavailable, "unknown automated decision pause kind")
			v.check(!pause.At.IsZero() && !pause.At.Before(previous), "decision pauses require ordered observation times after review entry")
			previous = pause.At
		}
	}
}
