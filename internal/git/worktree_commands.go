package git

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/hea3ven/orpheus/internal/pathutil"
)

type taskCheckoutCommands interface {
	CanonicalPath(path string) (string, error)
	WorktreeRoot(ctx context.Context, dir string) (string, error)
	CheckRefFormat(ctx context.Context, dir, ref string) error
	RemoteURL(ctx context.Context, dir, remote string) (string, error)
	LocalBranchExists(ctx context.Context, dir, branch string) (bool, error)
	CurrentBranch(ctx context.Context, dir string) (string, error)
	HeadCommit(ctx context.Context, dir string) (string, error)
	FetchDefaultBranch(ctx context.Context, dir, branch string) error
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
	checkoutChanges
}

type checkoutChanges interface {
	HasWorkingTreeChanges(ctx context.Context, dir string) (bool, error)
}

type nativeWorktreeCommands struct{}

func (nativeWorktreeCommands) CheckoutBranch(ctx context.Context, dir, branch string) error {
	return checkoutTaskBranch(ctx, dir, branch)
}

func (nativeWorktreeCommands) HasWorkingTreeChanges(ctx context.Context, dir string) (bool, error) {
	return HasWorkingTreeChanges(ctx, dir)
}

func (nativeWorktreeCommands) CanonicalPath(path string) (string, error) {
	return pathutil.CanonicalAbs(path)
}

func (nativeWorktreeCommands) WorktreeRoot(ctx context.Context, dir string) (string, error) {
	return worktreeRoot(ctx, dir)
}

func (nativeWorktreeCommands) CommonDir(ctx context.Context, dir string) (string, error) {
	return gitCommonDir(ctx, dir)
}

func (nativeWorktreeCommands) CheckRefFormat(ctx context.Context, dir, ref string) error {
	output, err := runGitContext(ctx, dir, "check-ref-format", ref)
	return worktreeCommandError(output, err)
}

func (nativeWorktreeCommands) RemoteURL(ctx context.Context, dir, remote string) (string, error) {
	output, err := runGitContext(ctx, dir, "remote", "get-url", remote)
	return strings.TrimSpace(output), worktreeCommandError(output, err)
}

func worktreeCommandError(output string, err error) error {
	if err != nil && strings.TrimSpace(output) != "" {
		return fmt.Errorf("%w%s", err, gitOutputSuffix(output))
	}
	return err
}

func (nativeWorktreeCommands) LocalBranchExists(ctx context.Context, dir, branch string) (bool, error) {
	return localBranchExists(ctx, dir, branch)
}

func (nativeWorktreeCommands) PathMode(path string) (fs.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return info.Mode(), nil
}

func (nativeWorktreeCommands) CurrentBranch(ctx context.Context, dir string) (string, error) {
	return currentBranchAt(ctx, dir)
}

func (nativeWorktreeCommands) HeadCommit(ctx context.Context, dir string) (string, error) {
	return HeadCommit(ctx, dir)
}

func (nativeWorktreeCommands) FetchDefaultBranch(ctx context.Context, dir, branch string) error {
	return fetchDefaultBranch(ctx, dir, branch)
}

func (nativeWorktreeCommands) FetchTaskBranch(ctx context.Context, dir, branch string) (bool, error) {
	return fetchTaskBranch(ctx, dir, branch)
}

func (nativeWorktreeCommands) VerifyRef(ctx context.Context, dir, ref string) error {
	return verifyRef(ctx, dir, ref)
}

func (nativeWorktreeCommands) RefCommit(ctx context.Context, dir, ref string) (string, error) {
	return gitRefCommit(ctx, dir, ref)
}

func (nativeWorktreeCommands) CreateBranch(ctx context.Context, dir, branch, startRef string) error {
	return createBranch(ctx, dir, branch, startRef)
}

func (nativeWorktreeCommands) AddWorktree(ctx context.Context, dir, path, branch string) error {
	return addWorktree(ctx, dir, path, branch)
}
