package work

import "time"

// Phase is a closed alternative, not a set of independently optional payloads.
// Only ReviewPhase owns steps. Display names and statuses are not stored here.
type Phase interface{ phase() }

// PreparationPhase records establishment of one immutable work context.
type PreparationPhase struct {
	// ResetTarget is durable before destructive effects and immutable on retry.
	ResetTarget   *WorkContext
	Context       *WorkContext
	EstablishedAt *time.Time
}

// ImplementationPhase owns one agent effort, its handoff, and captured output.
// A new agent attempt appends another occurrence; it cannot overwrite this one.
type ImplementationPhase struct {
	Input          *OutputRef
	FollowUp       *ReviewRef
	TargetFindings []FindingRef
	// AdvisoryFindings are selected best-effort input, not repair claims.
	AdvisoryFindings []FindingRef
	Execution        AgentExecution
	Completion       *Completion
	Output           Output
}

// ReviewPhase owns the actual attempts of its referenced required-step contract.
// Scope is inherited by findings; there is no second aggregate result to edit.
type ReviewPhase struct {
	Abort             *AbortedReview
	ExecutionFailure  *ReviewExecutionFailure
	Contract          int
	Scope             ReviewScope
	StartedAt         time.Time
	AdmissionFailure  *ReviewAdmissionFailure
	CheckoutRecovery  *CheckoutRecovery
	RepairBudgetStops []RepairBudgetStop
	AgentHandoff      *AgentReviewHandoff
	Steps             []ReviewStep
}

// PublicationPhase owns input selection, task run authorization, and observed delivery.
// Packaging and provider reconciliation establish Delivery in this same record.
type PublicationPhase struct {
	Review      ReviewRef
	Input       PublicationInput
	Destination Destination
	Comparison  PublicationComparison
	Target      PublicationTarget
	Consent     *PublicationConsent
	// PreparedFrom continues recorded public history without another squash.
	PreparedFrom          *PublicationRef
	SyncFrom              *PublicationRef
	DirectSync            *DirectPublicationSync
	Integration           *DirectIntegration
	Operation             *PublicationOperation
	Delivery              Delivery
	PrivateRefsReleasedAt *time.Time
}

// ExternalReviewPhase owns post-publication PR branch maintenance, not PR feedback.
// Each new synchronization effort appends; push retries finish the same entry.
type ExternalReviewPhase struct {
	Publication PublicationRef
	BranchSyncs []BranchSync
	Outcome     *PROutcome
}

// PROutcome is the terminal provider observation, independent of source closure.
type PROutcome struct {
	State      PRState
	ObservedAt time.Time
}

// PRState identifies a terminal PR outcome.
type PRState string

const (
	PRMerged         PRState = "merged"
	PRClosedUnmerged PRState = "closed_unmerged"
)

// FinalizationPhase owns actual closure and separately appendable cleanup evidence.
// Its prerequisite is the preceding phase in the same workflow.
type FinalizationPhase struct {
	ClosureIntentAt *time.Time
	Closure         *TaskClosure
	Cleanup         []CleanupObservation
}

func (*PreparationPhase) phase()    {}
func (*ImplementationPhase) phase() {}
func (*ReviewPhase) phase()         {}
func (*PublicationPhase) phase()    {}
func (*ExternalReviewPhase) phase() {}
func (*FinalizationPhase) phase()   {}

// ReviewStep is a closed kind of actual attempt. Slot addresses the configurable
// contract entry, not this attempt's identity. Retry appends another step.
type ReviewStep interface{ reviewStep() }

// CheckStep retains the configured check's result and any reported findings.
type CheckStep struct {
	Slot             int
	Command          string
	Result           *CheckResult
	StartFailure     *StartFailedProcess
	Interruption     *ReviewExecutionFailure
	Findings         []Finding
	ReadOnlyFailures []ReadOnlyFailure
	DecisionPauses   []AutomatedDecisionPause
}

// Pending reports whether the reservation still accepts a command result.
func (s *CheckStep) Pending() bool {
	return s.Result == nil && s.StartFailure == nil && s.Interruption == nil
}

// CheckResult is the observed result of a configured check.
type CheckResult struct {
	ExitCode   *int
	FinishedAt time.Time
}

// Waiver is a direct domain disposition, not a question/answer protocol.
type Waiver struct {
	Reason string
	At     time.Time
}

// AgentReviewStep owns a process and any reported findings. Successful exit
// satisfies this slot only when its recorded findings do not require changes.
type AgentReviewStep struct {
	ExecutionFailure   *ReviewExecutionFailure
	Slot               int
	Execution          AgentExecution
	RequiresVerdict    bool
	LimitDecision      *LimitDecision
	CheckoutVerifiedAt *time.Time
	Verdict            *ReviewVerdict
	Report             *ReviewReport
	ReadOnlyFailures   []ReadOnlyFailure
	DecisionPauses     []AutomatedDecisionPause
}

// ManualReviewStep retains submitted findings and its Manual Assessment.
// Existing findings may belong to an unanswered assessment. New manual draft
// edits are appended with the final decision; existing addresses never move.
type ManualReviewStep struct {
	Slot int
	// InspectionPending records whether an inspection command lacks a return observation.
	// Nil means the assessment predates inspection tracking.
	InspectionPending *bool `json:",omitempty"`
	CommandResult     ProcessResult
	// CommandInterruptions retain reaped inspection commands canceled by the
	// operator without deciding or failing the unanswered assessment.
	CommandInterruptions []ExitedProcess
	Findings             []Finding
	Decision             ManualAssessment
	ReadOnlyFailures     []ReadOnlyFailure
}

func (*CheckStep) reviewStep()        {}
func (*AgentReviewStep) reviewStep()  {}
func (*ManualReviewStep) reviewStep() {}

// ManualAssessment separates approval from findings structurally.
type ManualAssessment interface{ manualAssessment() }

// ApprovedReview accepts its step's findings only when none still require work.
type ApprovedReview struct {
	At time.Time
}

// RequestedChanges requires the findings retained by its owning manual step.
type RequestedChanges struct {
	At      time.Time
	Targets []FindingRef
}

// AbortedReview records that the assessment was deliberately stopped.
type AbortedReview struct {
	At     time.Time
	Reason string
}

func (*ApprovedReview) manualAssessment()   {}
func (*RequestedChanges) manualAssessment() {}
func (*AbortedReview) manualAssessment()    {}
