package review

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// PhaseOptions wires Review's dependencies, effects, and presentation.
// The phase owns admission, pipeline execution, continuation, and recovery.
type PhaseOptions struct {
	Paths           state.Paths
	Source          task.RepositorySource
	Task            task.Task
	CandidateGit    ReviewCandidateGit
	Effects         Effects
	Runner          phaseexec.Runner
	Probe           phaseexec.ProcessProbe
	Reporter        progress.Reporter
	Logger          *slog.Logger
	AgentLauncher   agentexec.Launcher
	Environment     []string
	UsageCaptureEnv map[string]string
	RecordChildPID  func(work.AttemptRef, int) error
	ValidateAnswer  func(context.Context, phaseexec.InputID) error
	Presentation    Presentation
}

// Phase is the task-run selector for all Review work, including admission.
// A fresh entry can inspect the predecessor's output; pipeline execution starts
// only after the controller commits the selected reservation operation.
type Phase struct {
	opts                    PhaseOptions
	initial                 bool
	initialReview           taskstate.ReviewAttempt
	recovery                *ExecutionRecovery
	attempt                 admittedReview
	admission               *admission
	intent                  admissionIntent
	pipeline                *pipelineExecution
	finishDiagnostics       func(pipelineOutcome, error)
	failure                 *phaseFailure
	checkout                *phaseCheckoutRecovery
	completed               bool
	continueMode            *admissionMode
	scopeReported           *work.AttemptRef
	interruptedStepReported *work.AttemptRef
	resumedCheckReported    *work.AttemptRef
	waivedPassReported      *work.AttemptRef
}

func (s *Phase) reporter() progress.Reporter {
	return progress.OrNop(s.opts.Reporter)
}

func (s *Phase) reportScope(current work.State, owner work.AttemptRef) error {
	phaseOwner := owner
	phaseOwner.Step = nil
	if s.scopeReported != nil && s.scopeReported.Equal(phaseOwner) {
		return nil
	}
	fields, err := reviewScopeFields(current, phaseOwner)
	if err != nil {
		return err
	}
	if len(fields) > 0 {
		if err := s.reporter().Context(fields...); err != nil {
			return fmt.Errorf("%w: %w", ErrPresentationUnavailable, err)
		}
	}
	s.scopeReported = &phaseOwner
	return nil
}

func (s *Phase) reportInterruptedCheckStep(owner work.AttemptRef, stepIndex int, name string) error {
	stepOwner := owner
	stepOwner.Step = &stepIndex
	if s.interruptedStepReported != nil && s.interruptedStepReported.Equal(stepOwner) {
		return nil
	}
	if err := s.reporter().Context(progress.Disclosure("Previous %s check interrupted; outcome unknown", name)); err != nil {
		return fmt.Errorf("%w: %w", ErrPresentationUnavailable, err)
	}
	s.interruptedStepReported = &stepOwner
	return nil
}

func (s *Phase) reportInterruptedCheck(current work.State, owner work.AttemptRef) error {
	name, stepIndex, ok := interruptedCheckStep(current, owner)
	if !ok {
		return nil
	}
	return s.reportInterruptedCheckStep(owner, stepIndex, name)
}

func (s *Phase) reportResumedAutomatedCheck(current work.State, owner work.AttemptRef) error {
	phaseOwner := owner
	phaseOwner.Step = nil
	if s.resumedCheckReported != nil && s.resumedCheckReported.Equal(phaseOwner) {
		return nil
	}
	fields, err := resumedAutomatedCheckFields(current, phaseOwner)
	if err != nil {
		return err
	}
	if len(fields) > 0 {
		if err := s.reporter().Context(fields...); err != nil {
			return fmt.Errorf("%w: %w", ErrPresentationUnavailable, err)
		}
	}
	s.resumedCheckReported = &phaseOwner
	return nil
}

func (s *Phase) reportPassedWithWaivers(current work.State, owner work.AttemptRef) {
	phaseOwner := owner
	phaseOwner.Step = nil
	if s.waivedPassReported != nil && s.waivedPassReported.Equal(phaseOwner) {
		return
	}
	if outcome, ok := reviewPassedWithWaiversOutcome(current, phaseOwner); ok {
		s.reporter().Outcome(outcome)
		s.waivedPassReported = &phaseOwner
	}
}

// NewPhase resumes persisted Review work, or admits a fresh Review after an
// explicit predecessor outcome when entry is provided.
func NewPhase(opts PhaseOptions, entry *work.AttemptRef) *Phase {
	s := &Phase{opts: opts, initial: entry == nil}
	if entry == nil {
		s.recovery = &ExecutionRecovery{Trigger: "task_run", Probe: opts.Probe}
	} else {
		s.beginAdmission(*entry, admissionFresh)
	}
	return s
}

