package work

import (
	"errors"
	"fmt"
	"reflect"
)

// ValidateSuccessor checks a proposed update against an independent prior snapshot.
// It preserves addresses and recorded facts while permitting tail work to finish,
// new attempts/contracts/workflows and finding decisions to append, supplemental
// telemetry to fill, and cleanup observations after closure.
// Storage still owns expected-version atomic saves; this method neither saves nor
// detects mutations already made through pointers shared with the prior snapshot.
func (s *State) ValidateSuccessor(previous *State) error {
	if err := previous.Validate(); err != nil {
		return fmt.Errorf("previous state: %w", err)
	}
	if err := s.Validate(); err != nil {
		return err
	}
	g := changeGuard{}
	g.same(previous.RepositoryID, s.RepositoryID, "repository identity")
	g.same(previous.TaskID, s.TaskID, "task identity")
	if len(s.Workflows) < len(previous.Workflows) {
		return fmt.Errorf("workflows are append-only")
	}
	for i := range previous.Workflows {
		g.workflow(&previous.Workflows[i], &s.Workflows[i], i == len(previous.Workflows)-1 && !previous.Workflows[i].closed())
	}
	return errors.Join(g.errors...)
}

type changeGuard struct{ errors []error }

func (g *changeGuard) same(before, after any, label string) bool {
	if reflect.DeepEqual(before, after) {
		return true
	}
	g.errors = append(g.errors, fmt.Errorf("%s cannot be rewritten", label))
	return false
}

func (g *changeGuard) assigned(before, after any, label string) {
	if before == nil {
		return
	}
	value := reflect.ValueOf(before)
	if value.Kind() == reflect.Pointer && value.IsNil() {
		return
	}
	g.same(before, after, label)
}

func (g *changeGuard) prefix(before, after any, label string) {
	old, current := reflect.ValueOf(before), reflect.ValueOf(after)
	if old.Len() <= current.Len() && (old.Len() == 0 || reflect.DeepEqual(old.Interface(), current.Slice(0, old.Len()).Interface())) {
		return
	}
	g.errors = append(g.errors, fmt.Errorf("%s is append-only", label))
}

func (g *changeGuard) workflow(before, after *Workflow, active bool) {
	if !active {
		g.same(before.Config, after.Config, "inactive workflow configuration")
	} else if before.Context() != nil || after.Context() != nil {
		g.same(before.Config.EffectiveWorkDirectory(), after.Config.EffectiveWorkDirectory(), "work directory mode after preparation")
	}
	g.same(before.Experiments, after.Experiments, "workflow experiment selections")
	if after.ResetRequestedAt != nil || !active || after.Context() == nil {
		g.same(before.ResetRequestedAt, after.ResetRequestedAt, "pending reset authorization")
	}
	if !active || before.PublicationLocked() {
		g.same(before.Publication, after.Publication, "publication content after publication starts")
	}
	g.prefix(before.ReviewContracts, after.ReviewContracts, "review contracts")
	g.threads(before.Threads, after.Threads, active)
	if !active {
		g.same(len(before.Phases), len(after.Phases), "inactive workflow history")
		g.same(len(before.ReviewContracts), len(after.ReviewContracts), "inactive workflow contracts")
	}
	if len(after.Phases) < len(before.Phases) {
		g.errors = append(g.errors, fmt.Errorf("phases are append-only"))
		return
	}
	for i, phase := range before.Phases {
		mutable := active && i == len(before.Phases)-1
		if final, ok := phase.(*FinalizationPhase); ok {
			if next, sameKind := after.Phases[i].(*FinalizationPhase); sameKind {
				g.finalization(final, next, mutable)
				continue
			}
		}
		if !mutable {
			g.historicalPhase(phase, after.Phases[i])
			continue
		}
		if review, ok := phase.(*ReviewPhase); ok {
			if next, sameKind := after.Phases[i].(*ReviewPhase); sameKind {
				g.reviewContract(before, after, review, next)
			}
		}
		g.phase(phase, after.Phases[i])
	}
}

