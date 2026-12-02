package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

type reviewReserved struct {
	entry     phaseexec.Operation
	admission *reviewAdmission
}

type publicationReady struct{ review ReviewAttemptContext }

func (reviewReserved) phaseOutcome()   {}
func (publicationReady) phaseOutcome() {}

// reviewPhaseDriver composes Review's admission, execution and post-assessment
// selectors. Only its typed outcomes can leave Review.
type reviewPhaseDriver struct {
	service           Controller
	inv               *advanceInvocation
	initial           bool
	recovery          *review.ExecutionRecovery
	attempt           ReviewAttemptContext
	admission         *reviewAdmission
	repair            *implementationAdmission
	pipeline          *review.PipelineExecution
	finishDiagnostics func(review.PipelineOutcome, error)
	failure           *reviewPipelineFailure
	checkout          *reviewCheckoutRecovery
	completed         bool
	followUps         *review.FollowUps
	continueMode      *review.AdmissionMode
}

func (s Controller) reviewDriver(inv *advanceInvocation, initial bool, admitted *reviewAdmission) phaseDriver {
	driver := reviewPhaseDriver{service: s, inv: inv, initial: initial, admission: admitted}
	if initial {
		driver.recovery = &review.ExecutionRecovery{Trigger: "task_run", Probe: s.ProcessProbe}
	}
	if admitted != nil {
		admitted.admitted = driver.startPipeline
	}
	return phaseDriver{next: driver.next, execute: driver.execute}
}

func (s *reviewPhaseDriver) next(ctx context.Context, current work.State) (phaseSelection, error) {
	if s.repair != nil {
		return s.repair.next(ctx, current)
	}
	if s.admission != nil {
		return s.admission.next(ctx, current)
	}
	if s.checkout != nil {
		return s.nextCheckoutRecovery(ctx, current)
	}
	if s.failure != nil {
		return s.nextPipelineRecovery(ctx, current)
	}
	if s.pipeline != nil {
		return s.nextPipeline(ctx, current)
	}
	if s.followUps != nil {
		return s.nextFollowUps(ctx, current)
	}
	if s.recovery != nil {
		if selected, handled, err := s.reconcile(current); err != nil || handled {
			return selected, err
		}
	}
	latest, next, err := review.NextProgress(current, s.completed)
	if err != nil {
		return phaseSelection{}, err
	}
	return s.progress(ctx, current, latest, next)
}

func (s *reviewPhaseDriver) progress(ctx context.Context, current work.State, latest taskstate.ReviewAttempt, next review.Progression) (phaseSelection, error) {
	switch next {
	case review.ReviewActive:
		if err := s.validate(false); err != nil {
			return phaseSelection{}, err
		}
		return s.service.stopWithProgress(s.inv)
	case review.ReviewRecoverCheckout:
		if err := s.validate(false); err != nil {
			return phaseSelection{}, err
		}
		return s.resumeCheckoutRecovery(ctx, current, latest)
	case review.ReviewContinue:
		return s.continueReview(ctx, current, latest.Address)
	case review.ReviewRequestRepair:
		return s.nextRepair(ctx, current)
	case review.ReviewFollowUpProposals:
		if err := s.validate(false); err != nil {
			return phaseSelection{}, err
		}
		// An externally answered final step may have new forward requirements.
		// Capture them before treating the previously passed contract as final.
		if s.initial && s.continueMode == nil {
			return runPhase(s.continuation(latest.Address)), nil
		}
		return s.startFollowUps(ctx, current, latest)
	case review.ReviewBlocked:
		return endPhase(phaseStopped{}), nil
	default:
		if err := s.validate(true); err != nil {
			return phaseSelection{}, err
		}
		return s.startAdmission(ctx, current, latest.Address, review.AdmissionFresh)
	}
}

func (s *reviewPhaseDriver) validate(reviewControls bool) error {
	if !s.initial {
		return nil
	}
	return validateFixedWorkOptions(s.inv.base.TaskID(), s.inv.options, reviewControls)
}

