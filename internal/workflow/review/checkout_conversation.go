package review

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// CheckoutRecoveryOptions supplies the existing attached conversation and its
// runner. A missing prompt, cancellation, EOF, or false answer preserves changes.
type CheckoutRecoveryOptions struct {
	Context context.Context
	Owner   work.AttemptRef
	Runner  phaseexec.Runner
	Prompt  func(CheckoutViolation) (bool, error)
	Restore func(context.Context, string, CommittedCandidate) error
	Output  io.Writer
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
	answer, err := request.Prompt(opts.Context, opts.Output, opts.Prompt)
	if err != nil || !answer.Restore {
		return errors.Join(request.Advice(), err)
	}
	op, err := phase.Respond(current, request.ID, answer)
	if err != nil {
		return errors.Join(request.Advice(), err)
	}
	_, err = opts.Runner.Execute(opts.Context, current, op)
	return errors.Join(request.Advice(), err, phase.ReportRestoration(opts.Output))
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

// ReportRestoration reports the actual effect even if its receipt could not
// be saved. It does not authorize progression.
func (s *CheckoutRecovery) ReportRestoration(output io.Writer) error {
	if !s.restored || output == nil {
		return nil
	}
	_, err := fmt.Fprintln(output, "Checkout restored. The review step remains failed; no approval or publication was authorized.")
	return err
}
