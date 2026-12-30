package work

import (
	"fmt"
	"time"
)

// ReviewStepKind describes a configurable requirement, not attempt identity.
type ReviewStepKind string

const (
	ReviewCheck  ReviewStepKind = "check"
	ReviewAgent  ReviewStepKind = "agent_review"
	ReviewManual ReviewStepKind = "manual"
)

// ReviewSlot retains a configured name/type at a stable historical address.
// A forward continuation can encounter a formerly completed name again after
// reordering; that is another required slot, not a rewrite of its earlier result.
type ReviewSlot struct {
	Kind             ReviewStepKind
	ConfigKey        string
	RepairAssessment bool `json:",omitempty"` // Built-in, command-free manual assessment required before another repair.
}

// ReviewContract is the immutable captured set of requirements for an occurrence.
// Forward continuation appends a contract preserving started slots and replacing
// only the unstarted suffix. A fresh review captures its entire current pipeline.
// Publication consent hashes this contract as JSON. Omit unset extensions on
// the contract and its slots to retain the digest of unchanged review policy.
type ReviewContract struct {
	PipelineKey   string
	BuiltinManual bool `json:",omitempty"` // The pipeline was selected without a configured definition.
	Slots         []ReviewSlot
}

// ReviewReport retains findings actually supplied by a reviewer. A successful
// reviewer with no findings needs no fabricated empty report.
type ReviewReport struct {
	Findings []Finding
}

// ReviewExecutionFailure is an actual supervision/bookkeeping error independent
// of the child's observed exit code. It is not a fabricated nonzero exit.
type ReviewExecutionFailure struct {
	At     time.Time
	Reason string
}

// ReviewOutcome is a computed projection, never a stored field on review/step.
type ReviewOutcome string

const (
	ReviewPending           ReviewOutcome = "pending"
	ReviewFailed            ReviewOutcome = "failed"
	ReviewChangesRequired   ReviewOutcome = "changes_required"
	ReviewPassed            ReviewOutcome = "passed"
	ReviewPassedWithWaivers ReviewOutcome = "passed_with_waivers"
)

// StepOutcome distinguishes accepted finding dispositions from a clean pass.
type StepOutcome string

const (
	StepPending         StepOutcome = "pending"
	StepInterrupted     StepOutcome = "interrupted"
	StepFailed          StepOutcome = "failed"
	StepChangesRequired StepOutcome = "changes_required"
	StepPassed          StepOutcome = "passed"
	StepWaived          StepOutcome = "waived"
	StepOverridden      StepOutcome = "overridden"
	StepSkipped         StepOutcome = "skipped"
)

// PendingCheck returns the only check occurrence that can still receive a result.
func (p *ReviewPhase) PendingCheck() *CheckStep {
	if len(p.Steps) > 0 {
		if check, ok := p.Steps[len(p.Steps)-1].(*CheckStep); ok && check.Pending() {
			return check
		}
	}
	return nil
}

// ReviewOutcome validates the occurrence and derives its requirements' last attempts.
// A manual approval, successful prefix, or earlier successful retry cannot override
// a missing requirement, failed process, or unresolved blocker.
func (w *Workflow) ReviewOutcome(ref ReviewRef) (ReviewOutcome, error) {
	return w.reviewOutcome(ref, time.Time{})
}

// reviewOutcome uses the same authority rules for current progression and grants.
// A zero cutoff includes all recorded decisions; a grant includes only its past.
func (w *Workflow) reviewOutcome(ref ReviewRef, cutoff time.Time) (ReviewOutcome, error) {
	p, err := phaseAs[*ReviewPhase](w, ref.Phase)
	if err != nil || p == nil {
		return "", fmt.Errorf("review reference requires review")
	}
	v := validator{w: w, phase: ref.Phase, live: ref.Phase == len(w.Phases)-1 && !w.closed()}
	v.review(p)
	if err := v.err(); err != nil {
		return "", err
	}
	contract, err := element(w.ReviewContracts, p.Contract)
	if err != nil {
		return "", err
	}
	if p.Abort != nil && observedBy(p.Abort.At, cutoff) {
		return ReviewPending, nil
	}
	if p.CheckoutRecovery != nil && observedBy(p.CheckoutRecovery.At, cutoff) {
		return ReviewFailed, nil
	}
	if p.ExecutionFailure != nil && observedBy(p.ExecutionFailure.At, cutoff) {
		return ReviewFailed, nil
	}
	if p.AdmissionFailure != nil && observedBy(p.AdmissionFailure.At, cutoff) {
		return ReviewFailed, nil
	}
	return p.aggregateReview(len(contract.Slots), cutoff), nil
}