func (s *reviewPhaseDriver) continueReview(ctx context.Context, current work.State, owner work.AttemptRef) (phaseSelection, error) {
	if s.continueMode == nil {
		return runPhase(s.continuation(owner)), nil
	}
	return s.startAdmission(ctx, current, owner, *s.continueMode)
}

func (s *reviewPhaseDriver) continuation(owner work.AttemptRef) phaseexec.Operation {
	return review.Continue(s.service.Paths, owner, s.service.CandidateGit,
		func(mode review.AdmissionMode) error { return s.validate(mode == review.AdmissionReplacePausedCheck) },
		func(mode review.AdmissionMode) { s.continueMode = &mode })
}

func (s *reviewPhaseDriver) nextRepair(ctx context.Context, current work.State) (phaseSelection, error) {
	admission := review.RepairAdmission{Paths: s.service.Paths, Repository: s.inv.base.Source.Repository, PipelineName: s.inv.pipelineName}
	selected, err := admission.Next(current)
	if err != nil {
		return phaseSelection{}, err
	}
	if op, ok := selected.Operation(); ok {
		// The next turn sees the newly persisted assessment as a continuation.
		// Overrides were admitted for repair, not for the synthetic manual step.
		s.initial = false
		s.inv.pipelineName = ""
		return runPhase(op), nil
	}
	if repair, ok := selected.Outcome(); ok {
		prior := ReviewAttemptContext{ReviewContext: s.inv.base, Review: repair.Review}
		if err := s.service.Frontend.AutonomousFollowUp(prior, prior.Review.Attempt, repair.FollowUp.FindingIndexes); err != nil {
			return phaseSelection{}, err
		}
		s.repair = &implementationAdmission{service: s.service, inv: s.inv, followUp: &repair.FollowUp}
		return s.repair.next(ctx, current)
	}
	return phaseSelection{}, errors.New("repair admission must continue the pending review before selecting a repair")
}

func (s *reviewPhaseDriver) startAdmission(ctx context.Context, current work.State, owner work.AttemptRef, mode review.AdmissionMode) (phaseSelection, error) {
	s.admission = s.service.newReviewAdmission(s.inv, owner, mode)
	s.admission.admitted = s.startPipeline
	return s.admission.next(ctx, current)
}

func (s *reviewPhaseDriver) startPipeline(ctx context.Context, current work.State, attempt ReviewAttemptContext) (phaseSelection, error) {
	s.admission = nil
	s.initial = false
	s.inv.pipelineName = ""
	s.attempt = attempt
	if attempt.Resumed() && s.inv.agentName == "" {
		name, err := resumedReviewImplementerName(attempt)
		if err != nil {
			return phaseSelection{}, err
		}
		s.inv.agentName = name
	}
	opts, err := s.service.pipelineRunOptions(ctx, attempt)
	if err != nil {
		return phaseSelection{}, s.recordFailure(ctx, err)
	}
	s.finishDiagnostics = review.StartPipelineDiagnostics(opts)
	s.pipeline = review.NewPipelineExecution(opts)
	return s.nextPipeline(ctx, current)
}

func (s *reviewPhaseDriver) nextPipeline(ctx context.Context, current work.State) (phaseSelection, error) {
	selected, err := s.pipeline.Next(current)
	if err != nil {
		return s.startPipelineRecovery(ctx, current, err)
	}
	if request, ok := selected.Input(); ok {
		op, err := s.pipeline.Attach(current, request)
		if err != nil {
			return s.startPipelineRecovery(ctx, current, err)
		}
		return runPhase(op), nil
	}
	if op, ok := selected.Operation(); ok {
		return runPhase(op), nil
	}
	outcome, _ := selected.Outcome()
	return s.pipelineFinished(ctx, current, outcome)
}

