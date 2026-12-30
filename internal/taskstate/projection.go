package taskstate

import (
	"fmt"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/work"
)

// Project derives service and operator views from one validated ownership tree.
// Attempt numbers are display labels; Address, not those labels, identifies work.
// The returned projections must never be serialized as another state authority.
func Project(snapshot work.State) (TaskState, error) {
	return ProjectForInspection(snapshot, false)
}

// ProjectForInspection keeps pre-thread history read-only and hides its findings.
func ProjectForInspection(snapshot work.State, historical bool) (TaskState, error) {
	if err := snapshot.ValidateForInspection(historical); err != nil {
		return TaskState{}, err
	}
	view := TaskState{Work: &snapshot, Historical: historical, CurrentWorkflow: len(snapshot.Workflows) - 1, Version: snapshot.Version, RepoID: snapshot.RepositoryID, TaskID: snapshot.TaskID}
	for wi := range snapshot.Workflows {
		w := &snapshot.Workflows[wi]
		if wi == view.CurrentWorkflow && w.Context() != nil {
			prepared := w.Context()
			view.WorkDirectory = WorkDirectory{Path: prepared.Directory}
			view.GitFacts = GitFacts{Branch: prepared.TaskBranch, Worktree: prepared.Directory}
			view.BaselineCommit = prepared.Baseline.Commit
		}
		for pi, phase := range w.Phases {
			address := work.AttemptRef{RepositoryID: snapshot.RepositoryID, TaskID: snapshot.TaskID, Workflow: wi, Phase: pi}
			projectPhase(&view, w, phase, address)
		}
	}
	if c := snapshot.ResetContext(); c != nil {
		view.WorkDirectory = WorkDirectory{Path: c.Directory}
		view.GitFacts = GitFacts{Branch: c.TaskBranch, Worktree: c.Directory}
	}
	if historical {
		for i := range view.Reviews {
			view.Reviews[i].Findings = nil
		}
	}
	return view, nil
}

func projectPhase(view *TaskState, w *work.Workflow, phase work.Phase, address work.AttemptRef) {
	switch p := phase.(type) {
	case *work.PreparationPhase:
		if p.EstablishedAt != nil {
			view.Events = append(view.Events, Event{Address: address, Type: EventWorkPrepared, At: *p.EstablishedAt, Branch: p.Context.TaskBranch, Worktree: p.Context.Directory})
		}
	case *work.ImplementationPhase:
		run := projectImplementation(w, p, address)
		view.Runs = append(view.Runs, run)
		projectRunEvents(view, run)
	case *work.ReviewPhase:
		view.Reviews = append(view.Reviews, projectReview(w, p, address))
		projectReviewInterruption(view, view.Reviews[len(view.Reviews)-1])
	case *work.PublicationPhase:
		for si := range p.DirectSyncs {
			sync := &p.DirectSyncs[si]
			if sync.Execution == nil {
				continue
			}
			syncAddress := address
			index := si
			syncAddress.BranchSync = &index
			e := projectExecution(w, sync.Execution, AgentExecutionPurposeSyncConflictResolution, syncAddress)
			view.Events = append(view.Events, Event{Address: syncAddress, Type: EventSyncConflictStarted, At: e.StartedAt, Attempt: si + 1, Execution: &e, Branch: w.Context().TaskBranch, Worktree: w.Context().Directory, DefaultBranch: sync.Destination.Branch, ConflictFiles: cloneStrings(sync.ConflictFiles)})
			if e.FinishedAt != nil {
				kind := EventSyncConflictFailed
				if e.Status == RunStatusSucceeded {
					kind = EventSyncConflictFinished
				}
				view.Events = append(view.Events, Event{Address: syncAddress, Type: kind, At: *e.FinishedAt, Attempt: si + 1, Execution: &e, Branch: w.Context().TaskBranch, Worktree: w.Context().Directory, DefaultBranch: sync.Destination.Branch})
			}
		}
		projectPublicationEvents(view, w, p, address)
		if address.Workflow == view.CurrentWorkflow {
			view.Finalization = projectPublication(w, p)
		}
	case *work.ExternalReviewPhase:
		for si := range p.BranchSyncs {
			address.BranchSync = &si
			projectBranchSync(view, w, &p.BranchSyncs[si], address)
		}
	case *work.FinalizationPhase:
		projectFinalization(view, w, p, address)
	}
}

