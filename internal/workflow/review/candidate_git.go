package review

import (
	"context"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/work"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

type CandidateReader interface {
	revisions.Reader
	DiffFiles(ctx context.Context, dir, a, b string) ([]gitmeta.DiffFile, error)
	CommitSubject(context.Context, string, string) (string, error)
}

type SelectionGit interface {
	revisions.Reader
	revisions.Refs
	CommitSummaries(ctx context.Context, dir, from, to string) ([]string, error)
	MergeBase(ctx context.Context, dir, left, right string) (string, error)
}

type AdmissionGit interface {
	SelectionGit
	revisions.Remote
}

type ReviewCandidateGit interface {
	AdmissionGit
	CandidateReader
	RestoreCheckoutIdentity(context.Context, string, gitmeta.CheckoutIdentity) error
}

func committedInput(snapshot *work.State, ref work.AttemptRef) (CommittedCandidate, error) {
	scope, err := snapshot.ResolveReviewScope(ref)
	if err != nil {
		return CommittedCandidate{}, err
	}
	revision := scope.Revision
	return CommittedCandidate{
		Identity: gitmeta.CheckoutIdentity{Commit: revision.Commit, Ref: "refs/heads/" + scope.TaskBranch},
		Revision: revisions.Record{Commit: revision.Commit, Tree: revision.Tree, RetainedRef: revision.RetainedRef},
	}, nil
}
