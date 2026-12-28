package review

import (
	"context"
	"fmt"
	"io"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// CheckoutRecoveryOptions supplies the existing attached conversation for
// checkout rollback. A missing prompt, cancellation, EOF, or false answer preserves changes.
type CheckoutRecoveryOptions struct {
	Owner    work.AttemptRef
	TaskID   string
	Prompt   func(CheckoutFailure) (bool, error)
	Restore  func(context.Context, string, CommittedCandidate) error
	Output   io.Writer
	Reporter progress.Reporter
}

// Advice explains why even a successful rollback leaves the review failed.
func (r CheckoutRecoveryRequest) Advice() error {
	f := r.Failure
	if f.IsInspectionFailure() {
		return fmt.Errorf("review checkout verification failed: %s; restoration target %s at %s in %q; review remains failed", f.Reason, f.Candidate.Identity.Ref, f.Candidate.Identity.Commit, f.Workdir)
	}
	return fmt.Errorf("review checkout violation: %s; restoration target %s at %s in %q; review remains failed", f.Reason, f.Candidate.Identity.Ref, f.Candidate.Identity.Commit, f.Workdir)
}

// Prompt discloses the rollback and obtains an explicit answer without running
// effects or recording consent. Callers must still execute the response operation.
func (r CheckoutRecoveryRequest) Prompt(ctx context.Context, output io.Writer, prompt func(CheckoutFailure) (bool, error)) (CheckoutRecoveryAnswer, error) {
	if output != nil {
		if _, err := fmt.Fprintf(output, "%v\n%s\n", r.Advice(), checkoutRecoveryGuidance(r.Failure)); err != nil {
			return CheckoutRecoveryAnswer{}, err
		}
	}
	return r.promptChoice(ctx, prompt)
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
	request CheckoutRecoveryRequest,
	prompt func(CheckoutFailure) (bool, error),
) (CheckoutRecoveryAnswer, error) {
	if r.reporter != nil {
		if err := r.reporter.Context(checkoutRecoveryDisclosureFields(request.Failure)...); err != nil {
			return CheckoutRecoveryAnswer{}, fmt.Errorf("%w: %w", ErrPresentationUnavailable, err)
		}
		r.disclosed = true
		answer, err := request.promptChoice(ctx, prompt)
		if err == nil && answer.Restore {
			r.confirmed = true
		}
		return answer, err
	}
	answer, err := request.Prompt(ctx, r.output, prompt)
	r.disclosed = true
	if err == nil && answer.Restore {
		r.confirmed = true
	}
	return answer, err
}

func (r *checkoutRecoveryReporter) report(
	ctx context.Context,
	f CheckoutFailure,
	recovery CheckoutRecovery,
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

func (r CheckoutRecoveryRequest) promptChoice(ctx context.Context, prompt func(CheckoutFailure) (bool, error)) (CheckoutRecoveryAnswer, error) {
	if err := ctx.Err(); err != nil {
		return CheckoutRecoveryAnswer{}, err
	}
	if prompt == nil {
		return CheckoutRecoveryAnswer{}, ErrInteractionRequired
	}
	confirmed, err := prompt(r.Failure)
	if err != nil {
		return CheckoutRecoveryAnswer{}, err
	}
	return CheckoutRecoveryAnswer{Restore: confirmed}, ctx.Err()
}

// reportRestoration reports the actual effect even if its receipt could not
// be saved. It does not authorize progression.
func (s *CheckoutRecovery) reportRestoration(output io.Writer, receiptSaved bool) error {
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