// PhaseOutcome is a stop or a handoff for the workflow controller.
type PhaseOutcome interface{ phaseOutcome() }

type Stopped struct{}

// PublicationReady reports that review is finished. It does not grant consent.
type PublicationReady struct{ Review work.AttemptRef }

func (Stopped) phaseOutcome()          {}
func (PublicationReady) phaseOutcome() {}
func (RepairNeeded) phaseOutcome()     {}

// PhaseSelection is the result of asking this phase for its next operation.
type PhaseSelection = phaseexec.Selection[struct{}, PhaseOutcome]

func run(op phaseexec.Operation) PhaseSelection  { return phaseexec.Run[struct{}, PhaseOutcome](op) }
func finish(outcome PhaseOutcome) PhaseSelection { return phaseexec.Return[struct{}](outcome) }

// Next selects one Review operation or returns its outcome. Attached frontend
// conversations produce typed answers; their mutations go through the runner.
func (s *Phase) Next(ctx context.Context, current work.State) (PhaseSelection, error) {
	switch {
	case s.admission != nil:
		return s.nextAdmission(ctx, current)
	case s.checkout != nil:
		return s.nextCheckoutRecovery(ctx, current)
	case s.failure != nil:
		return s.nextPipelineRecovery(ctx, current)
	case s.pipeline != nil:
		return s.nextPipeline(ctx, current)
	}
	if s.recovery != nil {
		if selected, handled, err := s.reconcile(ctx, current); err != nil || handled {
			return selected, err
		}
	}
	return s.progress(ctx, current)
}

func (s *Phase) progress(ctx context.Context, current work.State) (PhaseSelection, error) {
	latest, next, err := NextProgress(current, s.completed)
	if err != nil {
		return PhaseSelection{}, err
	}
	if s.initial && s.initialReview.Address.RepositoryID == "" {
		s.initialReview = latest
	}
	switch next {
	case ReviewActive:
		if err := s.reportScope(current, latest.Address); err != nil {
			return PhaseSelection{}, err
		}
		return finish(Stopped{}), nil
	case ReviewRecoverCheckout:
		if err := s.reportScope(current, latest.Address); err != nil {
			return PhaseSelection{}, err
		}
		return s.startCheckoutRecovery(ctx, current, latest.Address)
	case ReviewContinue, ReviewHandoff:
		if s.continueMode == nil {
			return run(s.continuation(latest.Address)), nil
		}
		s.beginAdmission(latest.Address, *s.continueMode)
		return s.nextAdmission(ctx, current)

	case ReviewRequestRepair:
		if err := s.reportScope(current, latest.Address); err != nil {
			return PhaseSelection{}, err
		}
		return s.nextRepair(current)
	case ReviewPassed:
		// An externally answered final step may have new forward requirements.
		if s.initial && s.continueMode == nil {
			return run(s.continuation(latest.Address)), nil
		}
		if err := s.reportScope(current, latest.Address); err != nil {
			return PhaseSelection{}, err
		}
		s.reportPassedWithWaivers(current, latest.Address)
		// A forward contract can finish review without running another step.
		s.reportReviewOutcome(ctx, latest)
		return s.publicationReady(latest)
	case ReviewBlocked:
		if err := s.reportScope(current, latest.Address); err != nil {
			return PhaseSelection{}, err
		}
		s.reporter().Outcome(reviewBlockedStopOutcome(s.opts.Task.ID))
		return finish(Stopped{}), nil
	default:
		s.beginAdmission(latest.Address, admissionFresh)
		return s.nextAdmission(ctx, current)
	}
}

func (s *Phase) continuation(owner work.AttemptRef) phaseexec.Operation {
	return continueAdmission(s.opts.Paths, owner, s.opts.CandidateGit,
		func(mode admissionMode) { s.continueMode = &mode })
}

func (s *Phase) nextRepair(current work.State) (PhaseSelection, error) {
	admission := RepairAdmission{Paths: s.opts.Paths, Repository: s.opts.Source.Repository}
	selected, err := admission.Next(current)
	if err != nil {
		return PhaseSelection{}, err
	}
	if op, ok := selected.Operation(); ok {
		s.initial = false
		return run(op), nil
	}
	repair, _ := selected.Outcome()
	repair.PipelineRanThisInvocation = s.completed
	return finish(repair), nil
}

func (s *Phase) beginAdmission(owner work.AttemptRef, mode admissionMode) {
	s.admission = &admission{
		Paths:            s.opts.Paths,
		Repository:       s.opts.Source.Repository,
		Task:             s.opts.Task,
		Git:              s.opts.CandidateGit,
		HasAgentLauncher: s.opts.AgentLauncher != nil,
		Reporter:         s.opts.Reporter,
	}
	s.intent = admissionIntent{Owner: owner, Mode: mode}
}

