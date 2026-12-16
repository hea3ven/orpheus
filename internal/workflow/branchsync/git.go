package branchsync

import (
	"context"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/workflow/revision"
)

type CheckoutGit interface {
	tasktarget.IdentityGit
	CanonicalPath(path string) (string, error)
	CheckRefFormat(ctx context.Context, dir, ref string) error
	RemoteURL(ctx context.Context, dir, remote string) (string, error)
	HeadCommit(ctx context.Context, dir string) (string, error)
}

type RemoteGit interface {
	CanonicalPath(path string) (string, error)
	RemoteHead(ctx context.Context, dir, branch string) (string, error)
}

type RecoveryGit interface {
	CheckoutGit
	RemoteGit
	revision.Changes
	ResolveRef(ctx context.Context, dir, ref string) (string, error)
	AbortMerge(ctx context.Context, dir string) error
	ResetHard(ctx context.Context, dir, commit string) error
	CleanFiles(ctx context.Context, dir string) error
	FetchBranch(ctx context.Context, dir, branch string) error
	MergeActive(ctx context.Context, dir string) bool
}

type ResolutionGit interface {
	CheckoutGit
	CommitResolution(ctx context.Context, dir, branch string, conflictFiles []string) (string, []string, error)
}

type MergeGit interface {
	revision.Changes
	HeadCommit(ctx context.Context, dir string) (string, error)
	Contains(ctx context.Context, dir, tip, ancestor string) (bool, error)
	CheckMerge(ctx context.Context, dir string, remoteRef string) error
	Merge(ctx context.Context, dir, defaultBranch string, before gitmeta.CheckoutIdentity) (string, error)
	UnmergedFiles(ctx context.Context, dir string) ([]string, error)
}

type LocalGit interface {
	CheckoutGit
	MergeGit
	FetchBranch(ctx context.Context, dir, branch string) error
	VerifyRef(ctx context.Context, dir, ref string) error
	Resolve(ctx context.Context, dir, ref string) (string, error)
}

type Git interface {
	RecoveryGit
	ResolutionGit
	MergeGit
	VerifyRef(ctx context.Context, dir, ref string) error
	FetchTaskBranch(ctx context.Context, dir, branch string) (bool, error)
	FastForwardFromOrigin(ctx context.Context, repoRoot string, branch string) error
	PushTaskBranch(ctx context.Context, dir, branch string) error
}
