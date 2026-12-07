package review

import (
	"context"
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// PhaseOptions wires Review's effects and presentation. The phase owns when
// they are needed; hooks do not select or execute Review operations.
type PhaseOptions struct {
	Admission
	CandidateGit    ReviewCandidateGit
	Runner          phaseexec.Runner
	Probe           phaseexec.ProcessProbe
	PipelineName    string
	ValidateOptions func(reviewControls bool) error
	PipelineOptions func(context.Context, AdmittedReview) (PipelineRunOptions, error)
	PriorFindings   func([]FreshReviewBlocker) ([]FreshReviewBlockerDisposition, error)
	CreateBackend   func() (task.CreateMutator, error)
	SelectFollowUps func(AdmittedReview, []SeparateTaskCandidate) ([]SeparateTaskCandidate, error)
	FollowUpFailure func(AdmittedReview, SeparateTaskCandidate, error) (bool, error)
	FollowUpCreated func(AdmittedReview, SeparateTaskCandidate, task.Task) error
	CheckoutOptions func(work.State, taskstate.ReviewAttempt) (CheckoutRecoveryOptions, error)
	Progress        func() error
	Finished        func(AdmittedReview, taskstate.ReviewStatus)
	Recovered       func(taskstate.ReviewAttempt, phaseexec.AttachedExecutionInspection)
	// PreserveFailure recognizes frontend errors that must leave the decision open.
	PreserveFailure func(error) bool
}

// Phase is the task-run selector for all Review work, including admission.
// A fresh entry can inspect the predecessor's output; pipeline execution starts
// only after the controller commits the selected reservation operation.
type Phase struct {
	opts              PhaseOptions
	initial           bool
	initialReview     taskstate.ReviewAttempt
	recovery          *ExecutionRecovery
	attempt           AdmittedReview
	admission         *Admission
	intent            AdmissionIntent
	pipeline          *PipelineExecution
	finishDiagnostics func(PipelineOutcome, error)
	failure           *phaseFailure
	checkout          *phaseCheckoutRecovery
	completed         bool
	followUps         *FollowUps
	continueMode      *AdmissionMode
}

// NewPhase resumes persisted Review work, or admits a fresh Review after an
// explicit predecessor outcome when entry is provided.
func NewPhase(opts PhaseOptions, entry *work.AttemptRef) *Phase {
	s := &Phase{opts: opts, initial: entry == nil}
	if entry == nil {
		s.recovery = &ExecutionRecovery{Trigger: "task_run", Probe: opts.Probe}
	} else {
		s.beginAdmission(*entry, AdmissionFresh)
	}
	return s
}

// PhaseOutcome is a stop or a handoff for the workflow controller.
type PhaseOutcome interface{ phaseOutcome() }

type Stopped struct{}

// PublicationReady reports that all Review work, including follow-up proposals,
// is finished. It does not grant consent.
type PublicationReady struct{ Review AdmittedReview }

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
	case s.followUps != nil:
		return s.nextFollowUps(ctx, current)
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
		if err := s.validate(false); err != nil {
			return PhaseSelection{}, err
		}
		return finish(Stopped{}), s.opts.Progress()
	case ReviewRecoverCheckout:
		if err := s.validate(false); err != nil {
			return PhaseSelection{}, err
		}
		return s.resumeCheckoutRecovery(ctx, current, latest)
	case ReviewContinue:
		if s.continueMode == nil {
			return run(s.continuation(latest.Address)), nil
		}
		s.beginAdmission(latest.Address, *s.continueMode)
		return s.nextAdmission(ctx, current)
	case ReviewRequestRepair:
		return s.nextRepair(current)
	case ReviewFollowUpProposals:
		if err := s.validate(false); err != nil {
			return PhaseSelection{}, err
		}
		// An externally answered final step may have new forward requirements.
		if s.initial && s.continueMode == nil {
			return run(s.continuation(latest.Address)), nil
		}
		// A forward contract can finish review without running another step.
		s.reportReviewOutcome(ctx, latest)
		return s.startFollowUps(ctx, current, latest)
	case ReviewBlocked:
		return finish(Stopped{}), nil
	default:
		if err := s.validate(true); err != nil {
			return PhaseSelection{}, err
		}
		s.beginAdmission(latest.Address, AdmissionFresh)
		return s.nextAdmission(ctx, current)
	}
}

func (s *Phase) validate(reviewControls bool) error {
	if !s.initial {
		return nil
	}
	return s.opts.ValidateOptions(reviewControls)
}

func (s *Phase) continuation(owner work.AttemptRef) phaseexec.Operation {
	return Continue(s.opts.Paths, owner, s.opts.CandidateGit,
		func(mode AdmissionMode) error { return s.validate(mode == AdmissionReplacePausedCheck) },
		func(mode AdmissionMode) { s.continueMode = &mode })
}