func (g *changeGuard) historicalPhase(before, after Phase) {
	if !g.same(reflect.TypeOf(before), reflect.TypeOf(after), "historical phase kind") {
		return
	}
	switch before := before.(type) {
	case *ImplementationPhase:
		next := after.(*ImplementationPhase)
		oldBody, newBody := *before, *next
		oldBody.Execution, newBody.Execution = AgentExecution{}, AgentExecution{}
		g.same(oldBody, newBody, "historical phase")
		g.execution(before.Execution, next.Execution)
	case *ReviewPhase:
		next := after.(*ReviewPhase)
		oldBody, newBody := *before, *next
		oldBody.Steps, newBody.Steps = nil, nil
		g.same(oldBody, newBody, "historical review")
		if !g.same(len(before.Steps), len(next.Steps), "historical review attempts") {
			return
		}
		for i, step := range before.Steps {
			g.step(step, next.Steps[i], false)
		}
	case *PublicationPhase:
		g.historicalPublication(before, after.(*PublicationPhase))
	case *ExternalReviewPhase:
		g.externalReview(before, after.(*ExternalReviewPhase), false)
	default:
		g.same(before, after, "historical phase")
	}
}

func (g *changeGuard) phase(before, after Phase) {
	if !g.same(reflect.TypeOf(before), reflect.TypeOf(after), "phase kind") {
		return
	}
	switch before := before.(type) {
	case *PreparationPhase:
		next := after.(*PreparationPhase)
		g.assigned(before.ResetTarget, next.ResetTarget, "resolved reset target")
		g.assigned(before.Context, next.Context, "prepared context")
		g.assigned(before.EstablishedAt, next.EstablishedAt, "preparation time")
	case *ImplementationPhase:
		next := after.(*ImplementationPhase)
		g.same(before.Input, next.Input, "implementation input")
		g.same(before.FollowUp, next.FollowUp, "originating review")
		g.same(before.TargetFindings, next.TargetFindings, "repair targets")
		g.same(before.AdvisoryFindings, next.AdvisoryFindings, "selected advisory opportunities")
		g.execution(before.Execution, next.Execution)
		g.assigned(before.Completion, next.Completion, "completion handoff")
		if before.Completion == nil && next.Completion != nil && !running(&before.Execution) {
			g.same(before.Completion, next.Completion, "terminal execution handoff")
		}
		g.assigned(before.Output, next.Output, "captured output")
	case *ReviewPhase:
		g.review(before, after.(*ReviewPhase))
	case *PublicationPhase:
		g.publication(before, after.(*PublicationPhase))
	case *ExternalReviewPhase:
		g.externalReview(before, after.(*ExternalReviewPhase), true)
	}
}

func (g *changeGuard) externalReview(before, after *ExternalReviewPhase, active bool) {
	g.same(before.Publication, after.Publication, "external publication")
	if active {
		g.assigned(before.Outcome, after.Outcome, "PR outcome")
	} else {
		g.same(before.Outcome, after.Outcome, "PR outcome")
	}
	if before.Outcome != nil {
		g.same(len(before.BranchSyncs), len(after.BranchSyncs), "terminal PR branch syncs")
	}
	if len(after.BranchSyncs) < len(before.BranchSyncs) {
		g.errors = append(g.errors, fmt.Errorf("branch syncs are append-only"))
		return
	}
	if !active {
		g.same(len(before.BranchSyncs), len(after.BranchSyncs), "historical branch syncs")
	}
	for i := range before.BranchSyncs {
		g.branchSync(&before.BranchSyncs[i], &after.BranchSyncs[i], active && i == len(before.BranchSyncs)-1 && !before.BranchSyncs[i].settled())
	}
}