func projectImplementation(w *work.Workflow, p *work.ImplementationPhase, address work.AttemptRef) RunAttempt {
	run := RunAttempt{Address: address, Attempt: phaseNumber(w, address.Phase, false), Execution: projectExecution(w, &p.Execution, AgentExecutionPurposeImplementation, address)}
	run.Status = run.Execution.Status
	if p.Completion != nil {
		c := p.Completion
		run.Completion = &Completion{CommitSubject: c.CommitSubject, CommitBody: c.CommitBody, TechnicalExplanation: c.TechnicalExplanation, CompletedAt: c.CompletedAt}
		if p.Output != nil {
			output, err := w.Output(work.OutputRef{Phase: address.Phase})
			if err == nil {
				run.Completion.Commit = output.Commit
			}
		}
	}
	if p.FollowUp != nil {
		run.ReviewFollowUp = &ReviewFollowUp{ReviewAttempt: phaseNumber(w, p.FollowUp.Phase, true)}
	} else if len(p.TargetFindings) > 0 {
		first := p.TargetFindings[0]
		followUp := &ReviewFollowUp{ReviewAttempt: phaseNumber(w, first.Phase, true)}
		for _, target := range p.TargetFindings {
			if target.Phase == first.Phase {
				followUp.FindingIndexes = append(followUp.FindingIndexes, flatFindingIndex(w, target))
			}
		}
		for _, advisory := range p.AdvisoryFindings {
			if advisory.Phase == first.Phase {
				followUp.AdvisoryFindingIndexes = append(followUp.AdvisoryFindingIndexes, flatFindingIndex(w, advisory))
			}
		}
		run.ReviewFollowUp = followUp
	}
	return run
}

func phaseNumber(w *work.Workflow, phase int, review bool) int {
	number := 0
	for _, p := range w.Phases[:phase+1] {
		if _, ok := p.(*work.ImplementationPhase); ok && !review {
			number++
		}
		if _, ok := p.(*work.ReviewPhase); ok && review {
			number++
		}
	}
	return number
}

func projectExecution(w *work.Workflow, e *work.AgentExecution, purpose AgentExecutionPurpose, address work.AttemptRef) AgentExecution {
	view := AgentExecution{Address: address, Process: e.Process, Purpose: purpose, Agent: e.Profile, Profile: e.Profile, Harness: e.Harness, Model: e.Model, Thinking: e.Thinking, Interactive: e.Interactive, SessionName: e.SessionName, Command: e.Command, Args: cloneStrings(e.Args), StartedAt: e.StartedAt, SupervisorPID: e.SupervisorPID, ChildPID: e.ChildPID}
	if e.ObservedModel != "" {
		view.Model, view.ObservedModel = e.ObservedModel, e.ObservedModel
	}
	switch process := e.Process.(type) {
	case *work.RunningProcess:
		view.Status = RunStatusRunning
	case *work.ExitedProcess:
		view.Status = RunStatusFailed
		if *process.Code == 0 {
			view.Status = RunStatusSucceeded
		}
		view.FinishedAt = &process.At
	case *work.InterruptedProcess:
		view.Status, view.FinishedAt = RunStatusInterrupted, &process.At
		view.InterruptionReason, view.InterruptionTrigger = process.Reason, process.Trigger
	case *work.StartFailedProcess:
		view.Status, view.FinishedAt = RunStatusFailed, &process.At
	}
	if duration, known := view.ObservedDuration(); known {
		view.DurationMillis = duration.Milliseconds()
	}
	if e.Session != nil {
		view.Session = &AgentSession{ID: e.Session.ID, LogPath: e.Session.LogPath}
	}
	if e.Timing != nil {
		view.Timing = new(*e.Timing)
	}
	view.Usage = projectUsage(e.Usage)
	view.UsageCost = projectUsageCost(e.Cost)
	view.UsageCapture = AgentUsageCapture{Status: UsageCaptureStatus(e.UsageCapture.Status), Reason: e.UsageCapture.Reason, CandidateCount: e.UsageCapture.CandidateCount, CapturedAt: e.UsageCapture.CapturedAt}
	switch launch := e.Launch.(type) {
	case *work.FreshExecution:
		view.Launch = &AgentLaunch{Mode: AgentLaunchFresh, FallbackReason: launch.FallbackReason}
	case *work.ResumedExecution:
		sourceAddress := work.AttemptRef{RepositoryID: address.RepositoryID, TaskID: address.TaskID, Workflow: address.Workflow, Phase: launch.From.Phase, Step: cloneIntPointer(launch.From.Step), BranchSync: cloneIntPointer(launch.From.BranchSync)}
		view.Launch = &AgentLaunch{SourceExecution: &sourceAddress, Mode: AgentLaunchResumed, SourceRunAttempt: phaseNumber(w, launch.From.Phase, false)}
		if source, err := w.Execution(launch.From); err == nil && source.Session != nil {
			view.Launch.SourceSession = &AgentSession{ID: source.Session.ID, LogPath: source.Session.LogPath}
		}
	}
	return view
}

