package preparation

import (
	"context"
	"io/fs"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

type taskCheckoutCommands interface {
	CanonicalPath(path string) (string, error)
	WorktreeRoot(ctx context.Context, dir string) (string, error)
	CheckRefFormat(ctx context.Context, dir, ref string) error
	RemoteURL(ctx context.Context, dir, remote string) (string, error)
	LocalBranchExists(ctx context.Context, dir, branch string) (bool, error)
	CurrentBranch(ctx context.Context, dir string) (string, error)
	HeadCommit(ctx context.Context, dir string) (string, error)
	FetchBranch(ctx context.Context, dir, branch string) error
	FetchTaskBranch(ctx context.Context, dir, branch string) (bool, error)
	VerifyRef(ctx context.Context, dir, ref string) error
	RefCommit(ctx context.Context, dir, ref string) (string, error)
	CreateBranch(ctx context.Context, dir, branch, startRef string) error
}

// WorktreeCommands supplies the Git and path effects for preparing a linked checkout.
type WorktreeCommands interface {
	taskCheckoutCommands
	CommonDir(ctx context.Context, dir string) (string, error)
	PathMode(path string) (fs.FileMode, error)
	AddWorktree(ctx context.Context, dir, path, branch string) error
}

// RepoRootCommands supplies the Git and path effects for preparing the registered checkout.
type RepoRootCommands interface {
	taskCheckoutCommands
	CheckoutBranch(ctx context.Context, dir, branch string) error
	revisions.Changes
}

type BaselineGit interface {
	revisions.Refs
	revisions.Objects
	CheckoutIdentity(context.Context, string) (gitmeta.CheckoutIdentity, error)
	CheckRefFormat(context.Context, string, string) error
	WorktreeRoot(context.Context, string) (string, error)
}

type Git interface {
	WorktreeCommands
	RepoRootCommands
	BaselineGit
}

type ResetGit interface {
	tasktarget.CleanupGit
	revisions.Changes
	BaselineGit
	CanonicalPath(path string) (string, error)
	AddWorktree(ctx context.Context, dir, path, branch string) error
	FetchBranch(ctx context.Context, dir, branch string) error
	VerifyRef(ctx context.Context, dir, ref string) error
	RefCommit(ctx context.Context, dir, ref string) (string, error)
	CheckoutDefaultBranchNoOverwriteIgnore(ctx context.Context, repoRoot, defaultBranch string) error
	CheckoutTaskBranchNoOverwriteIgnore(ctx context.Context, repoRoot, branch string) error
	CheckRepoRootIgnoredObstructions(ctx context.Context, repoPath, targetCommit string) error
	CleanFiles(ctx context.Context, dir string) error
	RemovePartialWorktree(ctx context.Context, repoRoot, worktreePath string) error
	RemoveOwnedWorktreeRegistration(ctx context.Context, commonDir, worktreePath string) error
	ResetHard(ctx context.Context, dir, commit string) error
	ShortStatus(ctx context.Context, dir string) (string, error)
}