func (g *changeGuard) execution(before, after AgentExecution) {
	old, current := before, after
	old.Process, current.Process = nil, nil
	old.Session, current.Session = nil, nil
	old.ObservedModel, current.ObservedModel = "", ""
	old.Timing, current.Timing = nil, nil
	old.Usage, current.Usage, old.Cost, current.Cost = nil, nil, nil, nil
	old.UsageCapture, current.UsageCapture = UsageCapture{}, UsageCapture{}
	old.ChildPID, current.ChildPID, old.SupervisorPID, current.SupervisorPID = 0, 0, 0, 0
	g.same(old, current, "execution launch identity")
	if before.ChildPID != 0 {
		g.same(before.ChildPID, after.ChildPID, "native child PID")
	}
	if before.SupervisorPID != 0 {
		g.same(before.SupervisorPID, after.SupervisorPID, "native supervisor PID")
	}
	g.session(before.Session, after.Session)
	if before.ObservedModel != "" {
		g.same(before.ObservedModel, after.ObservedModel, "observed native model")
	}
	g.assigned(before.Timing, after.Timing, "captured timing")
	g.assigned(before.Usage, after.Usage, "captured usage")
	g.assigned(before.Cost, after.Cost, "captured cost")
	if before.UsageCapture.Status == UsageCaptured {
		g.same(before.UsageCapture, after.UsageCapture, "captured usage diagnostics")
	}
	if !running(&before) {
		g.same(before.Process, after.Process, "terminal process result")
		return
	}
	if _, failedStart := after.Process.(*StartFailedProcess); failedStart && before.ChildPID != 0 {
		g.same(before.Process, after.Process, "started child process")
	}
}

func (g *changeGuard) session(before, after *Session) {
	if before == nil {
		return
	}
	if after == nil {
		g.same(before, after, "native session")
		return
	}
	if before.ID != "" {
		g.same(before.ID, after.ID, "native session identity")
	}
	if before.LogPath != "" {
		g.same(before.LogPath, after.LogPath, "native session log path")
	}
}

func (g *changeGuard) review(before, after *ReviewPhase) {
	g.same(before.Scope, after.Scope, "review scope")
	g.same(before.StartedAt, after.StartedAt, "review entry time")
	g.assigned(before.AdmissionFailure, after.AdmissionFailure, "read-only admission failure")
	if before.CheckoutRecovery != nil {
		if after.CheckoutRecovery == nil {
			g.same(before.CheckoutRecovery, after.CheckoutRecovery, "checkout recovery")
		} else {
			g.same(before.CheckoutRecovery.At, after.CheckoutRecovery.At, "checkout recovery time")
			g.same(before.CheckoutRecovery.Kind, after.CheckoutRecovery.Kind, "checkout recovery kind")
			g.same(before.CheckoutRecovery.Reason, after.CheckoutRecovery.Reason, "checkout recovery reason")
			g.assigned(before.CheckoutRecovery.RestoredAt, after.CheckoutRecovery.RestoredAt, "checkout restoration")
			g.prefix(before.CheckoutRecovery.Failures, after.CheckoutRecovery.Failures, "checkout restoration failures")
		}
	}
	g.assigned(before.Abort, after.Abort, "operator review stop")
	g.prefix(before.RepairBudgetStops, after.RepairBudgetStops, "repair budget observations")
	g.assigned(before.AgentHandoff, after.AgentHandoff, "agent review handoff")
	if len(after.Steps) < len(before.Steps) {
		g.errors = append(g.errors, fmt.Errorf("review attempts are append-only"))
		return
	}
	// A bookkeeping error recorded while a check was pending can move to
	// that occurrence on recovery, but must not be lost or rewritten.
	failure := after.ExecutionFailure
	if before.ExecutionFailure != nil && failure == nil && before.PendingCheck() != nil {
		if check, ok := after.Steps[len(before.Steps)-1].(*CheckStep); ok {
			failure = check.Interruption
		}
	}
	g.assigned(before.ExecutionFailure, failure, "review execution failure")
	for i, step := range before.Steps {
		g.step(step, after.Steps[i], i == len(before.Steps)-1)
	}
}