func (s *reviewPhaseDriver) pipelineFinished(ctx context.Context, current work.State, outcome review.PipelineOutcome) (phaseSelection, error) {
	s.finishDiagnostics(outcome, nil)
	s.finishDiagnostics = nil
	s.pipeline = nil
	s.completed = true
	s.inv.result.Review = &ReviewLifecycleOutcome{Kind: lifecycleKind(outcome.Status), Context: s.attempt}
	if outcome.Status == taskstate.ReviewStatusPassed || outcome.Status == taskstate.ReviewStatusBlocked {
		latest, next, err := review.NextProgress(current, true)
		if err != nil {
			return phaseSelection{}, err
		}
		return s.progress(ctx, current, latest, next)
	}
	return endPhase(phaseStopped{}), nil
}

func lifecycleKind(status taskstate.ReviewStatus) ReviewLifecycleOutcomeKind {
	switch status {
	case taskstate.ReviewStatusPassed:
		return ReviewLifecycleOutcomePassed
	case taskstate.ReviewStatusBlocked:
		return ReviewLifecycleOutcomeBlocked
	case taskstate.ReviewStatusWaitingForManual:
		return ReviewLifecycleOutcomeWaitingForManual
	case taskstate.ReviewStatusWaitingForAutomatedDecision:
		return ReviewLifecycleOutcomeWaitingForAutomatedDecision
	case taskstate.ReviewStatusAborted:
		return ReviewLifecycleOutcomeAborted
	default:
		return ReviewLifecycleOutcomeOperationalFail
	}
}

func (s *reviewPhaseDriver) execute(ctx context.Context, current work.State, op phaseexec.Operation) (work.State, error) {
	runner := s.service.reviewRunner(current.RepositoryID, current.TaskID)
	if s.failure != nil && s.checkout == nil {
		// The final safety check must run even when the assessment was canceled.
		saved, err := runner.Execute(context.WithoutCancel(ctx), current, op)
		s.failure.verificationErr = err
		return saved, nil
	}
	saved, err := runner.Execute(ctx, current, op)
	if err == nil {
		return saved, nil
	}
	switch {
	case s.checkout != nil:
		err = s.checkoutError(ctx, err)
	case s.pipeline != nil:
		s.failure = &reviewPipelineFailure{cause: err}
		return saved, nil
	case s.followUps != nil:
		err = s.recordFailure(ctx, err)
	case s.admission != nil:
		err = fmt.Errorf("task run %s: admit review attempt: %w", s.inv.base.TaskID(), err)
	}
	return saved, err
}

func (s *reviewPhaseDriver) recordFailure(ctx context.Context, err error) error {
	if s.finishDiagnostics != nil {
		s.finishDiagnostics(review.PipelineOutcome{}, err)
		s.finishDiagnostics = nil
	}
	if !preservesReviewDecision(err) {
		runner := s.service.reviewRunner(s.inv.base.RepoID(), s.inv.base.TaskID())
		if _, saveErr := runner.Commit(context.WithoutCancel(ctx), review.FailureChange(s.attempt.Review.Address, err)); saveErr != nil {
			err = errors.Join(err, fmt.Errorf("task run %s: record failed review: %w", s.inv.base.TaskID(), saveErr))
		}
	}
	return err
}

// reviewAdmission is a component of the current driver. A fresh review
// cannot execute until the controller saves the resulting reservation.
type reviewAdmission struct {
	service  Controller
	inv      *advanceInvocation
	phase    review.Admission
	intent   review.AdmissionIntent
	admitted func(context.Context, work.State, ReviewAttemptContext) (phaseSelection, error)
}

func (s Controller) newReviewAdmission(inv *advanceInvocation, owner work.AttemptRef, mode review.AdmissionMode) *reviewAdmission {
	base := inv.base
	return &reviewAdmission{service: s, inv: inv,
		phase: review.Admission{Paths: s.Paths, Repository: base.Source.Repository, Task: base.Task, Git: s.CandidateGit,
			HasAgentLauncher: s.AgentLauncher != nil, ReportSelection: s.Frontend.ReportReviewSelection},
		intent: review.AdmissionIntent{Owner: owner, Mode: mode, PipelineName: inv.pipelineName},
	}
}

