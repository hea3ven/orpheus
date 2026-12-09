package review

import (
	"errors"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func (s *Phase) publicationReady(latest taskstate.ReviewAttempt) (PhaseSelection, error) {
	if s.attempt.Review.Address.RepositoryID == "" {
		s.attempt = AdmittedReview{Review: latest}
		if err := s.opts.Progress(); err != nil {
			return PhaseSelection{}, err
		}
	}
	return finish(PublicationReady{Review: s.attempt}), nil
}

// AbortChange records the operator's decision to stop the current review.
func AbortChange(owner work.AttemptRef, reason string) phaseexec.Change {
	return func(current *work.State) (bool, error) {
		_, phase, err := currentReview(current, owner)
		if err != nil {
			return false, err
		}
		if phase.Abort != nil {
			return false, nil
		}
		if reason == "" {
			return false, errors.New("review abort requires a reason")
		}
		phase.Abort = &work.AbortedReview{At: time.Now().UTC(), Reason: reason}
		return true, nil
	}
}