func projectUsage(u *work.Usage) *AgentUsage {
	if u == nil {
		return nil
	}
	return &AgentUsage{InputTokens: int(u.InputTokens), CachedInputTokens: int(u.CachedInputTokens), OutputTokens: int(u.OutputTokens), ReasoningOutputTokens: int(u.ReasoningOutputTokens), TotalTokens: int(u.TotalTokens)}
}

func projectUsageCost(c *work.UsageCost) *AgentUsageCost {
	if c == nil {
		return nil
	}
	cost := &AgentUsageCost{Kind: c.Kind, Currency: c.Currency, AmountMicroUSD: c.AmountMicroUSD, Source: c.Source, Notes: c.Notes}
	if c.Pricing != nil {
		pricing := AgentUsagePricing(*c.Pricing)
		cost.Pricing = &pricing
	}
	if len(c.PricingContributors) > 0 {
		contributors := make([]AgentUsagePricing, len(c.PricingContributors))
		for i, contributor := range c.PricingContributors {
			contributors[i] = AgentUsagePricing(contributor)
		}
		cost.PricingContributors = contributors
	}
	return cost
}

func projectReview(w *work.Workflow, p *work.ReviewPhase, address work.AttemptRef) ReviewAttempt {
	contract := &w.ReviewContracts[p.Contract]
	view := ReviewAttempt{Address: address, Attempt: phaseNumber(w, address.Phase, true), Pipeline: contract.PipelineKey, BuiltinManual: contract.BuiltinManual, StartedAt: p.StartedAt}
	if len(contract.Slots) > 0 {
		view.Step = contract.Slots[0].ConfigKey
	}
	for si, step := range p.Steps {
		ref := address
		ref.Step = &si
		view.Steps = append(view.Steps, projectReviewStep(w, contract, step, ref, p.StepOutcome(si)))
		view.Step = view.Steps[len(view.Steps)-1].Name
		for fi := range ownedStepFindings(step) {
			findingRef := work.FindingRef{Phase: address.Phase, Step: si, Finding: fi}
			finding, _ := w.Finding(findingRef)
			view.Findings = append(view.Findings, projectFinding(w, finding, findingRef, view.Step, ref))
			if receipt := finding.CreatedTask; receipt != nil {
				view.CreatedTasks = append(view.CreatedTasks, ReviewCreatedTask{
					Step: si + 1, TaskID: strings.TrimSpace(receipt.TaskID), RecordedAt: receipt.ObservedAt.UTC(),
				})
			}
		}
	}
	view.Outcome, _ = w.ReviewOutcome(work.ReviewRef{Phase: address.Phase})
	repairAssessment := len(view.Steps) > 0 && view.Steps[len(view.Steps)-1].RepairAssessment
	view.Status = projectReviewStatus(view.Outcome, p, repairAssessment)
	view.AutonomousBudgetExhausted = len(p.RepairBudgetStops) > 0
	for i := range p.RepairBudgetStops {
		stop := &p.RepairBudgetStops[i]
		if stop.ReviewerStep >= 0 && stop.ReviewerStep < len(view.Steps) {
			view.Steps[stop.ReviewerStep].BudgetStop = stop
		}
	}
	if p.AgentHandoff != nil {
		view.AgentHandoff = &ReviewHandoff{AgentReviewHandoff: *p.AgentHandoff}
		for _, index := range p.SkippedSlots() {
			slot := contract.Slots[index]
			view.AgentHandoff.Skipped = append(view.AgentHandoff.Skipped, SkippedReviewStep{Slot: index, Name: slot.ConfigKey, Kind: slot.Kind})
		}
	}
	projectCheckDecisions(&view, p)
	view.LastResultObservedAt = reviewObservedBoundary(p)
	if view.Status == ReviewStatusPassed || view.Status == ReviewStatusFailed || view.Status == ReviewStatusBlocked || view.Status == ReviewStatusAborted {
		view.FinishedAt = view.LastResultObservedAt
	}
	return view
}