func (s *reviewAdmission) next(ctx context.Context, current work.State) (phaseSelection, error) {
	selected, err := s.phase.Next(current, s.intent)
	if err != nil {
		return phaseSelection{}, err
	}
	if op, ok := selected.Operation(); ok {
		return runPhase(op), nil
	}
	if request, ok := selected.Input(); ok {
		return s.priorFindingsAnswer(current, request)
	}
	outcome, _ := selected.Outcome()
	switch outcome := outcome.(type) {
	case review.AdmissionBlocked:
		base := s.inv.base
		base.Target, base.Workdir = outcome.Target, outcome.Target.Worktree
		kind := ReviewLifecycleOutcomeBlocked
		if outcome.Interrupted {
			kind = ReviewLifecycleOutcomeAborted
		}
		s.inv.result.Review = &ReviewLifecycleOutcome{Kind: kind, Context: ReviewAttemptContext{ReviewContext: base, Pipeline: outcome.Pipeline}}
		return endPhase(phaseStopped{}), nil
	case review.ReviewReservation:
		return endPhase(reviewReserved{entry: outcome.Operation, admission: s}), nil
	case review.AdmittedReview:
		base := s.inv.base
		base.Target, base.Workdir = outcome.Target, outcome.Target.Worktree
		attempt := ReviewAttemptContext{ReviewContext: base, Review: outcome.Review, Pipeline: outcome.Pipeline, AgentConfig: outcome.AgentConfig, execution: outcome.Execution}
		if attempt.Resumed() {
			if err := s.service.Frontend.ReviewResumed(attempt); err != nil {
				return phaseSelection{}, err
			}
		}
		if s.admitted == nil {
			return phaseSelection{}, errors.New("review execution requires a reserved review phase")
		}
		return s.admitted(ctx, current, attempt)
	default:
		return phaseSelection{}, errors.New("review admission returned no outcome")
	}
}

func (s *reviewAdmission) priorFindingsAnswer(current work.State, request review.PriorFindingsRequest) (phaseSelection, error) {
	base := s.inv.base
	dispositions, err := s.service.Frontend.PromptFreshReviewBlockerDispositions(base, request.Blockers)
	interrupted := errors.Is(err, review.ErrFreshReviewBlockerDispositionInterrupted)
	if err != nil && !interrupted {
		return phaseSelection{}, fmt.Errorf("task run %s: prompt fresh review blocker dispositions: %w", base.TaskID(), err)
	}
	op, err := s.phase.Respond(current, request.ID, review.PriorFindingsAnswer{Dispositions: dispositions, Interrupted: interrupted})
	if err != nil {
		return phaseSelection{}, fmt.Errorf("task run %s: %w", base.TaskID(), err)
	}
	return runPhase(op), nil
}

func (s *reviewPhaseDriver) startFollowUps(ctx context.Context, current work.State, latest taskstate.ReviewAttempt) (phaseSelection, error) {
	base := s.inv.base
	if s.attempt.Review.Address.RepositoryID == "" {
		s.attempt = ReviewAttemptContext{ReviewContext: base, Review: latest}
		if err := s.service.notify(base.RepoID(), base.Task, true, nil); err != nil {
			return phaseSelection{}, err
		}
	}
	s.followUps = &review.FollowUps{
		Backend: func() (task.CreateMutator, error) { return s.service.BackendFactory(base.Source) },
		Created: func(candidate review.SeparateTaskCandidate, created task.Task) error {
			return s.service.Frontend.SeparateTaskCreated(s.attempt, candidate, created)
		},
	}
	return s.nextFollowUps(ctx, current)
}