func (s *Phase) nextAdmission(ctx context.Context, current work.State) (PhaseSelection, error) {
	selected, err := s.admission.Next(current, s.intent)
	if err != nil {
		return PhaseSelection{}, err
	}
	if op, ok := selected.Operation(); ok {
		return run(op), nil
	}
	if request, ok := selected.Input(); ok {
		return s.answerPriorFindings(ctx, current, request)
	}
	outcome, _ := selected.Outcome()
	switch outcome := outcome.(type) {
	case admissionBlocked:
		if !outcome.Interrupted {
			s.logAdmissionBlocked(ctx, current)
		}
		s.reporter().Outcome(priorFindingsBlockedOutcome(s.opts.Task.ID, outcome.Interrupted))
		return finish(Stopped{}), nil
	case admittedReview:
		s.logImplementationHandoff(ctx, current, outcome.Review)
		return s.startPipeline(ctx, current, outcome)
	default:
		return PhaseSelection{}, errors.New("review admission returned no outcome")
	}
}

func (s *Phase) answerPriorFindings(ctx context.Context, current work.State, request priorFindingsRequest) (PhaseSelection, error) {
	var dispositions []FreshReviewBlockerDisposition
	var err error
	if s.opts.Presentation.PromptPriorFindings == nil {
		err = ErrInteractionRequired
	} else {
		dispositions, err = s.opts.Presentation.PromptPriorFindings(s.opts.Task.ID, request.Blockers)
	}
	interrupted := errors.Is(err, ErrFreshReviewBlockerDispositionInterrupted)
	if err != nil && !interrupted {
		switch {
		case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil):
			s.reporter().Outcome(priorFindingsBlockedOutcome(s.opts.Task.ID, true))
		case errors.Is(err, ErrInteractionRequired):
			s.reporter().Outcome(priorFindingsUnavailableOutcome(s.opts.Task.ID))
		}
		return PhaseSelection{}, fmt.Errorf("task run %s: prompt fresh review blocker dispositions: %w", s.opts.Task.ID, err)
	}
	op, err := s.admission.Respond(current, request.ID, priorFindingsAnswer{Dispositions: dispositions, Interrupted: interrupted})
	if err != nil {
		return PhaseSelection{}, fmt.Errorf("task run %s: %w", s.opts.Task.ID, err)
	}
	return run(op), nil
}

func (s *Phase) startPipeline(ctx context.Context, current work.State, attempt admittedReview) (PhaseSelection, error) {
	s.admission = nil
	s.continueMode = nil
	s.initial = false
	s.attempt = attempt
	if err := s.reportScope(current, attempt.Review.Address); err != nil {
		return PhaseSelection{}, s.recordFailure(ctx, current, err)
	}
	if attempt.Execution.kind == executionRetryCheck {
		if err := s.reportInterruptedCheck(current, attempt.Review.Address); err != nil {
			return PhaseSelection{}, s.recordFailure(ctx, current, err)
		}
	}
	if attempt.Execution.ResumesAutomatedDecision() {
		if err := s.reportResumedAutomatedCheck(current, attempt.Review.Address); err != nil {
			return PhaseSelection{}, s.recordFailure(ctx, current, err)
		}
	}
	opts := s.pipelineRunOptions(ctx, attempt)
	s.finishDiagnostics = startPipelineDiagnostics(opts)
	s.pipeline = newPipelineExecution(opts)
	return s.nextPipeline(ctx, current)
}

func (s *Phase) pipelineRunOptions(runCtx context.Context, attempt admittedReview) pipelineRunOptions {
	return pipelineRunOptions{
		Effects:         s.opts.Effects,
		ValidateAnswer:  s.opts.ValidateAnswer,
		Source:          s.opts.Source,
		Task:            s.opts.Task,
		CandidateGit:    s.opts.CandidateGit,
		Context:         runCtx,
		Runner:          s.opts.Runner,
		Logger:          s.opts.Logger,
		RepoID:          s.opts.Source.Repository.ID,
		TaskID:          s.opts.Task.ID,
		Branch:          attempt.Target.Branch,
		Workdir:         attempt.Target.Worktree,
		Attempt:         attempt.Review,
		Pipeline:        attempt.Pipeline,
		SessionName:     s.opts.Task.ReviewSessionName(),
		Presentation:    s.opts.Presentation,
		Reporter:        s.opts.Reporter,
		AgentConfig:     attempt.AgentConfig,
		AgentLauncher:   s.opts.AgentLauncher,
		Environment:     s.opts.Environment,
		UsageCaptureEnv: s.opts.UsageCaptureEnv,
		RecordChildPID:  s.opts.RecordChildPID,
		AgentResults:    phaseexec.AgentResults{Commit: s.opts.Runner.Commit},
		Execution:       attempt.Execution,
	}
}

