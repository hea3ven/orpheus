package review

import (
	"context"
	"fmt"
	"time"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/work"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// candidateCheck detects Git-visible violations without restoring anything.
type candidateCheck func() error

// committedCandidateGit supplies checkout effects without deciding when to restore.
type committedCandidateGit interface {
	revisions.Reader
	RestoreCheckoutIdentity(context.Context, string, gitmeta.CheckoutIdentity) error
}

// captureCommittedCandidate admits the retained revision and returns a read-only
// Git-visible checkout check. Detection never authorizes restoration.
func captureCommittedCandidate(ctx context.Context, git revisions.Reader, workdir string, candidate CommittedCandidate) (candidateCheck, error) {
	expected := candidate.Identity
	if err := revisions.VerifyRevision(ctx, git, workdir, expected, candidate.Revision); err != nil {
		return nil, err
	}
	return func() error {
		inspection, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := revisions.CheckCheckout(inspection, git, workdir, expected); err != nil {
			if revisions.IsCheckoutDifference(err) {
				return fmt.Errorf("review step changed the checkout; changes preserved in %q: %w", workdir, err)
			}
			return fmt.Errorf("could not inspect review checkout in %q: %w", workdir, err)
		}
		return nil
	}, nil
}

func classifyCheckoutFailure(err error) work.CheckoutFailureKind {
	if revisions.IsCheckoutDifference(err) {
		return work.CheckoutFailureViolation
	}
	return work.CheckoutFailureInspection
}

// restoreCommittedCandidate discards disclosed Git-visible changes only after the
// caller has obtained explicit operator consent. Other branch refs are untouched.
func restoreCommittedCandidate(ctx context.Context, git committedCandidateGit, workdir string, candidate CommittedCandidate) error {
	if err := revisions.VerifyRetainedRevision(ctx, git, workdir, candidate.Revision); err != nil {
		return err
	}
	if err := git.RestoreCheckoutIdentity(ctx, workdir, candidate.Identity); err != nil {
		return err
	}
	return revisions.CheckCheckout(ctx, git, workdir, candidate.Identity)
}
