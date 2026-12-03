package workflow

import (
	"context"
	"fmt"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

func (s *reviewPhaseDriver) nextFollowUps(ctx context.Context, current work.State) (phaseSelection, error) {
	op, outcome, err := s.selectFollowUp(current)
	if err != nil {
		return phaseSelection{}, s.recordFailure(ctx, err)
	}
	if op != nil {
		return runPhase(*op), nil
	}
	if outcome.Aborted {
		s.inv.result.Review = &ReviewLifecycleOutcome{Kind: ReviewLifecycleOutcomeAborted, Context: s.attempt}
		return endPhase(phaseStopped{}), nil
	}
	return endPhase(publicationReady{review: s.attempt}), nil
}

func (s *reviewPhaseDriver) selectFollowUp(current work.State) (*phaseexec.Operation, review.FollowUpOutcome, error) {
	selected, err := s.followUps.Next(current, s.attempt.Review.Address)
	if err != nil {
		return nil, review.FollowUpOutcome{}, err
	}
	if op, ok := selected.Operation(); ok {
		return &op, review.FollowUpOutcome{}, nil
	}
	if request, ok := selected.Input(); ok {
		id, answer, err := s.service.reviewFollowUpAnswer(s.attempt, request)
		if err != nil {
			return nil, review.FollowUpOutcome{}, err
		}
		op, err := s.followUps.Respond(current, id, answer)
		return &op, review.FollowUpOutcome{}, err
	}
	outcome, _ := selected.Outcome()
	return nil, outcome, nil
}

func (s Controller) reviewFollowUpAnswer(current ReviewAttemptContext, request review.FollowUpRequest) (phaseexec.InputID, review.FollowUpAnswer, error) {
	switch input := request.(type) {
	case review.FollowUpSelection:
		selected, err := s.Frontend.SelectSeparateTaskCandidates(current, input.Candidates)
		if err != nil {
			return input.ID, nil, fmt.Errorf("%w: task run %s: %w", review.ErrPresentationUnavailable, current.TaskID(), err)
		}
		return input.ID, review.SelectFollowUps{Candidates: selected}, nil
	case review.FollowUpCreationFailure:
		proceed, err := s.Frontend.ContinueAfterFollowUpCreationFailure(current, input.Candidate, input.Err)
		if err != nil {
			return input.ID, nil, fmt.Errorf("%w: %w", review.ErrPresentationUnavailable, err)
		}
		return input.ID, review.ContinueAfterCreationFailure{Proceed: proceed}, nil
	default:
		return phaseexec.InputID{}, nil, fmt.Errorf("unsupported review follow-up input %T", request)
	}
}
