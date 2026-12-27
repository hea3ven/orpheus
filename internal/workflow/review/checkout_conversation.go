package review

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// CheckoutRecoveryOptions supplies the existing attached conversation and its
// runner. A missing prompt, cancellation, EOF, or false answer preserves changes.
type CheckoutRecoveryOptions struct {
	Context  context.Context
	Owner    work.AttemptRef
	TaskID   string
	Runner   phaseexec.Runner
	Prompt   func(CheckoutViolation) (bool, error)
	Restore  func(context.Context, string, CommittedCandidate) error
	Output   io.Writer
	Reporter progress.Reporter
}

// ResolveCheckoutRecovery drives the phase-owned recovery boundary. It always
// stops the invocation when recovery is required, even after successful rollback.
func ResolveCheckoutRecovery(opts CheckoutRecoveryOptions) error {
	current, err := opts.Runner.Load(context.WithoutCancel(opts.Context))
	if err != nil {
		return err
	}
	phase := CheckoutRecovery{Restore: opts.Restore}
	selected, err := phase.Next(current, opts.Owner)
	if err != nil {
		return err
	}
	request, required := selected.Input()
	if !required {
		return nil
	}
	report := checkoutRecoveryReporter{taskID: opts.TaskID, reporter: opts.Reporter, output: opts.Output}
	answer, err := report.prompt(opts.Context, request, opts.Prompt)
	if err != nil || !answer.Restore {
		return errors.Join(request.Advice(), err, report.report(opts.Context, request.Violation, phase, false, err))
	}
	op, err := phase.Respond(current, request.ID, answer)
	if err != nil {
		return errors.Join(request.Advice(), err, report.report(opts.Context, request.Violation, phase, false, err))
	}
	saved, err := opts.Runner.Execute(opts.Context, current, op)
	receiptSaved := err == nil && saved.RepositoryID != ""
	return errors.Join(request.Advice(), err, report.report(opts.Context, request.Violation, phase, receiptSaved, err))
}

// Advice explains why even a successful rollback leaves the review failed.
func (r CheckoutRecoveryRequest) Advice() error {
	v := r.Violation
	return fmt.Errorf("review checkout violation: %s; restoration target %s at %s in %q; review remains failed", v.Reason, v.Candidate.Identity.Ref, v.Candidate.Identity.Commit, v.Workdir)
}

// Prompt discloses the rollback and obtains an explicit answer without running
// effects or recording consent. Callers must still execute the response operation.
func (r CheckoutRecoveryRequest) Prompt(ctx context.Context, output io.Writer, prompt func(CheckoutViolation) (bool, error)) (CheckoutRecoveryAnswer, error) {
	if output != nil {
		if _, err := fmt.Fprintf(output, "%v\nRoll back discards staged, unstaged, and non-ignored untracked changes in this task checkout. Ignored files and unrelated branches are preserved. Quit without restoring preserves changes for inspection.\n", r.Advice()); err != nil {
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
	prompt func(CheckoutViolation) (bool, error),
) (CheckoutRecoveryAnswer, error) {
	if r.reporter != nil {
		if err := r.reporter.Context(checkoutViolationDisclosureFields(request.Violation)...); err != nil {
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
	v CheckoutViolation,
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
			r.reporter.Outcome(checkoutPromptStopOutcome(ctx, r.taskID, v, cause))
		} else {
			r.reporter.Outcome(checkoutRestorationOutcome(ctx, r.taskID, v, recovery, receiptSaved, cause))
		}
		return nil
	}
	return recovery.reportRestoration(r.output, receiptSaved)
}

func (r CheckoutRecoveryRequest) promptChoice(ctx context.Context, prompt func(CheckoutViolation) (bool, error)) (CheckoutRecoveryAnswer, error) {
	if err := ctx.Err(); err != nil {
		return CheckoutRecoveryAnswer{}, err
	}
	if prompt == nil {
		return CheckoutRecoveryAnswer{}, ErrInteractionRequired
	}
	confirmed, err := prompt(r.Violation)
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