func projectReviewStep(w *work.Workflow, contract *work.ReviewContract, step work.ReviewStep, address work.AttemptRef, outcome work.StepOutcome) ReviewStep {
	view := ReviewStep{Address: address, Slot: stepSlot(step), Outcome: outcome}
	switch step := step.(type) {
	case *work.CheckStep:
		view.Kind = ReviewStepKindCheck
		view.Command = step.Command
		if step.Result != nil {
			view.ExitCode = cloneIntPointer(step.Result.ExitCode)
		}
	case *work.AgentReviewStep:
		view.Kind = ReviewStepKindAgentReview
		view.Verdict = step.Verdict
		view.LimitDecision = step.LimitDecision
		e := projectExecution(w, &step.Execution, AgentExecutionPurposeReview, address)
		view.Execution = &e
	case *work.ManualReviewStep:
		view.Kind = ReviewStepKindManual
		if exit, ok := step.CommandResult.(*work.ExitedProcess); ok {
			view.ExitCode = cloneIntPointer(exit.Code)
		}
	}
	slot := contract.Slots[view.Slot]
	view.Name, view.RepairAssessment = slot.ConfigKey, slot.RepairAssessment
	return view
}

func projectReviewStatus(outcome work.ReviewOutcome, p *work.ReviewPhase, repairAssessment bool) ReviewStatus {
	// Execution ownership is independent of an earlier failed slot. Never make
	// an in-flight child disappear behind an aggregate review result.
	if len(p.Steps) > 0 {
		switch step := p.Steps[len(p.Steps)-1].(type) {
		case *work.AgentReviewStep:
			if _, running := step.Execution.Process.(*work.RunningProcess); running {
				return ReviewStatusRunning
			}
		case *work.CheckStep:
			if step.Pending() {
				return ReviewStatusRunning
			}
		}
	}
	if p.Abort != nil {
		return ReviewStatusAborted
	}
	if p.ExecutionFailure != nil || p.AdmissionFailure != nil {
		return ReviewStatusFailed
	}
	if len(p.Steps) > 0 {
		if step, ok := p.Steps[len(p.Steps)-1].(*work.ManualReviewStep); ok && len(step.ReadOnlyFailures) == 0 && !projectManualCommandFailed(step.CommandResult) {
			switch step.Decision.(type) {
			case nil:
				return ReviewStatusWaitingForManual
			case *work.RequestedChanges:
				// A kept check failure can still dominate the aggregate outcome.
				if repairAssessment && !projectSafetyFailure(p) {
					return ReviewStatusBlocked
				}
			case *work.AbortedReview:
				return ReviewStatusAborted
			}
		}
	}
	switch outcome {
	case work.ReviewPassed, work.ReviewPassedWithWaivers:
		return ReviewStatusPassed
	case work.ReviewFailed:
		return ReviewStatusFailed
	case work.ReviewChangesRequired:
		return ReviewStatusBlocked
	}
	return ReviewStatusRunning
}

func ownedStepFindings(step work.ReviewStep) []work.Finding {
	switch step := step.(type) {
	case *work.CheckStep:
		return step.Findings
	case *work.AgentReviewStep:
		if step.Report != nil {
			return step.Report.Findings
		}
	case *work.ManualReviewStep:
		return step.Findings
	}
	return nil
}

func flatFindingIndex(w *work.Workflow, ref work.FindingRef) int {
	p := w.Phases[ref.Phase].(*work.ReviewPhase)
	index := ref.Finding
	for _, step := range p.Steps[:ref.Step] {
		index += len(ownedStepFindings(step))
	}
	return index
}

