package review

import (
	"context"
	"errors"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func (s *Phase) reconcile(ctx context.Context, current work.State) (PhaseSelection, bool, error) {
	selected, err := s.recovery.Next(current)
	if err != nil {
		return PhaseSelection{}, false, err
	}
	if op, ok := selected.Operation(); ok {
		return run(op), true, nil
	}
	s.recovery = nil
	inspection, _ := selected.Outcome()
	switch inspection.Condition {
	case phaseexec.AttachedExecutionRecoverable, phaseexec.AttachedExecutionAlreadyRecovered,
		phaseexec.AttachedExecutionLive, phaseexec.AttachedExecutionUnverifiable:
		view, err := taskstate.Project(current)
		if err != nil {
			return PhaseSelection{}, false, err
		}
		latest, _ := taskstate.LatestReview(view)
		if err := s.reportScope(current, latest.Address); err != nil {
			return PhaseSelection{}, false, err
		}
		if outcome, ok := reviewerRecoveryOutcome(current.TaskID, latest, inspection); ok {
			s.reporter().Outcome(outcome)
		}
		if inspection.Condition == phaseexec.AttachedExecutionRecoverable {
			s.reportReviewOutcome(ctx, latest)
		}
		s.opts.Recovered(latest, inspection)
		return finish(Stopped{}), true, nil
	}
	// Only a new task-run controller reconciles a missing result. A check
	// reserved by this invocation must never be replayed on a write error.
	if current.ActiveWorkflow().LastPhase().(*work.ReviewPhase).PendingCheck() != nil {
		w := current.ActiveWorkflow()
		phaseOwner := work.AttemptRef{
			RepositoryID: current.RepositoryID,
			TaskID:       current.TaskID,
			Workflow:     len(current.Workflows) - 1,
			Phase:        len(w.Phases) - 1,
		}
		if err := s.reportScope(current, phaseOwner); err != nil {
			return PhaseSelection{}, false, err
		}
		return run(s.interruptPendingCheck(phaseOwner)), true, nil
	}
	return PhaseSelection{}, false, nil
}

func (s *Phase) interruptPendingCheck(phaseOwner work.AttemptRef) phaseexec.Operation {
	return phaseexec.Operation{Name: "recover interrupted review check", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		w := current.ActiveWorkflow()
		phase := w.LastPhase().(*work.ReviewPhase)
		check := phase.PendingCheck()
		// If result recording lost the mutation lock, the error path may
		// have saved the bookkeeping failure separately from the command.
		check.Interruption = phase.ExecutionFailure
		phase.ExecutionFailure = nil
		if check.Interruption == nil {
			check.Interruption = &work.ReviewExecutionFailure{At: time.Now().UTC(), Reason: "No check result or start failure was recorded."}
		}
		stepIndex := len(phase.Steps) - 1
		name := ""
		if slots := w.ReviewContracts[phase.Contract].Slots; check.Slot >= 0 && check.Slot < len(slots) {
			name = slots[check.Slot].ConfigKey
		}
		return phaseexec.Prepared{Changed: true, Run: func(context.Context) phaseexec.Result {
			if name == "" {
				return phaseexec.Result{}
			}
			return phaseexec.Result{Err: s.reportInterruptedCheckStep(phaseOwner, stepIndex, name)}
		}}, nil
	}}
}

type phaseFailure struct {
	cause           error
	verifying       bool
	verificationErr error
}

func (s *Phase) startPipelineRecovery(ctx context.Context, current work.State, cause error) (PhaseSelection, error) {
	if phaseexec.IsSaveError(cause) {
		return PhaseSelection{}, s.recordFailure(ctx, current, s.pipeline.finishSaveError(cause))
	}
	s.failure = &phaseFailure{cause: cause}
	return s.nextPipelineRecovery(ctx, current)
}

func (s *Phase) nextPipelineRecovery(ctx context.Context, current work.State) (PhaseSelection, error) {
	failure := s.failure
	if !failure.verifying {
		if op, ok := s.pipeline.VerifyAfterError(current, failure.cause); ok {
			failure.verifying = true
			return run(op), nil
		}
	}
	if recovery, ok := s.pipeline.CheckoutRecoveryAfterError(current); ok {
		return s.startCheckoutRecovery(ctx, current, recovery)
	}
	if failure.verificationErr != nil {
		return PhaseSelection{}, s.recordFailure(ctx, current, errors.Join(failure.cause, failure.verificationErr))
	}
	outcome, err := s.pipeline.ErrorOutcome(current, failure.cause)
	if err != nil {
		return PhaseSelection{}, s.recordFailure(ctx, current, err)
	}
	s.failure = nil
	return s.pipelineFinished(ctx, current, outcome)
}

type phaseCheckoutRecovery struct {
	CheckoutRecoveryOptions
	phase        CheckoutRecovery
	request      *CheckoutRecoveryRequest
	report       checkoutRecoveryReporter
	receiptSaved bool
}

func (s *Phase) resumeCheckoutRecovery(ctx context.Context, current work.State, latest taskstate.ReviewAttempt) (PhaseSelection, error) {
	opts, err := s.opts.CheckoutOptions(current, latest)
	if err != nil {
		return PhaseSelection{}, err
	}
	return s.startCheckoutRecovery(ctx, current, opts)
}

func (s *Phase) startCheckoutRecovery(ctx context.Context, current work.State, opts CheckoutRecoveryOptions) (PhaseSelection, error) {
	if opts.Reporter == nil {
		opts.Reporter = s.opts.Reporter
	}
	if opts.TaskID == "" {
		opts.TaskID = s.opts.Task.ID
	}
	s.checkout = &phaseCheckoutRecovery{
		CheckoutRecoveryOptions: opts,
		phase:                   CheckoutRecovery{Restore: opts.Restore},
		report:                  checkoutRecoveryReporter{taskID: opts.TaskID, reporter: opts.Reporter, output: opts.Output},
	}
	return s.nextCheckoutRecovery(ctx, current)
}

func (s *Phase) nextCheckoutRecovery(ctx context.Context, current work.State) (PhaseSelection, error) {
	recovery := s.checkout
	selected, err := recovery.phase.Next(current, recovery.Owner)
	if err != nil {
		return PhaseSelection{}, s.checkoutError(ctx, current, err)
	}
	if request, ok := selected.Input(); ok {
		recovery.request = &request
		answer, err := recovery.report.prompt(ctx, request, recovery.Prompt)
		if err != nil || !answer.Restore {
			return PhaseSelection{}, s.checkoutError(ctx, current, err)
		}
		op, err := recovery.phase.Respond(current, request.ID, answer)
		if err != nil {
			return PhaseSelection{}, s.checkoutError(ctx, current, err)
		}
		return run(op), nil
	}
	outcome, _ := selected.Outcome()
	recovery.receiptSaved = outcome.Restored
	return finish(Stopped{}), s.checkoutError(ctx, current, nil)
}

func (s *Phase) checkoutError(ctx context.Context, current work.State, err error) error {
	recovery := s.checkout
	if recovery.request != nil {
		reportErr := recovery.report.report(ctx, recovery.request.Violation, recovery.phase, recovery.receiptSaved, err)
		err = errors.Join(recovery.request.Advice(), err, reportErr)
	}
	if s.failure != nil {
		err = s.recordFailure(ctx, current, errors.Join(s.failure.cause, s.failure.verificationErr, err))
	}
	return err
}