func (g *changeGuard) step(before, after ReviewStep, active bool) {
	if !g.same(reflect.TypeOf(before), reflect.TypeOf(after), "review attempt kind") {
		return
	}
	oldSlot, _ := reviewSlot(before)
	newSlot, _ := reviewSlot(after)
	g.same(oldSlot, newSlot, "review slot")
	g.prefix(readOnlyFailures(before), readOnlyFailures(after), "read-only verification failures")
	g.prefix(decisionPauses(before), decisionPauses(after), "automated decision pauses")
	if !active {
		g.same(len(readOnlyFailures(before)), len(readOnlyFailures(after)), "historical read-only verification failures")
		g.same(len(decisionPauses(before)), len(decisionPauses(after)), "historical automated decision pauses")
	}
	switch before := before.(type) {
	case *CheckStep:
		next := after.(*CheckStep)
		g.same(before.Command, next.Command, "check command")
		if active {
			g.assigned(before.Interruption, next.Interruption, "check interruption")
			g.assigned(before.StartFailure, next.StartFailure, "check start failure")
			g.assigned(before.Result, next.Result, "check result")
		} else {
			g.same(before.Interruption, next.Interruption, "historical check interruption")
			g.same(before.StartFailure, next.StartFailure, "historical check start failure")
			g.same(before.Result, next.Result, "historical check result")
			g.same(len(before.Findings), len(next.Findings), "historical check findings")
		}
		g.findings(before.Findings, next.Findings)
	case *AgentReviewStep:
		g.reviewerStep(before, after.(*AgentReviewStep), active)
	case *ManualReviewStep:
		next := after.(*ManualReviewStep)
		g.prefix(before.CommandInterruptions, next.CommandInterruptions, "manual command interruptions")
		if !active || before.Decision != nil {
			g.same(len(before.CommandInterruptions), len(next.CommandInterruptions), "answered manual command interruptions")
		}
		g.findings(before.Findings, next.Findings)
		if active && before.Decision == nil {
			if before.InspectionPending != nil && next.InspectionPending == nil {
				g.same(before.InspectionPending, next.InspectionPending, "manual inspection state")
			}
			g.assigned(before.CommandResult, next.CommandResult, "manual command result")
		} else {
			g.same(before.InspectionPending, next.InspectionPending, "historical manual inspection state")
			g.same(before.CommandResult, next.CommandResult, "manual command result")
		}
		if before.Decision != nil || !active {
			g.same(len(before.Findings), len(next.Findings), "answered manual findings")
		}
		g.assessment(before.Decision, next.Decision, active)
	}
}

func (g *changeGuard) reviewerStep(before, next *AgentReviewStep, active bool) {
	g.same(before.RequiresVerdict, next.RequiresVerdict, "review verdict requirement")
	if active && running(&before.Execution) {
		g.assigned(before.Verdict, next.Verdict, "review verdict")
		g.assigned(before.CheckoutVerifiedAt, next.CheckoutVerifiedAt, "reviewer checkout verification")
	} else {
		g.same(before.Verdict, next.Verdict, "review verdict")
		g.same(before.CheckoutVerifiedAt, next.CheckoutVerifiedAt, "reviewer checkout verification")
	}
	if active {
		g.assigned(before.LimitDecision, next.LimitDecision, "review limit decision")
		g.assigned(before.ExecutionFailure, next.ExecutionFailure, "review execution failure")
	} else {
		g.same(before.LimitDecision, next.LimitDecision, "historical review limit decision")
		g.same(before.ExecutionFailure, next.ExecutionFailure, "historical review execution failure")
	}
	g.execution(before.Execution, next.Execution)
	g.report(before.Report, next.Report, active && running(&before.Execution))
}

func (g *changeGuard) assessment(before, after ManualAssessment, active bool) {
	if before == nil && active {
		return
	}
	g.same(before, after, "manual assessment")
}

