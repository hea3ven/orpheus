package delivery

import (
	"context"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

type RefCleanup interface {
	DeleteDirectRefs(ctx context.Context, dir, prefix string) error
}

type IntegrationReader interface {
	CommitTree(ctx context.Context, dir, commit string) (string, error)
	Contains(ctx context.Context, dir, tip, ancestor string) (bool, error)
}

type PublishedGit interface {
	revisions.Remote
	CommitTree(ctx context.Context, dir, commit string) (string, error)
}

type RecoveryGit interface {
	revisions.Objects
	WorktreeRoot(ctx context.Context, dir string) (string, error)
	CheckoutIdentity(ctx context.Context, dir string) (gitmeta.CheckoutIdentity, error)
	CheckoutChanges(ctx context.Context, dir, commit string) (string, string, string, error)
	CleanFiles(ctx context.Context, dir string) error
	ResetHard(ctx context.Context, dir, commit string) error
	RefCommit(ctx context.Context, dir, ref string) (string, error)
}

type InputGit interface {
	revisions.Reader
	revisions.Refs
	IntegrationReader
	MergeBase(context.Context, string, string, string) (string, error)
	PublicationDiff(context.Context, string, string, string) (string, error)
}

type Git interface {
	InputGit
	PublishedGit
	RecoveryGit
	RefCleanup
	CheckNoOperation(ctx context.Context, dir string) error
	CommitParents(ctx context.Context, dir, commit string) ([]string, error)
	CommitPublicationIndex(ctx context.Context, dir, branch, message string) (gitmeta.CheckoutIdentity, error)
	ObservePublicHead(ctx context.Context, dir, branch string) (string, error)
	PushNewPublicBranch(ctx context.Context, dir, branch, commit string) error
	ResetSoft(ctx context.Context, dir string, before gitmeta.CheckoutIdentity, parent string) error
	TrackPublicBranch(ctx context.Context, dir, branch, commit string) error
}

type DirectGit interface {
	branchsync.LocalGit
	branchsync.ResolutionGit
	revisions.Reader
	PublishedGit
	CheckoutBranch(ctx context.Context, dir, branch string) error
	CheckoutTrackingBranch(ctx context.Context, repoRoot string, defaultBranch string) error
	FastForward(ctx context.Context, dir, branch, commit string) error
	FetchDestination(ctx context.Context, dir, destinationBranch string) (string, error)
	LocalBranchExists(ctx context.Context, dir, branch string) (bool, error)
	PublicationDiff(ctx context.Context, dir, from, to string) (string, error)
	PushExactCommit(ctx context.Context, dir, branch, commit string) (string, error)
}