func (p *ReviewPhase) aggregateReview(required int, cutoff time.Time) ReviewOutcome {
	outcomes := make([]StepOutcome, required)
	for i := range outcomes {
		outcomes[i] = StepPending
	}
	for i, step := range p.Steps {
		slot, _ := reviewSlot(step)
		outcomes[slot] = p.stepOutcomeAt(i, cutoff)
	}
	if p.handoffAccepted(cutoff) {
		for _, slot := range p.SkippedSlots() {
			outcomes[slot] = StepSkipped
		}
	}
	for _, pair := range []struct {
		step   StepOutcome
		review ReviewOutcome
	}{
		{StepFailed, ReviewFailed},
		{StepChangesRequired, ReviewChangesRequired},
		{StepPending, ReviewPending},
		{StepInterrupted, ReviewPending},
		{StepWaived, ReviewPassedWithWaivers},
		{StepOverridden, ReviewPassedWithWaivers},
	} {
		for _, outcome := range outcomes {
			if outcome == pair.step {
				return pair.review
			}
		}
	}
	return ReviewPassed
}

// StepSlot returns the contract slot index and kind of a recorded ReviewStep.
func StepSlot(step ReviewStep) (int, ReviewStepKind, bool) {
	slot, kind := reviewSlot(step)
	return slot, kind, kind != ""
}

// StepSlotAttempt returns the contract slot index and one-based per-slot attempt
// number for the recorded step at index.
func (p *ReviewPhase) StepSlotAttempt(index int) (slot int, attempt int, ok bool) {
	if p == nil || index < 0 || index >= len(p.Steps) {
		return 0, 0, false
	}
	slot, _, ok = StepSlot(p.Steps[index])
	if !ok {
		return 0, 0, false
	}
	for _, recorded := range p.Steps[:index+1] {
		if recordedSlot, _, valid := StepSlot(recorded); valid && recordedSlot == slot {
			attempt++
		}
	}
	return slot, attempt, true
}

func reviewSlot(step ReviewStep) (int, ReviewStepKind) {
	switch step := step.(type) {
	case *CheckStep:
		if step != nil {
			return step.Slot, ReviewCheck
		}
	case *AgentReviewStep:
		if step != nil {
			return step.Slot, ReviewAgent
		}
	case *ManualReviewStep:
		if step != nil {
			return step.Slot, ReviewManual
		}
	}
	return 0, ""
}

// StepOutcome derives the outcome of one recorded attempt, even if a later
// retry superseded it. Skipped requirements have no attempt.
func (p *ReviewPhase) StepOutcome(index int) StepOutcome {
	return p.stepOutcomeAt(index, time.Time{})
}

func (p *ReviewPhase) stepOutcomeAt(index int, cutoff time.Time) StepOutcome {
	outcome := stepOutcome(p.Steps[index], cutoff)
	if agent, ok := p.Steps[index].(*AgentReviewStep); ok && outcome == StepChangesRequired {
		if d := agent.LimitDecision; d != nil && d.Route == LimitContinue && observedBy(d.At, cutoff) {
			return StepOverridden
		}
	}
	if h := p.AgentHandoff; h != nil && h.ReviewerStep == index && outcome == StepChangesRequired && p.handoffAccepted(cutoff) {
		return StepOverridden
	}
	return outcome
}

func (p *ReviewPhase) handoffAccepted(cutoff time.Time) bool {
	h := p.AgentHandoff
	return h != nil && observedBy(h.At, cutoff)
}

func stepOutcome(step ReviewStep, cutoff time.Time) StepOutcome {
	if !observedBy(stepTime(step), cutoff) {
		return StepPending
	}
	if len(readOnlyFailures(step)) > 0 {
		return StepFailed
	}
	switch step := step.(type) {
	case *CheckStep:
		if step != nil && step.StartFailure != nil {
			return StepFailed
		}
		if step != nil && step.Interruption != nil {
			return StepInterrupted
		}
		if step == nil || step.Result == nil {
			return StepPending
		}
		if *step.Result.ExitCode == 0 {
			return StepPassed
		}
		if findingOutcome(step.Findings, cutoff) == StepWaived {
			return StepWaived
		}
		return StepFailed
	case *AgentReviewStep:
		return agentReviewOutcome(step, cutoff)
	case *ManualReviewStep:
		if step == nil {
			return StepPending
		}
		if manualCommandFailed(step.CommandResult) {
			return StepFailed
		}
		switch decision := step.Decision.(type) {
		case *ApprovedReview:
			if decision != nil {
				return findingOutcome(step.Findings, cutoff)
			}
		case *RequestedChanges:
			if decision != nil {
				return StepChangesRequired
			}
		}
	}
	return StepPending
}

