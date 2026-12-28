package cli

import (
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

type reviewReadStep struct {
	reviewReadIdentity
	reviewReadAttemptRef
	reviewReadStepRef
	Result                  *reviewReadProcess      `json:"result,omitempty"`
	CheckoutVerifiedAt      *time.Time              `json:"checkout_verified_at,omitempty"`
	Execution               *reviewReadExecution    `json:"execution,omitempty"`
	Assessment              *reviewReadObservation  `json:"assessment,omitempty"`
	Failure                 *reviewReadObservation  `json:"failure,omitempty"`
	ReadOnlyFailures        []reviewReadObservation `json:"read_only_failures,omitempty"`
	CheckDecisions          []reviewReadObservation `json:"check_decisions,omitempty"`
	DecisionPauses          []reviewReadObservation `json:"decision_pauses,omitempty"`
	InspectionPending       *bool                   `json:"inspection_pending,omitempty"`
	InspectionInterruptions []reviewReadProcess     `json:"inspection_interruptions,omitempty"`
}

type reviewReadProcess struct {
	Kind       string     `json:"kind"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	ObservedAt *time.Time `json:"observed_at,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Trigger    string     `json:"trigger,omitempty"`
}

type reviewReadObservation struct {
	Kind   string    `json:"kind"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"`
}

type reviewReadExecution struct {
	Profile        string                  `json:"profile,omitempty"`
	Harness        string                  `json:"harness,omitempty"`
	Model          string                  `json:"model,omitempty"`
	ObservedModel  string                  `json:"observed_model,omitempty"`
	Thinking       string                  `json:"thinking,omitempty"`
	Status         taskstate.RunStatus     `json:"status"`
	Interactive    bool                    `json:"interactive"`
	SessionName    string                  `json:"session_name,omitempty"`
	Command        string                  `json:"command,omitempty"`
	Args           []string                `json:"args,omitempty"`
	SupervisorPID  int                     `json:"supervisor_pid,omitempty"`
	ChildPID       int                     `json:"child_pid,omitempty"`
	StartedAt      time.Time               `json:"started_at,omitzero"`
	DurationMillis *int64                  `json:"duration_millis,omitempty"`
	Session        *reviewReadSession      `json:"session,omitempty"`
	Usage          *reviewReadUsage        `json:"usage,omitempty"`
	UsageCost      *reviewReadUsageCost    `json:"usage_cost,omitempty"`
	UsageCapture   *reviewReadUsageCapture `json:"usage_capture,omitempty"`
}

type reviewReadSession struct {
	ID      string `json:"id,omitempty"`
	LogPath string `json:"log_path,omitempty"`
}

type reviewReadUsage struct {
	InputTokens           int  `json:"input_tokens"`
	CachedInputTokens     *int `json:"cached_input_tokens"`
	OutputTokens          int  `json:"output_tokens"`
	ReasoningOutputTokens int  `json:"reasoning_output_tokens"`
	TotalTokens           int  `json:"total_tokens"`
}

type reviewReadUsageCost struct {
	AmountMicroUSD      int64                    `json:"amount_micro_usd"`
	Currency            string                   `json:"currency,omitempty"`
	Kind                string                   `json:"kind,omitempty"`
	Pricing             *reviewReadUsagePricing  `json:"pricing,omitempty"`
	PricingContributors []reviewReadUsagePricing `json:"pricing_contributors,omitempty"`
	Source              string                   `json:"source,omitempty"`
	Notes               string                   `json:"notes,omitempty"`
}

type reviewReadUsagePricing struct {
	Provider                  string `json:"provider,omitempty"`
	Model                     string `json:"model,omitempty"`
	ServiceTier               string `json:"service_tier,omitempty"`
	EffectiveDate             string `json:"effective_date,omitempty"`
	Unit                      string `json:"unit,omitempty"`
	InputUSDPerMillionTokens  string `json:"input_usd_per_million_tokens,omitempty"`
	CachedUSDPerMillionTokens string `json:"cached_usd_per_million_tokens,omitempty"`
	OutputUSDPerMillionTokens string `json:"output_usd_per_million_tokens,omitempty"`
	ReasoningOutputTreatment  string `json:"reasoning_output_treatment,omitempty"`
	Source                    string `json:"source,omitempty"`
	SourceURL                 string `json:"source_url,omitempty"`
	SourceAccessed            string `json:"source_accessed,omitempty"`
	SourcePublished           string `json:"source_published,omitempty"`
	Notes                     string `json:"notes,omitempty"`
}

type reviewReadUsageCapture struct {
	Status         taskstate.UsageCaptureStatus `json:"status,omitempty"`
	Reason         string                       `json:"reason,omitempty"`
	CandidateCount int                          `json:"candidate_count"`
	CapturedAt     *time.Time                   `json:"captured_at,omitempty"`
}

func (s reviewReadSource) stepDetail(identity reviewReadIdentity, ref reviewReadStepRef) reviewReadStep {
	step := s.attempt.Steps[ref.ID-1]
	view := reviewReadStep{
		reviewReadIdentity: identity, reviewReadAttemptRef: s.ref(), reviewReadStepRef: ref,
	}
	var owned work.ReviewStep
	if s.phase != nil {
		owned = s.phase.Steps[ref.ID-1]
		view.readFacts(owned)
		if manual, ok := owned.(*work.ManualReviewStep); ok {
			view.Assessment = readReviewAssessment(manual.Decision)
		}
	}
	if step.Execution != nil {
		selectedModel := step.Execution.Model
		if agent, ok := owned.(*work.AgentReviewStep); ok {
			// The task-state display model can be overridden by usage capture.
			selectedModel = agent.Execution.Model
		}
		view.Execution = readReviewExecution(step.Execution, selectedModel)
		view.Result = readReviewProcess(step.Execution.Process)
	}
	return view
}

func (v *reviewReadStep) readFacts(step work.ReviewStep) {
	switch s := step.(type) {
	case *work.CheckStep:
		v.CheckDecisions = readCheckDecisions(s)
		v.ReadOnlyFailures, v.DecisionPauses = readReviewViolations(s.ReadOnlyFailures), readReviewPauses(s.DecisionPauses)
		if s.Result != nil {
			v.Result = &reviewReadProcess{Kind: "exited", ExitCode: s.Result.ExitCode, FinishedAt: reviewReadTime(&s.Result.FinishedAt)}
		}
		if s.StartFailure != nil {
			v.Result = readReviewProcess(s.StartFailure)
		}
		if f := s.Interruption; f != nil {
			v.Failure = &reviewReadObservation{Kind: "interrupted", At: f.At.UTC(), Reason: f.Reason}
		}
	case *work.AgentReviewStep:
		v.CheckoutVerifiedAt = s.CheckoutVerifiedAt
		v.ReadOnlyFailures, v.DecisionPauses = readReviewViolations(s.ReadOnlyFailures), readReviewPauses(s.DecisionPauses)
		if f := s.ExecutionFailure; f != nil {
			v.Failure = &reviewReadObservation{Kind: "execution_failed", At: f.At.UTC(), Reason: f.Reason}
		}
	case *work.ManualReviewStep:
		v.ReadOnlyFailures = readReviewViolations(s.ReadOnlyFailures)
		v.Result = readReviewProcess(s.CommandResult)
		v.InspectionPending = s.InspectionPending
		for i := range s.CommandInterruptions {
			v.InspectionInterruptions = append(v.InspectionInterruptions, *readReviewProcess(&s.CommandInterruptions[i]))
		}
	}
}

// readCheckDecisions describes the effective check decision, not its backing finding.
func readCheckDecisions(step *work.CheckStep) []reviewReadObservation {
	var decisions []reviewReadObservation
	for _, f := range step.Findings {
		var decision reviewReadObservation
		switch d := f.Disposition().(type) {
		case *work.RepairRequired:
			if d.At.IsZero() {
				continue
			} // Initial failure, not an operator decision.
			decision = reviewReadObservation{Kind: "keep", At: d.At.UTC()}
		case *work.WaivedFinding:
			decision = reviewReadObservation{Kind: "waive", At: d.At.UTC(), Reason: d.Reason}
		case *work.DowngradedFinding:
			decision = reviewReadObservation{Kind: "downgrade", At: d.At.UTC(), Reason: d.Reason}
		case *work.AddressedFinding:
			decision = reviewReadObservation{Kind: "addressed_manually", At: d.At.UTC(), Reason: d.Reason}
		case *work.DismissedFinding:
			decision = reviewReadObservation{Kind: "dismiss", At: d.At.UTC(), Reason: d.Reason}
		default:
			continue
		}
		decisions = append(decisions, decision)
	}
	return decisions
}

func readReviewAssessment(assessment work.ManualAssessment) *reviewReadObservation {
	switch d := assessment.(type) {
	case *work.ApprovedReview:
		return &reviewReadObservation{Kind: "approved", At: d.At.UTC()}
	case *work.RequestedChanges:
		return &reviewReadObservation{Kind: "changes_requested", At: d.At.UTC()}
	case *work.AbortedReview:
		return &reviewReadObservation{Kind: "aborted", At: d.At.UTC(), Reason: d.Reason}
	}
	return nil
}

func readReviewProcess(process work.ProcessResult) *reviewReadProcess {
	switch p := process.(type) {
	case *work.ExitedProcess:
		return &reviewReadProcess{Kind: "exited", ExitCode: p.Code, FinishedAt: reviewReadTime(&p.At)}
	case *work.InterruptedProcess:
		return &reviewReadProcess{Kind: "interrupted", ObservedAt: reviewReadTime(&p.At), Reason: p.Reason, Trigger: p.Trigger}
	case *work.StartFailedProcess:
		return &reviewReadProcess{Kind: "start_failed", ObservedAt: reviewReadTime(&p.At), Reason: p.Reason}
	case *work.RunningProcess:
		return &reviewReadProcess{Kind: "running"}
	default:
		return nil
	}
}

func readReviewFailure(p *work.ReviewPhase) *reviewReadObservation {
	if f := p.Abort; f != nil {
		return &reviewReadObservation{Kind: "aborted", At: f.At.UTC(), Reason: f.Reason}
	}
	if f := p.CheckoutRecovery; f != nil {
		return &reviewReadObservation{Kind: readCheckoutFailureKind(f.Kind), At: f.At.UTC(), Reason: f.Reason}
	}
	if f := p.ExecutionFailure; f != nil {
		return &reviewReadObservation{Kind: "execution_failed", At: f.At.UTC(), Reason: f.Reason}
	}
	if f := p.AdmissionFailure; f != nil {
		return &reviewReadObservation{Kind: "admission_failed", At: f.At.UTC(), Reason: f.Reason}
	}
	return nil
}

func readReviewViolations(failures []work.ReadOnlyFailure) []reviewReadObservation {
	var observations []reviewReadObservation
	for _, f := range failures {
		observations = append(observations, reviewReadObservation{
			Kind:   readCheckoutFailureKind(f.Kind),
			At:     f.At.UTC(),
			Reason: f.Reason,
		})
	}
	return observations
}

func readCheckoutFailureKind(kind work.CheckoutFailureKind) string {
	if kind == work.CheckoutFailureInspection {
		return "checkout_verification_failed"
	}
	return "checkout_violation"
}

func readReviewPauses(pauses []work.AutomatedDecisionPause) []reviewReadObservation {
	var observations []reviewReadObservation
	for _, p := range pauses {
		observations = append(observations, reviewReadObservation{Kind: string(p.Kind), At: p.At.UTC()})
	}
	return observations
}

func readReviewExecution(e *taskstate.AgentExecution, selectedModel string) *reviewReadExecution {
	view := &reviewReadExecution{
		Profile: e.Profile, Harness: e.Harness, Model: selectedModel, ObservedModel: e.ObservedModel, Thinking: e.Thinking,
		Status: e.Status, Interactive: e.Interactive, Command: e.Command, Args: e.Args, SessionName: e.SessionName,
		StartedAt: e.StartedAt.UTC(), SupervisorPID: e.SupervisorPID, ChildPID: e.ChildPID,
	}
	if duration, known := e.ObservedDuration(); known {
		ms := duration.Milliseconds()
		view.DurationMillis = &ms
	}
	if s := e.Session; s != nil {
		view.Session = &reviewReadSession{ID: s.ID, LogPath: s.LogPath}
	}
	if u := e.Usage; u != nil {
		cached := u.CachedInputTokens
		view.Usage = &reviewReadUsage{InputTokens: u.InputTokens, CachedInputTokens: &cached, OutputTokens: u.OutputTokens,
			ReasoningOutputTokens: u.ReasoningOutputTokens, TotalTokens: u.TotalTokens}
	}
	if c := e.UsageCost; c != nil {
		costView := &reviewReadUsageCost{AmountMicroUSD: c.AmountMicroUSD, Currency: c.Currency, Kind: c.Kind, Source: c.Source, Notes: c.Notes}
		if c.Pricing != nil {
			pricing := reviewReadUsagePricingFromState(*c.Pricing)
			costView.Pricing = &pricing
		}
		if len(c.PricingContributors) > 0 {
			contributors := make([]reviewReadUsagePricing, len(c.PricingContributors))
			for i, contributor := range c.PricingContributors {
				contributors[i] = reviewReadUsagePricingFromState(contributor)
			}
			costView.PricingContributors = contributors
		}
		view.UsageCost = costView
	}
	if c := e.UsageCapture; !c.IsZero() {
		view.UsageCapture = &reviewReadUsageCapture{Status: c.Status, Reason: c.Reason, CandidateCount: c.CandidateCount, CapturedAt: reviewReadTime(c.CapturedAt)}
	}
	return view
}

func reviewReadUsagePricingFromState(p taskstate.AgentUsagePricing) reviewReadUsagePricing {
	return reviewReadUsagePricing{
		Provider:                  p.Provider,
		Model:                     p.Model,
		ServiceTier:               p.ServiceTier,
		EffectiveDate:             p.EffectiveDate,
		Unit:                      p.Unit,
		InputUSDPerMillionTokens:  p.InputUSDPerMillionTokens,
		CachedUSDPerMillionTokens: p.CachedUSDPerMillionTokens,
		OutputUSDPerMillionTokens: p.OutputUSDPerMillionTokens,
		ReasoningOutputTreatment:  p.ReasoningOutputTreatment,
		Source:                    p.Source,
		SourceURL:                 p.SourceURL,
		SourceAccessed:            p.SourceAccessed,
		SourcePublished:           p.SourcePublished,
		Notes:                     p.Notes,
	}
}