func (g *changeGuard) report(before, after *ReviewReport, active bool) {
	if before == nil {
		if after != nil && !active {
			g.same(before, after, "terminal reviewer handoff")
		}
		return
	}
	if after == nil {
		g.same(before, after, "review report")
		return
	}
	g.findings(before.Findings, after.Findings)
	if !active {
		g.same(len(before.Findings), len(after.Findings), "terminal report findings")
	}
}

func (g *changeGuard) findings(before, after []Finding) {
	if len(after) < len(before) {
		g.errors = append(g.errors, fmt.Errorf("findings are append-only"))
		return
	}
	for i, old := range before {
		current := after[i]
		old.Dispositions, current.Dispositions = nil, nil
		old.CreatedTask, current.CreatedTask = nil, nil
		g.same(old, current, "reported finding")
		g.assigned(before[i].CreatedTask, after[i].CreatedTask, "created follow-up task")
		g.prefix(before[i].Dispositions, after[i].Dispositions, "finding disposition history")
	}
}

func (g *changeGuard) finalization(before, after *FinalizationPhase, mutable bool) {
	if mutable {
		g.assigned(before.ClosureIntentAt, after.ClosureIntentAt, "closure intent")
		g.assigned(before.Closure, after.Closure, "source closure")
	} else {
		g.same(before.ClosureIntentAt, after.ClosureIntentAt, "closure intent")
		g.same(before.Closure, after.Closure, "source closure")
	}
	g.prefix(before.Cleanup, after.Cleanup, "cleanup observations")
}

// Only the live review may adopt a new forward contract. Every started slot
// keeps its address and definition; contracts already used by publication freeze.
func (g *changeGuard) reviewContract(before, after *Workflow, old, next *ReviewPhase) {
	if old.Contract == next.Contract {
		return
	}
	if next.Contract < len(before.ReviewContracts) {
		g.errors = append(g.errors, errors.New("review continuation requires an appended contract"))
		return
	}
	prior, current := before.ReviewContracts[old.Contract], after.ReviewContracts[next.Contract]
	g.same(prior.PipelineKey, current.PipelineKey, "review pipeline identity")
	g.same(prior.BuiltinManual, current.BuiltinManual, "review pipeline source")
	slots := old.SkippedSlots()
	for _, step := range old.Steps {
		slot, _ := reviewSlot(step)
		slots = append(slots, slot)
	}
	for _, slot := range slots {
		if slot >= len(current.Slots) {
			g.errors = append(g.errors, errors.New("recorded review slot cannot be removed"))
			continue
		}
		g.same(prior.Slots[slot], current.Slots[slot], "recorded review slot definition")
	}
}

// historicalPublication permits only telemetry supplementation on existing direct-sync resolvers.
func (g *changeGuard) historicalPublication(before, after *PublicationPhase) {
	old, next := *before, *after
	old.DirectSyncs, next.DirectSyncs = nil, nil
	g.same(old, next, "historical phase")
	if !g.same(len(before.DirectSyncs), len(after.DirectSyncs), "historical direct syncs") {
		return
	}
	for i := range before.DirectSyncs {
		g.directSync(&before.DirectSyncs[i], &after.DirectSyncs[i], false)
	}
}

func (g *changeGuard) publication(before, next *PublicationPhase) {
	g.same(before.Target, next.Target, "publication target")
	if before.Delivery != nil {
		g.deliveredPublication(before, next)
		return
	}
	if before.Packaging != nil && before.Packaging.Public != nil {
		g.same(before.Input, next.Input, "publication input after packaging")
		g.same(before.Packaging, next.Packaging, "packaged public commit")
	}
	g.assigned(before.PrivateRefsReleasedAt, next.PrivateRefsReleasedAt, "private history release")
	g.assigned(before.PRCreationStartedAt, next.PRCreationStartedAt, "PR creation intent")
	g.assigned(before.Delivery, next.Delivery, "observed delivery")
	g.directSyncs(before.DirectSyncs, next.DirectSyncs)
	g.directIntegrations(before.Integrations, next.Integrations)
}