func projectFinding(w *work.Workflow, finding *work.Finding, ref work.FindingRef, step string, actor work.AttemptRef) ReviewFinding {
	view := ReviewFinding{Actor: &actor, Address: &ref, ReportedType: FindingType(finding.Classification), Type: FindingType(finding.Classification), Title: finding.Title, Description: finding.Description, SuggestedAction: finding.SuggestedAction, Step: step, Decision: finding.Disposition()}
	for _, disposition := range finding.Dispositions {
		if _, promoted := disposition.(*work.PromotedFinding); promoted {
			view.Type = FindingTypeBlocking
		}
	}
	switch decision := view.Decision.(type) {
	case *work.WaivedFinding:
		view.Waiver = decision.Reason
	case *work.DismissedFinding:
		view.Waiver = decision.Reason
	case *work.DowngradedFinding:
		view.Type, view.DowngradeReason = FindingTypeAdvisory, decision.Reason
	case *work.AddressedFinding:
		view.AddressedManually = decision.Reason
	}
	if finding.Proposal != nil {
		view.TaskProposal = ReviewTaskProposal{Title: finding.Proposal.Title, Description: finding.Proposal.Description, AcceptanceCriteria: finding.Proposal.AcceptanceCriteria}
	}
	if finding.CreatedTask != nil {
		view.CreatedTaskID, view.CreatedTaskAt = finding.CreatedTask.TaskID, &finding.CreatedTask.ObservedAt
	}
	for _, pi := range w.RepairPhases(ref) {
		view.TargetedByRunAttempt = phaseNumber(w, pi, false)
	}
	review := w.Phases[ref.Phase].(*work.ReviewPhase)
	owner := review.Steps[ref.Step]
	ownerSlot := stepSlot(owner)
	if reviewer, ok := owner.(*work.AgentReviewStep); ok {
		exit, exited := reviewer.Execution.Process.(*work.ExitedProcess)
		view.NonAuthoritative = !exited || exit == nil || exit.Code == nil || *exit.Code != 0 || len(reviewer.ReadOnlyFailures) > 0 || reviewer.ExecutionFailure != nil
	}
	for _, later := range review.Steps[ref.Step+1:] {
		if stepSlot(later) == ownerSlot {
			view.Superseded = true
			break
		}
	}
	return view
}

func publicationDestinationBranch(w *work.Workflow, p *work.PublicationPhase) string {
	if sync := p.LatestSync(); sync != nil && sync.Destination.Branch != "" {
		return sync.Destination.Branch
	}
	if dest := w.FixedDestination(); dest != nil {
		return dest.Branch
	}
	return ""
}

func projectPublication(w *work.Workflow, p *work.PublicationPhase) *Finalization {
	view := &Finalization{IntegrationFlow: publication.IntegrationFlowPullRequest, DestinationBranch: publicationDestinationBranch(w, p)}
	if _, direct := p.Target.(*work.DirectMergeTarget); direct {
		view.IntegrationFlow = publication.IntegrationFlowDirectMerge
	}
	// The model has no publication-start command journal; only independently
	// observed delivery produces delivery facts.
	if p.Delivery != nil {
		public, _ := w.PublicCode(p)
		view.Commit = public.Commit
	}
	switch delivery := p.Delivery.(type) {
	case *work.PullRequestDelivery:
		view.PushedAt = &delivery.ObservedAt
	case *work.DirectDelivery:
		if integ := p.ActiveIntegration(); integ != nil && integ.Result != nil {
			view.MergeCommit = integ.Result.Commit
		}
		view.PushedAt = &delivery.ObservedAt
	}
	return view
}

func projectFinalization(view *TaskState, w *work.Workflow, p *work.FinalizationPhase, address work.AttemptRef) {
	// Project only receives a validated snapshot, so the prerequisite exists.
	prerequisite, _ := w.FinalizationContext(address.Phase)
	if address.Workflow == view.CurrentWorkflow {
		publication := w.Phases[prerequisite.Publication.Phase].(*work.PublicationPhase)
		view.Finalization = projectPublication(w, publication)
		if p.Closure != nil {
			view.Finalization.ClosedAt = &p.Closure.At
		}
	}
	if p.Closure != nil {
		event := Event{Address: address, Type: EventTaskClosed, At: p.Closure.At, CloseReason: p.Closure.Reason, PRURL: prerequisite.PullRequest.URL}
		if prerequisite.Outcome != nil {
			event.ObservedPRState = string(prerequisite.Outcome.State)
		}
		view.Events = append(view.Events, event)
	}
	for _, observation := range p.Cleanup {
		if removed, ok := observation.(*work.WorktreeRemoved); ok {
			view.Events = append(view.Events, Event{Address: address, Type: EventWorktreeRemoved, At: removed.At, Worktree: w.Context().Directory})
		}
	}
}

