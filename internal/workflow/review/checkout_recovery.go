package review

import (
	"context"
	"fmt"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// CheckoutFailure explains the retained restoration target and checkout failure.
type CheckoutFailure struct {
	Workdir   string
	Candidate CommittedCandidate
	Kind      work.CheckoutFailureKind
	Reason    string
}

// IsInspectionFailure reports whether checkout verification could not complete
// rather than observing a confirmed checkout difference.
func (f CheckoutFailure) IsInspectionFailure() bool {
	return f.Kind == work.CheckoutFailureInspection
}

const checkoutRecoveryInputKind = "review_checkout_recovery"

// CheckoutRecoveryRequest discloses the exact retained rollback target.
type CheckoutRecoveryRequest struct {
	ID      phaseexec.InputID
	Failure CheckoutFailure
}

// CheckoutRecoveryAnswer grants restoration explicitly; declining preserves the
// checkout and the unresolved recovery record.
type CheckoutRecoveryAnswer struct{ Restore bool }

type CheckoutRecoveryOutcome struct{ Restored bool }

// CheckoutRecovery owns read-only recovery selection and confirmed restoration.
// The failed review evidence is never replaced by a successful rollback.
type CheckoutRecovery struct {
	Restore func(context.Context, string, CommittedCandidate) error

	answered         bool
	restoreAttempted bool
	restored         bool // Actual effect observation, not permission to advance after a failed save.
	restoreErr       error
}

func (s *CheckoutRecovery) Next(current work.State, owner work.AttemptRef) (phaseexec.Selection[CheckoutRecoveryRequest, CheckoutRecoveryOutcome], error) {
	w, phase, err := currentReview(&current, owner)
	if err != nil {
		return phaseexec.Selection[CheckoutRecoveryRequest, CheckoutRecoveryOutcome]{}, err
	}
	recovery := phase.CheckoutRecovery
	if recovery == nil || recovery.RestoredAt != nil || s.answered {
		return phaseexec.Return[CheckoutRecoveryRequest](CheckoutRecoveryOutcome{Restored: recovery != nil && recovery.RestoredAt != nil}), nil
	}
	candidate, err := committedInput(&current, owner)
	if err != nil {
		return phaseexec.Selection[CheckoutRecoveryRequest, CheckoutRecoveryOutcome]{}, err
	}
	request := CheckoutRecoveryRequest{
		ID:      phaseexec.InputID{Owner: owner, Version: current.Version, Kind: checkoutRecoveryInputKind},
		Failure: CheckoutFailure{Workdir: w.Context().Directory, Candidate: candidate, Kind: recovery.Kind, Reason: recovery.Reason},
	}
	return phaseexec.Await[CheckoutRecoveryRequest, CheckoutRecoveryOutcome](request), nil
}

func (s *CheckoutRecovery) Respond(current work.State, id phaseexec.InputID, answer CheckoutRecoveryAnswer) (phaseexec.Operation, error) {
	selected, err := s.Next(current, id.Owner)
	if err != nil {
		return phaseexec.Operation{}, err
	}
	request, _ := selected.Input()
	return phaseexec.Operation{Name: "resolve review checkout recovery", Prepare: func(*work.State) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			if err := ctx.Err(); err != nil {
				return phaseexec.Result{Err: err}
			}
			s.answered = true
			if !answer.Restore {
				return phaseexec.Result{}
			}
			restore := s.Restore
			if restore == nil {
				restore = restoreLocalCandidate
			}
			f := request.Failure
			s.restoreAttempted = true
			restoreErr := restore(ctx, f.Workdir, f.Candidate)
			s.restored = restoreErr == nil
			s.restoreErr = restoreErr
			var effectErr error
			if restoreErr != nil {
				effectErr = fmt.Errorf("rollback failed or incomplete; manual recovery required in %q to branch %s at commit %s: %w", f.Workdir, f.Candidate.Identity.Ref, f.Candidate.Identity.Commit, restoreErr)
			}
			return phaseexec.Result{Update: checkoutRestorationChange(id.Owner, restoreErr, time.Now().UTC()), Err: effectErr}
		}}, nil
	}}, nil
}

func checkoutRestorationChange(owner work.AttemptRef, cause error, at time.Time) phaseexec.Change {
	return func(current *work.State) (bool, error) {
		_, phase, err := currentReview(current, owner)
		if err != nil {
			return false, err
		}
		recovery := phase.CheckoutRecovery
		if cause != nil {
			recovery.Failures = append(recovery.Failures, work.CheckoutRestorationFailure{At: at, Reason: cause.Error()})
		} else {
			recovery.RestoredAt = &at
		}
		return true, nil
	}
}
