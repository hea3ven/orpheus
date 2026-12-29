package review

import (
	"context"
	"fmt"
	"io"

	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// Advice explains why even a successful rollback leaves the review failed.
func (r checkoutRecoveryRequest) Advice() error {
	f := r.Failure
	if f.IsInspectionFailure() {
		return fmt.Errorf("review checkout verification failed: %s; restoration target %s at %s in %q; review remains failed", f.Reason, f.Candidate.Identity.Ref, f.Candidate.Identity.Commit, f.Workdir)
	}
	return fmt.Errorf("review checkout violation: %s; restoration target %s at %s in %q; review remains failed", f.Reason, f.Candidate.Identity.Ref, f.Candidate.Identity.Commit, f.Workdir)
}

// Prompt discloses the rollback and obtains an explicit answer without running
// effects or recording consent. Callers must still execute the response operation.
func (r checkoutRecoveryRequest) Prompt(ctx context.Context, taskID string, output io.Writer, prompt func(string, CheckoutFailure) (bool, error)) (checkoutRecoveryAnswer, error) {
	if output != nil {
		if _, err := fmt.Fprintf(output, "%v\n%s\n", r.Advice(), checkoutRecoveryGuidance(r.Failure)); err != nil {
			return checkoutRecoveryAnswer{}, err
		}
	}
	return r.promptChoice(ctx, taskID, prompt)
}

type checkoutRecoveryReporter struct {
	taskID    string
	reporter  progress.Reporter
	output    io.Writer
	disclosed bool
	confirmed bool
	reported  bool
}

func (r *checkoutRecoveryReporter) prompt(
	ctx context.Context,
	request checkoutRecoveryRequest,
	prompt func(string, CheckoutFailure) (bool, error),
) (checkoutRecoveryAnswer, error) {
	if r.reporter != nil {
		if err := r.reporter.Context(checkoutRecoveryDisclosureFields(request.Failure)...); err != nil {
			return checkoutRecoveryAnswer{}, fmt.Errorf("%w: %w", ErrPresentationUnavailable, err)
		}
		r.disclosed = true
		answer, err := request.promptChoice(ctx, r.taskID, prompt)
		if err == nil && answer.Restore {
			r.confirmed = true
		}
		return answer, err
	}
	answer, err := request.Prompt(ctx, r.taskID, r.output, prompt)
	r.disclosed = true
	if err == nil && answer.Restore {
		r.confirmed = true
	}
	return answer, err
}

func (r *checkoutRecoveryReporter) report(
	ctx context.Context,
	f CheckoutFailure,
	recovery checkoutRecovery,
	receiptSaved bool,
	cause error,
) error {
	if r.reported || !r.disclosed {
		return nil
	}
	r.reported = true
	if r.reporter != nil {
		if !r.confirmed {
			r.reporter.Outcome(checkoutPromptStopOutcome(ctx, r.taskID, f, cause))
		} else {
			r.reporter.Outcome(checkoutRestorationOutcome(ctx, r.taskID, f, recovery, receiptSaved, cause))
		}
		return nil
	}
	return recovery.reportRestoration(r.output, receiptSaved)
}

func (r checkoutRecoveryRequest) promptChoice(ctx context.Context, taskID string, prompt func(string, CheckoutFailure) (bool, error)) (checkoutRecoveryAnswer, error) {
	if err := ctx.Err(); err != nil {
		return checkoutRecoveryAnswer{}, err
	}
	if prompt == nil {
		return checkoutRecoveryAnswer{}, ErrInteractionRequired
	}
	confirmed, err := prompt(taskID, r.Failure)
	if err != nil {
		return checkoutRecoveryAnswer{}, err
	}
	return checkoutRecoveryAnswer{Restore: confirmed}, ctx.Err()
}

// reportRestoration reports the actual effect even if its receipt could not
// be saved. It does not authorize progression.
func (s *checkoutRecovery) reportRestoration(output io.Writer, receiptSaved bool) error {
	if !s.restored || output == nil {
		return nil
	}
	if !receiptSaved {
		_, err := fmt.Fprintln(output, "Checkout restored, but the local recovery receipt could not be saved. The review step remains failed; no approval or publication was authorized.")
		return err
	}
	_, err := fmt.Fprintln(output, "Checkout restored. The review step remains failed; no approval or publication was authorized.")
	return err
}