func projectBranchSync(view *TaskState, w *work.Workflow, sync *work.BranchSync, address work.AttemptRef) SyncConflictOperation {
	prepared := w.Context()
	external := w.Phases[address.Phase].(*work.ExternalReviewPhase)
	publicationPhase := w.Phases[external.Publication.Phase].(*work.PublicationPhase)
	destination := w.FixedDestination()
	operation := SyncConflictOperation{Address: address, ID: fmt.Sprintf("%d/%d/%d", address.Workflow, address.Phase, *address.BranchSync), Branch: prepared.TaskBranch, Worktree: prepared.Directory, DefaultBranch: destination.Branch, Checkpoint: SyncConflictCheckpoint(sync.Checkpoint), CreatedAt: sync.StartedAt, UpdatedAt: sync.StartedAt, Phase: SyncConflictPhasePrepared}
	view.Events = append(view.Events, Event{Address: address, Type: EventBranchSyncStarted, At: sync.StartedAt, Branch: prepared.TaskBranch, DefaultBranch: destination.Branch, Worktree: prepared.Directory, Commit: sync.Checkpoint.LocalHead, Checkpoint: operation.Checkpoint})
	if sync.ConflictResolution != nil {
		resolution := sync.ConflictResolution
		operation.ConflictFiles = cloneStrings(resolution.Files)
		e := projectExecution(w, &resolution.Execution, AgentExecutionPurposeSyncConflictResolution, address)
		operation.Execution = &e
		operation.Phase = SyncConflictPhaseResolving
		if e.FinishedAt != nil {
			operation.UpdatedAt, operation.Phase = *e.FinishedAt, SyncConflictPhaseUnresolved
		}
		view.Events = append(view.Events, Event{Address: address, Type: EventSyncConflictStarted, At: e.StartedAt, Attempt: *address.BranchSync + 1, DefaultBranch: destination.Branch, PRURL: publicationPhase.Delivery.(*work.PullRequestDelivery).PullRequest.URL, Execution: &e, Branch: prepared.TaskBranch, Worktree: prepared.Directory, ConflictFiles: cloneStrings(resolution.Files)})
		if e.FinishedAt != nil {
			typeOf := EventSyncConflictFailed
			if e.Status == RunStatusSucceeded {
				typeOf = EventSyncConflictFinished
			}
			view.Events = append(view.Events, Event{Address: address, Type: typeOf, At: *e.FinishedAt, Attempt: *address.BranchSync + 1, DefaultBranch: destination.Branch, PRURL: publicationPhase.Delivery.(*work.PullRequestDelivery).PullRequest.URL, Execution: &e, Branch: prepared.TaskBranch, Worktree: prepared.Directory, ConflictFiles: cloneStrings(resolution.Files)})
		}
	}
	if sync.LocalCommit != nil {
		view.Events = append(view.Events, Event{Address: address, Type: EventBranchSyncCommitted, At: sync.LocalCommit.ObservedAt, Branch: prepared.TaskBranch, Worktree: prepared.Directory, Commit: sync.LocalCommit.Head})
		operation.LocalHead, operation.UpdatedAt, operation.Phase = sync.LocalCommit.Head, sync.LocalCommit.ObservedAt, SyncConflictPhaseLocalCompleted
	}
	if sync.Push != nil {
		view.Events = append(view.Events, Event{Address: address, Type: EventBranchSyncPushed, At: sync.Push.ObservedAt, Branch: prepared.TaskBranch, Worktree: prepared.Directory, Commit: sync.LocalCommit.Head})
		operation.ObservedRemoteHead, operation.UpdatedAt, operation.Phase = sync.LocalCommit.Head, sync.Push.ObservedAt, SyncConflictPhasePushed
	}
	if sync.Rollback != nil {
		rollback := sync.Rollback
		view.Events = append(view.Events, Event{Address: address, Type: EventBranchSyncRolledBack, At: rollback.ObservedAt, Branch: prepared.TaskBranch, DefaultBranch: destination.Branch, Worktree: prepared.Directory, Commit: sync.Checkpoint.LocalHead, Message: rollback.Reason})
	}
	if sync.Rollback == nil && sync.Push == nil && address.Workflow == view.CurrentWorkflow && address.Phase == len(w.Phases)-1 {
		view.ActiveSyncConflict = &operation
	}
	return operation
}

func workflowCompletionRuns(view TaskState) (CompletionRunHistory, error) {
	latest, ok := LatestRun(view)
	if !ok || latest.Completion == nil {
		return CompletionRunHistory{}, fmt.Errorf("current implementation completion is required")
	}
	w := &view.Work.Workflows[view.CurrentWorkflow]
	if _, err := w.Output(work.OutputRef{Phase: latest.Address.Phase}); err != nil {
		return CompletionRunHistory{}, fmt.Errorf("current implementation needs safely captured output: %w", err)
	}
	feature := w.FeatureCompletion()
	if feature == nil {
		return CompletionRunHistory{}, fmt.Errorf("owning workflow has no safely captured feature completion")
	}
	for _, run := range view.Runs {
		if run.Address.Workflow != view.CurrentWorkflow {
			continue
		}
		p := w.Phases[run.Address.Phase].(*work.ImplementationPhase)
		if p.Completion == feature {
			return CompletionRunHistory{Original: run, Latest: latest}, nil
		}
	}
	return CompletionRunHistory{}, fmt.Errorf("feature completion owner is missing from the workflow view")
}

