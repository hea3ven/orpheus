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
	Result                  *reviewReadProcess       `json:"result,omitempty"`
	Execution               *reviewReadExecution     `json:"execution,omitempty"`
	Assessment              *reviewReadAssessment    `json:"assessment,omitempty"`
	Failure                 *reviewReadObservation   `json:"failure,omitempty"`
	ReadOnlyFailures        []reviewReadObservation  `json:"read_only_failures,omitempty"`
	DecisionPauses          []reviewReadObservation  `json:"decision_pauses,omitempty"`
	InspectionPending       *bool                    `json:"inspection_pending,omitempty"`
	InspectionInterruptions []reviewReadProcess      `json:"inspection_interruptions,omitempty"`
	Findings                []reviewReadFindingRef   `json:"findings"`
	AuditFindings           []reviewReadAuditFinding `json:"audit_findings"`
}

type reviewReadAssessment struct {
	reviewReadObservation
	Targets []reviewReadAssessmentTarget `json:"targets,omitzero"`
}

type reviewReadAssessmentTarget struct {
	reviewReadAttemptRef
	Finding     int    `json:"finding,omitempty"`
	Step        int    `json:"step,omitempty"`
	Title       string `json:"title,omitempty"`
	AuditReason string `json:"audit_reason,omitempty"`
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
	AmountMicroUSD int64  `json:"amount_micro_usd"`
	Currency       string `json:"currency,omitempty"`
	Kind           string `json:"kind,omitempty"`
	Source         string `json:"source,omitempty"`
	Notes          string `json:"notes,omitempty"`
}

type reviewReadUsageCapture struct {
	Status         taskstate.UsageCaptureStatus `json:"status,omitempty"`
	Reason         string                       `json:"reason,omitempty"`
	CandidateCount int                          `json:"candidate_count"`
	CapturedAt     *time.Time                   `json:"captured_at,omitempty"`
}

func (s reviewReadSource) stepDetail(identity reviewReadIdentity, state taskstate.TaskState, ref reviewReadStepRef) reviewReadStep {
	step := s.attempt.Steps[ref.ID-1]
	view := reviewReadStep{
		reviewReadIdentity: identity, reviewReadAttemptRef: s.ref(), reviewReadStepRef: ref,
		Findings: []reviewReadFindingRef{}, AuditFindings: []reviewReadAuditFinding{},
	}
	var owned work.ReviewStep
	if s.phase != nil {
		owned = s.phase.Steps[ref.ID-1]
		view.readFacts(owned)
		if manual, ok := owned.(*work.ManualReviewStep); ok {
			view.Assessment = readReviewAssessment(state.Reviews, s.attempt.Address.Workflow, manual.Decision)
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
	for _, entry := range s.findings {
		if entry.step != ref.ID && (entry.step != 0 || entry.finding.Step != step.Name) {
			continue
		}
		if entry.id == 0 {
			view.AuditFindings = append(view.AuditFindings, reviewReadAuditFinding{
				Title: entry.finding.Title, Type: entry.finding.Type, AuditReason: entry.auditReason,
				CreatedTask: entry.createdTask(), reviewReadFindingContent: entry.content(),
			})
			continue
		}
		view.Findings = append(view.Findings, entry.ref())
	}
	return view
}

func (v *reviewReadStep) readFacts(step work.ReviewStep) {
	switch s := step.(type) {
	case *work.CheckStep:
		v.ReadOnlyFailures, v.DecisionPauses = readReviewViolations(s.ReadOnlyFailures), readReviewPauses(s.DecisionPauses)
		if s.Result != nil {
			v.Result = &reviewReadProcess{Kind: "exited", ExitCode: s.Result.ExitCode, FinishedAt: reviewReadTime(&s.Result.FinishedAt)}
		}
		if s.StartFailure != nil {
			v.Result = readReviewProcess(s.StartFailure)
		}
	case *work.AgentReviewStep:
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

func readReviewAssessment(reviews []taskstate.ReviewAttempt, workflow int, assessment work.ManualAssessment) *reviewReadAssessment {
	switch d := assessment.(type) {
	case *work.ApprovedReview:
		return &reviewReadAssessment{reviewReadObservation: reviewReadObservation{Kind: "approved", At: d.At.UTC()}}
	case *work.RequestedChanges:
		view := &reviewReadAssessment{
			reviewReadObservation: reviewReadObservation{Kind: "changes_requested", At: d.At.UTC()},
			Targets:               make([]reviewReadAssessmentTarget, 0, len(d.Targets)),
		}
		for _, target := range d.Targets {
			if ref, ok := readReviewAssessmentTarget(reviews, workflow, target); ok {
				view.Targets = append(view.Targets, ref)
			}
		}
		return view
	case *work.AbortedReview:
		return &reviewReadAssessment{reviewReadObservation: reviewReadObservation{Kind: "aborted", At: d.At.UTC(), Reason: d.Reason}}
	default:
		return nil
	}
}

func readReviewAssessmentTarget(reviews []taskstate.ReviewAttempt, workflow int, target work.FindingRef) (reviewReadAssessmentTarget, bool) {
	for _, review := range reviews {
		if review.Address.Workflow != workflow || review.Address.Phase != target.Phase {
			continue
		}
		ref := reviewReadAttemptRef{Workflow: workflow + 1, Attempt: review.Attempt}
		for _, entry := range reviewReadFindingEntries(review) {
			if entry.finding.Address == nil || *entry.finding.Address != target {
				continue
			}
			if entry.id > 0 {
				return reviewReadAssessmentTarget{reviewReadAttemptRef: ref, Finding: entry.id}, true
			}
			// If a historical target is now audit-only, follow it to its owning step.
			return reviewReadAssessmentTarget{reviewReadAttemptRef: ref, Step: entry.step, Title: entry.finding.Title, AuditReason: entry.auditReason}, true
		}
		break
	}
	return reviewReadAssessmentTarget{}, false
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
	if f := p.ExecutionFailure; f != nil {
		return &reviewReadObservation{Kind: "execution_failed", At: f.At.UTC(), Reason: f.Reason}
	}
	if f := p.AdmissionFailure; f != nil {
		return &reviewReadObservation{Kind: "admission_failed", At: f.At.UTC(), Reason: f.Reason}
	}
	if f := p.CheckoutRecovery; f != nil {
		return &reviewReadObservation{Kind: "checkout_recovery", At: f.At.UTC(), Reason: f.Reason}
	}
	return nil
}

func readReviewViolations(failures []work.ReadOnlyFailure) []reviewReadObservation {
	var observations []reviewReadObservation
	for _, f := range failures {
		observations = append(observations, reviewReadObservation{Kind: "read_only_failure", At: f.At.UTC(), Reason: f.Reason})
	}
	return observations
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
		view.Usage = &reviewReadUsage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			ReasoningOutputTokens: u.ReasoningOutputTokens, TotalTokens: u.TotalTokens}
		if !u.CachedInputUnverified {
			view.Usage.CachedInputTokens = &u.CachedInputTokens
		}
	}
	if c := e.UsageCost; c != nil {
		view.UsageCost = &reviewReadUsageCost{AmountMicroUSD: c.AmountMicroUSD, Currency: c.Currency, Kind: c.Kind, Source: c.Source, Notes: c.Notes}
	}
	if c := e.UsageCapture; !c.IsZero() {
		view.UsageCapture = &reviewReadUsageCapture{Status: c.Status, Reason: c.Reason, CandidateCount: c.CandidateCount, CapturedAt: reviewReadTime(c.CapturedAt)}
	}
	return view
}
