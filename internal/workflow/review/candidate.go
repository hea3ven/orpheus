package review

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"time"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

// CommittedCandidateGit supplies checkout effects without deciding when to restore.
type CommittedCandidateGit interface {
	VerifyRevision(context.Context, string, gitmeta.CheckoutIdentity, gitmeta.Revision) error
	CheckCheckout(context.Context, string, gitmeta.CheckoutIdentity) error
	VerifyRetainedRevision(context.Context, string, gitmeta.Revision) error
	RestoreCheckoutIdentity(context.Context, string, gitmeta.CheckoutIdentity) error
}

// CaptureCommittedCandidate admits the retained revision and returns a read-only
// Git-visible checkout check. Detection never authorizes restoration.
func CaptureCommittedCandidate(ctx context.Context, workdir string, expected gitmeta.CheckoutIdentity, revision gitmeta.Revision, _ *slog.Logger) (CandidateCheck, error) {
	return CaptureCommittedCandidateWithGit(ctx, workdir, expected, revision, localCommittedCandidateGit)
}

// CaptureCommittedCandidateWithGit checks the retained input and its live checkout.
func CaptureCommittedCandidateWithGit(ctx context.Context, workdir string, expected gitmeta.CheckoutIdentity, revision gitmeta.Revision, git CommittedCandidateGit) (CandidateCheck, error) {
	if err := git.VerifyRevision(ctx, workdir, expected, revision); err != nil {
		return nil, err
	}
	return func() error {
		inspection, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := git.CheckCheckout(inspection, workdir, expected); err != nil {
			return fmt.Errorf("review step changed the checkout; changes preserved in %q: %w", workdir, err)
		}
		return nil
	}, nil
}

// RestoreCommittedCandidate discards disclosed Git-visible changes only after the
// caller has obtained explicit operator consent. Other branch refs are untouched.
func RestoreCommittedCandidate(ctx context.Context, workdir string, candidate CommittedCandidate) error {
	return RestoreCommittedCandidateWithGit(ctx, workdir, candidate, localCommittedCandidateGit)
}

// RestoreCommittedCandidateWithGit verifies and restores the authorized identity.
func RestoreCommittedCandidateWithGit(ctx context.Context, workdir string, candidate CommittedCandidate, git CommittedCandidateGit) error {
	if candidate.Identity.Commit != candidate.Revision.Commit {
		return fmt.Errorf("rollback target differs from the retained review revision")
	}
	if err := git.VerifyRetainedRevision(ctx, workdir, candidate.Revision); err != nil {
		return err
	}
	if err := git.RestoreCheckoutIdentity(ctx, workdir, candidate.Identity); err != nil {
		return err
	}
	return git.CheckCheckout(ctx, workdir, candidate.Identity)
}

// HasCandidateChanges reports whether the review worktree contains candidate changes.
func HasCandidateChanges(ctx context.Context, workdir string) (bool, error) {
	status, err := gitmeta.CandidateStatus(ctx, workdir)
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(status)) > 0, nil
}