func stepSlot(step work.ReviewStep) int {
	if slot, _, ok := work.StepSlot(step); ok {
		return slot
	}
	return -1
}

func projectManualCommandFailed(result work.ProcessResult) bool {
	if result == nil {
		return false
	}
	exit, ok := result.(*work.ExitedProcess)
	return !ok || exit == nil || exit.Code == nil || *exit.Code != 0
}

func projectCheckDecisions(view *ReviewAttempt, phase *work.ReviewPhase) {
	found, kept := false, true
	var decisionAt time.Time
	for _, finding := range view.Findings {
		// Targeting later repair work is not a disposition of the original report.
		// Keep the operator's explicit automated decision visible in that history.
		finding.TargetedByRunAttempt = 0
		if finding.NonAuthoritative || finding.Superseded || finding.Address == nil || !IsOpenBlockingReviewFinding(finding) {
			continue
		}
		if _, check := phase.Steps[finding.Address.Step].(*work.CheckStep); !check {
			continue
		}
		found = true
		switch decision := finding.Decision.(type) {
		case *work.RepairRequired:
			if decision.At.IsZero() {
				kept = false
			}
			if decision.At.After(decisionAt) {
				decisionAt = decision.At
			}
		case *work.PromotedFinding:
			if decision.At.After(decisionAt) {
				decisionAt = decision.At
			}
		default:
			kept = false
		}
	}
	view.AutomatedBlockerDecisionKept = found && kept
	if !found || phase.AdmissionFailure != nil || phase.ExecutionFailure != nil || phase.Abort != nil || projectSafetyFailure(phase) {
		return
	}
	switch step := phase.Steps[len(phase.Steps)-1].(type) {
	case *work.ManualReviewStep:
		return
	case *work.CheckStep:
		if len(step.DecisionPauses) > 0 {
			last := step.DecisionPauses[len(step.DecisionPauses)-1]
			view.AutomatedBlockerDecisionInterrupted = last.Kind == work.DecisionInputUnavailable && last.At.After(decisionAt)
		}
		if !kept {
			view.Status = ReviewStatusWaitingForAutomatedDecision
		}
	}
	if kept && view.Status == ReviewStatusFailed {
		view.Status = ReviewStatusBlocked
	}
}

func projectSafetyFailure(phase *work.ReviewPhase) bool {
	for index, step := range phase.Steps {
		superseded := false
		for _, later := range phase.Steps[index+1:] {
			if stepSlot(later) == stepSlot(step) {
				superseded = true
				break
			}
		}
		if superseded {
			continue
		}
		switch step := step.(type) {
		case *work.CheckStep:
			if len(step.ReadOnlyFailures) > 0 || step.StartFailure != nil || step.Result == nil || (*step.Result.ExitCode != 0 && len(step.Findings) == 0) {
				return true
			}
		case *work.AgentReviewStep:
			exit, ok := step.Execution.Process.(*work.ExitedProcess)
			if !ok || exit.Code == nil || *exit.Code < 0 || (*exit.Code != 0 && step.Verdict == nil) || len(step.ReadOnlyFailures) > 0 || step.ExecutionFailure != nil {
				return true
			}
		case *work.ManualReviewStep:
			if projectManualCommandFailed(step.CommandResult) || len(step.ReadOnlyFailures) > 0 {
				return true
			}
		}
	}
	return false
}

