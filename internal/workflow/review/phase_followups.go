package review

import (
	"context"
	"fmt"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func (s *Phase) startFollowUps(ctx context.Context, current work.State, latest taskstate.ReviewAttempt) (PhaseSelection, error) {
	if s.attempt.Review.Address.RepositoryID == "" {
		s.attempt = AdmittedReview{Review: latest}
		if err := s.opts.Progress(); err != nil {
			return PhaseSelection{}, err
		}
	}
	s.followUps = &FollowUps{Backend: s.opts.CreateBackend, Created: func(candidate SeparateTaskCandidate, created task.Task) error {
		return s.opts.FollowUpCreated(s.attempt, candidate, created)
	}}
	return s.nextFollowUps(ctx, current)
}

func (s *Phase) nextFollowUps(ctx context.Context, current work.State) (PhaseSelection, error) {
	selected, err := s.followUps.Next(current, s.attempt.Review.Address)
	if err != nil {
		return PhaseSelection{}, s.recordFailure(ctx, current, err)
	}
	if op, ok := selected.Operation(); ok {
		return run(op), nil
	}
	if request, ok := selected.Input(); ok {
		id, answer, err := s.answerFollowUp(request)
		if err == nil {
			var op phaseexec.Operation
			op, err = s.followUps.Respond(current, id, answer)
			if err == nil {
				return run(op), nil
			}
		}
		return PhaseSelection{}, s.recordFailure(ctx, current, err)
	}
	outcome, _ := selected.Outcome()
	if outcome.Aborted {
		s.logReviewOutcome(ctx, current, s.attempt.Review.Address)
		s.opts.Finished(s.attempt, taskstate.ReviewStatusAborted)
		return finish(Stopped{}), nil
	}
	return finish(PublicationReady{Review: s.attempt}), nil
}

func (s *Phase) answerFollowUp(request FollowUpRequest) (phaseexec.InputID, FollowUpAnswer, error) {
	switch input := request.(type) {
	case FollowUpSelection:
		selected, err := s.opts.SelectFollowUps(s.attempt, input.Candidates)
		if err != nil {
			return input.ID, nil, fmt.Errorf("%w: task run %s: %w", ErrPresentationUnavailable, s.opts.Task.ID, err)
		}
		return input.ID, SelectFollowUps{Candidates: selected}, nil
	case FollowUpCreationFailure:
		proceed, err := s.opts.FollowUpFailure(s.attempt, input.Candidate, input.Err)
		if err != nil {
			return input.ID, nil, fmt.Errorf("%w: task run %s: %w", ErrPresentationUnavailable, s.opts.Task.ID, err)
		}
		return input.ID, ContinueAfterCreationFailure{Proceed: proceed}, nil
	default:
		return phaseexec.InputID{}, nil, fmt.Errorf("unsupported review follow-up input %T", request)
	}
}