func (s *Phase) nextPipeline(ctx context.Context, current work.State) (PhaseSelection, error) {
	selected, err := s.pipeline.Next(current)
	if err != nil {
		return s.startPipelineRecovery(ctx, current, err)
	}
	if request, ok := selected.Input(); ok {
		op, err := s.pipeline.Attach(current, request)
		if err != nil {
			return s.startPipelineRecovery(ctx, current, err)
		}
		return run(op), nil
	}
	if op, ok := selected.Operation(); ok {
		return run(op), nil
	}
	outcome, _ := selected.Outcome()
	return s.pipelineFinished(ctx, current, outcome)
}

func (s *Phase) pipelineFinished(ctx context.Context, current work.State, outcome pipelineOutcome) (PhaseSelection, error) {
	s.finishDiagnostics(outcome, nil)
	s.finishDiagnostics = nil
	s.pipeline = nil
	s.completed = true
	s.logReviewOutcome(ctx, current, s.attempt.Review.Address)
	if outcome.ResumeProgress || outcome.Status == taskstate.ReviewStatusPassed || (outcome.Status == taskstate.ReviewStatusBlocked && !outcome.Paused) {
		return s.progress(ctx, current)
	}
	return finish(Stopped{}), nil
}

// Execute applies Review's error policy to one selected operation. The caller
// still owns the loop and the runner still owns persistence and lock scope.
func (s *Phase) Execute(ctx context.Context, current work.State, op phaseexec.Operation) (work.State, error) {
	if s.failure != nil && s.checkout == nil {
		// The final safety check must run even when the assessment was canceled.
		saved, err := s.opts.Runner.Execute(context.WithoutCancel(ctx), current, op)
		if phaseexec.IsSaveError(err) || saved.RepositoryID == "" {
			return saved, s.recordFailure(ctx, saved, errors.Join(s.failure.cause, err))
		}
		s.failure.verificationErr = err
		return saved, nil
	}
	version := current.Version
	saved, err := s.opts.Runner.Execute(ctx, current, op)
	if err == nil {
		if s.admission != nil && s.intent.Mode == admissionReplacePausedCheck && saved.Version != version {
			// The prior abort commits before any disposition prompt or new review.
			s.logReviewOutcome(ctx, saved, s.intent.Owner)
		}
		return saved, nil
	}
	switch {
	case s.checkout != nil:
		err = s.checkoutError(ctx, saved, err)
	case s.pipeline != nil:
		if phaseexec.IsSaveError(err) {
			return saved, s.recordFailure(ctx, saved, s.pipeline.finishSaveError(saved, err))
		}
		if saved.RepositoryID == "" {
			s.pipeline.finishEmptyStateError(err)
			return saved, s.recordFailure(ctx, saved, err)
		}
		s.failure = &phaseFailure{cause: err}
		return saved, nil
	case s.admission != nil:
		// Resume admission can commit a checkout refusal and still return an error.
		if s.intent.Mode == admissionResume && saved.Version > version {
			s.logReviewOutcome(ctx, saved, s.intent.Owner)
		}
		err = fmt.Errorf("task run %s: admit review attempt: %w", s.opts.Task.ID, err)
	}
	return saved, err
}

func (s *Phase) recordFailure(ctx context.Context, current work.State, cause error) (err error) {
	if s.finishDiagnostics != nil {
		finish := s.finishDiagnostics
		s.finishDiagnostics = nil
		defer func() { finish(pipelineOutcome{}, err) }()
	}
	// A checkpoint error can accompany a valid outer snapshot. Only an
	// empty returned state means there is no committed state to continue from.
	if phaseexec.IsSaveError(cause) || current.RepositoryID == "" {
		return cause
	}
	if s.attempt.Execution.kind == executionRetryCheck {
		phase := current.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		// Until a retry is reserved, a lock error or cancellation leaves the
		// same interruption to resume. Checkout failures still end review.
		if len(phase.Steps) == len(s.attempt.Review.Steps) && phase.AdmissionFailure == nil && phase.CheckoutRecovery == nil {
			return cause
		}
	}
	owner := s.attempt.Review.Address
	switch {
	case errors.Is(cause, ErrInteractionRequired), errors.Is(cause, ErrPresentationUnavailable):
		s.logReviewOutcome(ctx, current, owner)
		return cause
	case errors.Is(cause, ErrInvalidExecution):
		return cause
	}
	saved, saveErr := s.opts.Runner.Commit(context.WithoutCancel(ctx), FailureChange(owner, cause))
	if saveErr != nil {
		return errors.Join(cause, fmt.Errorf("task run %s: record failed review: %w", s.opts.Task.ID, saveErr))
	}
	if ctx.Err() == nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) {
		s.logReviewOutcome(ctx, saved, owner)
	}
	return cause
}