func projectRunEvents(view *TaskState, run RunAttempt) {
	e := run.Execution
	view.Events = append(view.Events, Event{Address: run.Address, Type: EventRunStarted, Status: RunStatusRunning, At: e.StartedAt, Attempt: run.Attempt, Agent: e.Agent})
	if run.Completion != nil {
		view.Events = append(view.Events, Event{Address: run.Address, Type: EventCompletionRecorded, Status: RunStatusRunning, At: run.Completion.CompletedAt, Attempt: run.Attempt, Agent: e.Agent})
	}
	if e.FinishedAt == nil {
		return
	}
	event := Event{Address: run.Address, Type: EventRunFinished, At: *e.FinishedAt, Attempt: run.Attempt, Status: e.Status, Agent: e.Agent, Execution: &e}
	switch process := e.Process.(type) {
	case *work.InterruptedProcess:
		event.Type = EventRunInterrupted
		event.InterruptionReason = process.Reason
		event.InterruptionTrigger = process.Trigger
	case *work.StartFailedProcess:
		event.Type = EventRunStartFailed
		event.Error = process.Reason
	}
	view.Events = append(view.Events, event)
}
func projectReviewInterruption(view *TaskState, review ReviewAttempt) {
	for _, step := range review.Steps {
		if step.Execution == nil {
			continue
		}
		if interrupted, ok := step.Execution.Process.(*work.InterruptedProcess); ok {
			view.Events = append(view.Events, Event{Address: step.Address, Type: EventReviewInterrupted, At: interrupted.At, Attempt: review.Attempt, Status: RunStatusInterrupted, Agent: step.Execution.Agent, Execution: step.Execution, InterruptionReason: interrupted.Reason, InterruptionTrigger: interrupted.Trigger})
		}
	}
}
func reviewObservedBoundary(phase *work.ReviewPhase) *time.Time {
	var latest time.Time
	observe := func(at time.Time) {
		if at.After(latest) {
			latest = at
		}
	}
	if phase.Abort != nil {
		observe(phase.Abort.At)
	}
	if phase.AgentHandoff != nil {
		observe(phase.AgentHandoff.At)
	}
	if phase.AdmissionFailure != nil {
		observe(phase.AdmissionFailure.At)
	}
	if phase.ExecutionFailure != nil {
		observe(phase.ExecutionFailure.At)
	}
	for _, step := range phase.Steps {
		switch step := step.(type) {
		case *work.CheckStep:
			if step.Result != nil {
				observe(step.Result.FinishedAt)
			}
			if step.StartFailure != nil {
				observe(step.StartFailure.At)
			}
			if step.Interruption != nil {
				observe(step.Interruption.At)
			}
			for _, failure := range step.ReadOnlyFailures {
				observe(failure.At)
			}
		case *work.AgentReviewStep:
			observe(reviewerObservedBoundary(step))
		case *work.ManualReviewStep:
			observe(projectProcessFinish(step.CommandResult))
			switch assessment := step.Decision.(type) {
			case *work.ApprovedReview:
				observe(assessment.At)
			case *work.RequestedChanges:
				observe(assessment.At)
			case *work.AbortedReview:
				observe(assessment.At)
			}
			for _, failure := range step.ReadOnlyFailures {
				observe(failure.At)
			}
		}
	}
	if latest.IsZero() {
		return nil
	}
	return &latest
}

func reviewerObservedBoundary(step *work.AgentReviewStep) time.Time {
	latest := projectProcessFinish(step.Execution.Process)
	if d := step.LimitDecision; d != nil && d.At.After(latest) {
		latest = d.At
	}
	if at := step.CheckoutVerifiedAt; at != nil && at.After(latest) {
		latest = *at
	}
	if failure := step.ExecutionFailure; failure != nil && failure.At.After(latest) {
		latest = failure.At
	}
	for _, failure := range step.ReadOnlyFailures {
		if failure.At.After(latest) {
			latest = failure.At
		}
	}
	return latest
}

func projectProcessFinish(result work.ProcessResult) time.Time {
	switch result := result.(type) {
	case *work.ExitedProcess:
		return result.At
	case *work.InterruptedProcess:
		return result.At
	case *work.StartFailedProcess:
		return result.At
	}
	return time.Time{}
}

func projectPublicationEvents(view *TaskState, w *work.Workflow, p *work.PublicationPhase, address work.AttemptRef) {
	switch delivered := p.Delivery.(type) {
	case *work.PullRequestDelivery:
		public, _ := w.PublicCode(p)
		view.Events = append(view.Events, Event{Address: address, Type: EventChangesPushed, At: delivered.ObservedAt, Branch: w.Context().TaskBranch, PushTarget: w.Context().TaskBranch, Commit: public.Commit}, Event{Address: address, Type: EventPRObserved, At: delivered.ObservedAt, PRURL: delivered.PullRequest.URL, Branch: w.Context().TaskBranch})
	case *work.DirectDelivery:
		destBranch := publicationDestinationBranch(w, p)
		commit := ""
		if integ := p.ActiveIntegration(); integ != nil && integ.Result != nil {
			commit = integ.Result.Commit
		}
		view.Events = append(view.Events, Event{Address: address, Type: EventChangesPushed, At: delivered.ObservedAt, Branch: destBranch, PushTarget: destBranch, Commit: commit})
	}
}