func (g *changeGuard) deliveredPublication(before, next *PublicationPhase) {
	g.same(before.Input, next.Input, "delivered publication input")
	g.same(before.Packaging, next.Packaging, "delivered publication packaging")
	g.assigned(before.PrivateRefsReleasedAt, next.PrivateRefsReleasedAt, "private history release")
	g.same(before.PRCreationStartedAt, next.PRCreationStartedAt, "delivered PR creation intent")
	g.same(before.Delivery, next.Delivery, "observed delivery")
	g.same(before.Integrations, next.Integrations, "delivered direct integrations")
	if !g.same(len(before.DirectSyncs), len(next.DirectSyncs), "delivered direct syncs") {
		return
	}
	for i := range before.DirectSyncs {
		g.directSync(&before.DirectSyncs[i], &next.DirectSyncs[i], false)
	}
}

func (g *changeGuard) directSyncs(before, next []DirectPublicationSync) {
	if len(next) < len(before) {
		g.errors = append(g.errors, fmt.Errorf("direct syncs are append-only"))
		return
	}
	for i := range before {
		active := i == len(before)-1 && !before[i].Settled()
		g.directSync(&before[i], &next[i], active)
	}
}

func (g *changeGuard) directSync(before, next *DirectPublicationSync, active bool) {
	g.same(before.StartedAt, next.StartedAt, "direct sync start")
	g.same(before.Source, next.Source, "direct sync source")
	g.same(before.Destination, next.Destination, "direct sync destination")
	if active {
		g.activeDirectSync(before, next)
		return
	}
	g.settledDirectSync(before, next)
}

func (g *changeGuard) activeDirectSync(before, next *DirectPublicationSync) {
	g.assigned(before.Result, next.Result, "synced public commit")
	g.assigned(before.Recovery, next.Recovery, "direct sync recovery")
	if before.ConflictFiles != nil {
		g.same(before.ConflictFiles, next.ConflictFiles, "sync conflict files")
	}
	if before.Execution == nil {
		return
	}
	if next.Execution == nil {
		g.same(before.Execution, next.Execution, "sync execution")
		return
	}
	g.execution(*before.Execution, *next.Execution)
}

func (g *changeGuard) settledDirectSync(before, next *DirectPublicationSync) {
	g.same(before.Result, next.Result, "settled direct sync result")
	g.same(before.Recovery, next.Recovery, "settled direct sync recovery")
	g.same(before.ConflictFiles, next.ConflictFiles, "settled direct sync conflict files")
	if before.Execution == nil || next.Execution == nil {
		g.same(before.Execution, next.Execution, "settled direct sync execution")
		return
	}
	g.same(before.Execution.Process, next.Execution.Process, "historical resolver process")
	g.same(before.Execution.SupervisorPID, next.Execution.SupervisorPID, "historical resolver supervisor PID")
	g.same(before.Execution.ChildPID, next.Execution.ChildPID, "historical resolver child PID")
	g.execution(*before.Execution, *next.Execution)
}

func (g *changeGuard) directIntegrations(before, next []DirectIntegration) {
	if len(next) < len(before) {
		g.errors = append(g.errors, fmt.Errorf("direct integrations are append-only"))
		return
	}
	for i := range before {
		if before[i].Recovery != nil {
			g.same(before[i], next[i], "recovered direct integration")
			continue
		}
		g.same(before[i].Sync, next[i].Sync, "integration sync")
		g.same(before[i].StartedAt, next[i].StartedAt, "integration start")
		g.assigned(before[i].Result, next[i].Result, "integration result")
		g.assigned(before[i].InvalidatedAt, next[i].InvalidatedAt, "integration invalidation")
		g.assigned(before[i].Recovery, next[i].Recovery, "integration recovery")
	}
}