func agentReviewOutcome(step *AgentReviewStep, cutoff time.Time) StepOutcome {
	if step == nil {
		return StepPending
	}
	if running(&step.Execution) {
		return StepPending
	}
	if step.ExecutionFailure != nil {
		return StepFailed
	}
	if step.RequiresVerdict || step.Verdict != nil {
		exit, ok := step.Execution.Process.(*ExitedProcess)
		if !ok || exit == nil || exit.Code == nil || *exit.Code < 0 || step.CheckoutVerifiedAt == nil || step.Verdict == nil || !observedBy(*step.CheckoutVerifiedAt, cutoff) || !observedBy(step.Verdict.At, cutoff) {
			return StepFailed
		}
		if step.Verdict.Decision == VerdictSendBack {
			return StepChangesRequired
		}
		return StepPassed
	}
	if !successful(&step.Execution) {
		return StepFailed
	}
	if step.Report == nil {
		return StepPassed
	}
	return findingOutcome(step.Report.Findings, cutoff)
}

func findingOutcome(findings []Finding, cutoff time.Time) StepOutcome {
	outcome := StepPassed
	for _, finding := range findings {
		if !finding.blockingAt(cutoff) {
			continue
		}
		switch finding.dispositionAt(cutoff).(type) {
		case *WaivedFinding, *DismissedFinding, *DowngradedFinding, *AddressedFinding:
			outcome = StepWaived
		default:
			return StepChangesRequired
		}
	}
	return outcome
}

func stepFindings(step ReviewStep) []Finding {
	switch step := step.(type) {
	case *CheckStep:
		if step != nil {
			return step.Findings
		}
	case *AgentReviewStep:
		if step != nil && step.Report != nil {
			return step.Report.Findings
		}
	case *ManualReviewStep:
		if step != nil {
			return step.Findings
		}
	}
	return nil
}

// observedBy treats a zero cutoff as the current projection, not a grant time.
func observedBy(at, cutoff time.Time) bool {
	return cutoff.IsZero() || !at.After(cutoff)
}

func passed(outcome ReviewOutcome) bool {
	return outcome == ReviewPassed || outcome == ReviewPassedWithWaivers
}

// ReviewDestination returns the integration context evaluated by the review.
func (w *Workflow) ReviewDestination(ref ReviewRef) (*Destination, error) {
	phase, err := phaseAs[*ReviewPhase](w, ref.Phase)
	if err != nil || phase == nil {
		return nil, fmt.Errorf("review reference requires review")
	}
	return phase.Scope.Destination, nil
}

// FixedDestination is the branch established on initial review entry. Later tips
// may advance, but no subsequent review or publication may retarget this branch.
func (w *Workflow) FixedDestination() *Destination {
	for _, phase := range w.Phases {
		if p, ok := phase.(*ReviewPhase); ok && p != nil && p.Scope.Destination != nil {
			return p.Scope.Destination
		}
	}
	return nil
}

func stepTime(step ReviewStep) time.Time {
	at := stepResultTime(step)
	for _, failure := range readOnlyFailures(step) {
		if failure.At.After(at) {
			at = failure.At
		}
	}
	return at
}

func stepResultTime(step ReviewStep) time.Time {
	var at time.Time
	switch step := step.(type) {
	case *CheckStep:
		if step != nil && step.Result != nil {
			at = step.Result.FinishedAt
		}
		if step != nil && step.StartFailure != nil {
			at = step.StartFailure.At
		}
		if step != nil && step.Interruption != nil {
			at = step.Interruption.At
		}
	case *AgentReviewStep:
		if step != nil {
			at = executionFinishTime(&step.Execution)
			if step.ExecutionFailure != nil && step.ExecutionFailure.At.After(at) {
				at = step.ExecutionFailure.At
			}
		}
	case *ManualReviewStep:
		at = manualStepTime(step)
	}
	return at
}

func dispositionTime(disposition FindingDisposition) time.Time {
	switch disposition := disposition.(type) {
	case *RepairRequired:
		if disposition != nil {
			return disposition.At
		}
	case *PromotedFinding:
		if disposition != nil {
			return disposition.At
		}
	case *WaivedFinding:
		if disposition != nil {
			return disposition.At
		}
	case *DismissedFinding:
		if disposition != nil {
			return disposition.At
		}
	case *DowngradedFinding:
		if disposition != nil {
			return disposition.At
		}
	case *AddressedFinding:
		if disposition != nil {
			return disposition.At
		}
	}
	return time.Time{}
}