func (s *Phase) nextRepair(current work.State) (PhaseSelection, error) {
	admission := RepairAdmission{Paths: s.opts.Paths, Repository: s.opts.Repository, PipelineName: s.opts.PipelineName}
	selected, err := admission.Next(current)
	if err != nil {
		return PhaseSelection{}, err
	}
	if op, ok := selected.Operation(); ok {
		// Overrides were admitted for repair, not for the synthetic manual step.
		s.initial = false
		s.opts.PipelineName = ""
		return run(op), nil
	}
	if repair, ok := selected.Outcome(); ok {
		return finish(repair), nil
	}
	return PhaseSelection{}, errors.New("repair admission must continue the pending review before selecting a repair")
}

func (s *Phase) beginAdmission(owner work.AttemptRef, mode AdmissionMode) {
	admission := s.opts.Admission
	s.admission = &admission
	s.intent = AdmissionIntent{Owner: owner, Mode: mode, PipelineName: s.opts.PipelineName}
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
		return s.answerPriorFindings(current, request)
	}
	outcome, _ := selected.Outcome()
	switch outcome := outcome.(type) {
	case AdmissionBlocked:
		status := taskstate.ReviewStatusBlocked
		if outcome.Interrupted {
			status = taskstate.ReviewStatusAborted
		} else {
			s.logAdmissionBlocked(ctx, current)
		}
		s.opts.Finished(AdmittedReview{Target: outcome.Target, Pipeline: outcome.Pipeline}, status)
		return finish(Stopped{}), nil
	case AdmittedReview:
		s.logImplementationHandoff(ctx, current, outcome.Review)
		return s.startPipeline(ctx, current, outcome)
	default:
		return PhaseSelection{}, errors.New("review admission returned no outcome")
	}
}

func (s *Phase) answerPriorFindings(current work.State, request PriorFindingsRequest) (PhaseSelection, error) {
	dispositions, err := s.opts.PriorFindings(request.Blockers)
	interrupted := errors.Is(err, ErrFreshReviewBlockerDispositionInterrupted)
	if err != nil && !interrupted {
		return PhaseSelection{}, fmt.Errorf("task run %s: prompt fresh review blocker dispositions: %w", s.opts.Task.ID, err)
	}
	op, err := s.admission.Respond(current, request.ID, PriorFindingsAnswer{Dispositions: dispositions, Interrupted: interrupted})
	if err != nil {
		return PhaseSelection{}, fmt.Errorf("task run %s: %w", s.opts.Task.ID, err)
	}
	return run(op), nil
}

func (s *Phase) startPipeline(ctx context.Context, current work.State, attempt AdmittedReview) (PhaseSelection, error) {
	s.admission = nil
	s.initial = false
	s.opts.PipelineName = ""
	s.attempt = attempt
	opts, err := s.opts.PipelineOptions(ctx, attempt)
	if err != nil {
		return PhaseSelection{}, s.recordFailure(ctx, current, err)
	}
	s.finishDiagnostics = StartPipelineDiagnostics(opts)
	s.pipeline = NewPipelineExecution(opts)
	return s.nextPipeline(ctx, current)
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

func (s *Phase) pipelineFinished(ctx context.Context, current work.State, outcome PipelineOutcome) (PhaseSelection, error) {
	s.finishDiagnostics(outcome, nil)
	s.finishDiagnostics = nil
	s.pipeline = nil
	s.completed = true
	s.logReviewOutcome(ctx, current, s.attempt.Review.Address)
	s.opts.Finished(s.attempt, outcome.Status)
	if outcome.Status == taskstate.ReviewStatusPassed || outcome.Status == taskstate.ReviewStatusBlocked {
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
		if s.admission != nil && s.intent.Mode == AdmissionReplacePausedCheck && saved.Version != version {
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
			return saved, s.recordFailure(ctx, saved, s.pipeline.finishSaveError(err))
		}
		if saved.RepositoryID == "" {
			s.pipeline.expandFailedStepOutput()
			return saved, s.recordFailure(ctx, saved, err)
		}
		s.failure = &phaseFailure{cause: err}
		return saved, nil
	case s.followUps != nil:
		err = s.recordFailure(ctx, saved, err)
	case s.admission != nil:
		// Resume admission can commit a checkout refusal and still return an error.
		if s.intent.Mode == AdmissionResume && saved.Version > version {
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
		defer func() { finish(PipelineOutcome{}, err) }()
	}
	// A checkpoint error can accompany a valid outer snapshot. Only an
	// empty returned state means there is no committed state to continue from.
	if phaseexec.IsSaveError(cause) || current.RepositoryID == "" {
		return cause
	}
	owner := s.attempt.Review.Address
	switch {
	case errors.Is(cause, ErrInteractionRequired), errors.Is(cause, ErrPresentationUnavailable):
		s.logReviewOutcome(ctx, current, owner)
		return cause
	case errors.Is(cause, ErrInvalidExecution):
		return cause
	case s.opts.PreserveFailure(cause):
		s.logReviewOutcome(ctx, current, owner)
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
