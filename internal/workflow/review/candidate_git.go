package review

import (
	"context"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/work"
)

// CandidateReader verifies and compares an already selected review revision.
type CandidateReader interface {
	VerifyRevision(context.Context, string, gitmeta.CheckoutIdentity, gitmeta.Revision) error
	DiffStat(context.Context, string, string, string) (string, error)
}

// AdmissionGit selects and retains new review input or verifies retained input on resume.
type AdmissionGit interface {
	SelectReviewRevision(context.Context, gitmeta.ReviewRevisionRequest) (gitmeta.ReviewRevisionSelection, error)
	VerifyRevision(context.Context, string, gitmeta.CheckoutIdentity, gitmeta.Revision) error
	ObserveDestination(context.Context, string, string) (work.Destination, error)
}

// ReviewCandidateGit combines the Git capabilities at workflow composition.
type ReviewCandidateGit interface {
	CheckoutIdentity(context.Context, string) (gitmeta.CheckoutIdentity, error)
	AdmissionGit
	CandidateReader
}

// LocalReviewCandidateGit uses ordinary local Git and the configured origin.
type LocalReviewCandidateGit struct{}

func (LocalReviewCandidateGit) CheckoutIdentity(ctx context.Context, dir string) (gitmeta.CheckoutIdentity, error) {
	return (gitmeta.CandidateOperations{}).CheckoutIdentity(ctx, dir)
}

func (LocalReviewCandidateGit) SelectReviewRevision(ctx context.Context, req gitmeta.ReviewRevisionRequest) (gitmeta.ReviewRevisionSelection, error) {
	return gitmeta.SelectReviewRevision(ctx, req)
}

func (LocalReviewCandidateGit) VerifyRevision(ctx context.Context, dir string, identity gitmeta.CheckoutIdentity, revision gitmeta.Revision) error {
	return gitmeta.VerifyRevision(ctx, dir, identity, revision)
}

func (LocalReviewCandidateGit) CheckCheckout(ctx context.Context, dir string, expected gitmeta.CheckoutIdentity) error {
	return gitmeta.CheckCheckout(ctx, dir, expected)
}

func (LocalReviewCandidateGit) VerifyRetainedRevision(ctx context.Context, dir string, revision gitmeta.Revision) error {
	return gitmeta.VerifyRetainedRevision(ctx, dir, revision)
}

func (LocalReviewCandidateGit) RestoreCheckoutIdentity(ctx context.Context, dir string, identity gitmeta.CheckoutIdentity) error {
	return (gitmeta.CandidateOperations{}).RestoreCheckoutIdentity(ctx, dir, identity)
}

func (LocalReviewCandidateGit) DiffStat(ctx context.Context, dir, baseline, revision string) (string, error) {
	return gitmeta.DiffStat(ctx, dir, baseline, revision)
}

func (LocalReviewCandidateGit) ObserveDestination(ctx context.Context, dir, branch string) (work.Destination, error) {
	commit, err := gitmeta.ObserveRemoteBranch(ctx, dir, branch)
	if err != nil {
		return work.Destination{}, err
	}
	return work.Destination{Remote: "origin", Branch: branch, Commit: commit}, nil
}

func committedInput(snapshot *work.State, ref work.AttemptRef) (CommittedCandidate, error) {
	scope, err := snapshot.ResolveReviewScope(ref)
	if err != nil {
		return CommittedCandidate{}, err
	}
	revision := scope.Revision
	return CommittedCandidate{
		Identity: gitmeta.CheckoutIdentity{Commit: revision.Commit, Ref: "refs/heads/" + scope.TaskBranch},
		Revision: gitmeta.Revision{Commit: revision.Commit, Tree: revision.Tree, RetainedRef: revision.RetainedRef},
	}, nil
}
