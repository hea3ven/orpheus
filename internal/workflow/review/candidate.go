package review

import (
	"context"
	"fmt"
	"time"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/work"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// CommittedCandidateGit supplies checkout effects without deciding when to restore.
type CommittedCandidateGit interface {
	revisions.Reader
	RestoreCheckoutIdentity(context.Context, string, gitmeta.CheckoutIdentity) error
}

// CaptureCommittedCandidate admits the retained revision and returns a read-only
// Git-visible checkout check. Detection never authorizes restoration.
func CaptureCommittedCandidate(ctx context.Context, git revisions.Reader, workdir string, candidate CommittedCandidate) (CandidateCheck, error) {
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

// RestoreCommittedCandidate discards disclosed Git-visible changes only after the
// caller has obtained explicit operator consent. Other branch refs are untouched.
func RestoreCommittedCandidate(ctx context.Context, git CommittedCandidateGit, workdir string, candidate CommittedCandidate) error {
	if candidate.Identity.Commit != candidate.Revision.Commit {
		return fmt.Errorf("rollback target differs from the retained review revision")
	}
	if err := revisions.VerifyRetainedRevision(ctx, git, workdir, candidate.Revision); err != nil {
		return err
	}
	if err := git.RestoreCheckoutIdentity(ctx, workdir, candidate.Identity); err != nil {
		return err
	}
	return revisions.CheckCheckout(ctx, git, workdir, candidate.Identity)
}
