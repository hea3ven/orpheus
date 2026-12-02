package workflow

import (
	"context"
	"errors"
	"io"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

func (s *reviewPhaseDriver) reconcile(current work.State) (phaseSelection, bool, error) {
	selected, err := s.recovery.Next(current)
	if err != nil {
		return phaseSelection{}, false, err
	}
	if op, ok := selected.Operation(); ok {
		return runPhase(op), true, nil
	}
	s.recovery = nil
	inspection, _ := selected.Outcome()
	if !reviewStartupStopsForInspection(inspection) {
		return phaseSelection{}, false, nil
	}
	view, err := taskstate.Project(current)
	if err != nil {
		return phaseSelection{}, false, err
	}
	latest, _ := taskstate.LatestReview(view)
	outcome := reviewLifecycleOutcome(ReviewAttemptContext{ReviewContext: s.inv.base, Review: latest}, inspection)
	s.inv.result.Review = &outcome
	return endPhase(phaseStopped{}), true, nil
}

type reviewPipelineFailure struct {
	cause           error
	verifying       bool
	verificationErr error
}

func (s *reviewPhaseDriver) startPipelineRecovery(ctx context.Context, current work.State, cause error) (phaseSelection, error) {
	s.failure = &reviewPipelineFailure{cause: cause}
	return s.nextPipelineRecovery(ctx, current)
}

func (s *reviewPhaseDriver) nextPipelineRecovery(ctx context.Context, current work.State) (phaseSelection, error) {
	failure := s.failure
	if !failure.verifying {
		if op, ok := s.pipeline.VerifyAfterError(current); ok {
			failure.verifying = true
			return runPhase(op), nil
		}
	}
	if recovery, ok := s.pipeline.CheckoutRecoveryAfterError(current); ok {
		s.checkout = newReviewCheckoutRecovery(recovery.Owner, recovery.Restore, recovery.Prompt, recovery.Output)
		return s.nextCheckoutRecovery(ctx, current)
	}
	if failure.verificationErr != nil {
		return phaseSelection{}, s.recordFailure(ctx, errors.Join(failure.cause, failure.verificationErr))
	}
	outcome, err := s.pipeline.ErrorOutcome(current, failure.cause)
	if err != nil {
		return phaseSelection{}, s.recordFailure(ctx, err)
	}
	s.failure = nil
	return s.pipelineFinished(ctx, current, outcome)
}

type reviewCheckoutRecovery struct {
	phase   review.CheckoutRecovery
	owner   work.AttemptRef
	prompt  func(review.CheckoutViolation) (bool, error)
	output  io.Writer
	request *review.CheckoutRecoveryRequest
}

func newReviewCheckoutRecovery(owner work.AttemptRef, restore func(context.Context, string, review.CommittedCandidate) error, prompt func(review.CheckoutViolation) (bool, error), output io.Writer) *reviewCheckoutRecovery {
	return &reviewCheckoutRecovery{phase: review.CheckoutRecovery{Restore: restore}, owner: owner, prompt: prompt, output: output}
}

func (s *reviewPhaseDriver) resumeCheckoutRecovery(ctx context.Context, current work.State, latest taskstate.ReviewAttempt) (phaseSelection, error) {
	base := s.inv.base
	base.Workdir = current.ActiveWorkflow().Context().Directory
	presentation, err := s.service.Frontend.PipelinePresentation(ReviewAttemptContext{ReviewContext: base, Review: latest})
	if err != nil {
		return phaseSelection{}, err
	}
	s.checkout = newReviewCheckoutRecovery(latest.Address, s.service.ReviewEffects.RestoreCandidate, presentation.PromptCheckoutRecovery, presentation.Stderr)
	return s.nextCheckoutRecovery(ctx, current)
}

func (s *reviewPhaseDriver) nextCheckoutRecovery(ctx context.Context, current work.State) (phaseSelection, error) {
	recovery := s.checkout
	selected, err := recovery.phase.Next(current, recovery.owner)
	if err != nil {
		return phaseSelection{}, s.checkoutError(ctx, err)
	}
	if request, ok := selected.Input(); ok {
		recovery.request = &request
		answer, err := request.Prompt(ctx, recovery.output, recovery.prompt)
		if err != nil || !answer.Restore {
			return phaseSelection{}, s.checkoutError(ctx, err)
		}
		op, err := recovery.phase.Respond(current, request.ID, answer)
		if err != nil {
			return phaseSelection{}, s.checkoutError(ctx, err)
		}
		return runPhase(op), nil
	}
	return endPhase(phaseStopped{}), s.checkoutError(ctx, nil)
}

func (s *reviewPhaseDriver) checkoutError(ctx context.Context, err error) error {
	recovery := s.checkout
	if recovery.request != nil {
		err = errors.Join(recovery.request.Advice(), err, recovery.phase.ReportRestoration(recovery.output))
	}
	if s.failure != nil {
		err = s.recordFailure(ctx, errors.Join(s.failure.cause, s.failure.verificationErr, err))
	}
	return err
}
