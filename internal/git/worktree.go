package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hea3ven/orpheus/internal/pathutil"
)

func (Commands) CheckRefFormat(ctx context.Context, dir, ref string) error {
	output, err := runGitContext(ctx, dir, "check-ref-format", ref)
	return worktreeCommandError(output, err)
}

func (Commands) RemoteURL(ctx context.Context, dir, remote string) (string, error) {
	output, err := runGitContext(ctx, dir, "remote", "get-url", remote)
	return strings.TrimSpace(output), worktreeCommandError(output, err)
}

func worktreeCommandError(output string, err error) error {
	if err != nil && strings.TrimSpace(output) != "" {
		return fmt.Errorf("%w%s", err, gitOutputSuffix(output))
	}
	return err
}

func validateBranchRef(ctx context.Context, dir string, label string, branch string) error {
	return CheckBranchRef(ctx, Commands{}, dir, label, branch)
}

func CheckBranchRef(ctx context.Context, commands interface {
	CheckRefFormat(context.Context, string, string) error
}, dir, label, branch string) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return fmt.Errorf("%s is required", label)
	}
	if strings.HasPrefix(branch, "-") || isPseudoRevision(branch) {
		return fmt.Errorf("%s %q is not a safe Git branch name", label, branch)
	}

	ref := "refs/heads/" + branch
	if err := commands.CheckRefFormat(ctx, dir, ref); err != nil {
		return fmt.Errorf("%s %q is not a valid Git branch name: %w", label, branch, err)
	}
	return nil
}

func isPseudoRevision(branch string) bool {
	switch branch {
	case "@", "HEAD", "ORIG_HEAD", "FETCH_HEAD", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "AUTO_MERGE":
		return true
	default:
		return false
	}
}

func (Commands) RefCommit(ctx context.Context, dir string, ref string) (string, error) {
	output, err := runGitContext(ctx, dir, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve ref: %w%s", err, gitOutputSuffix(output))
	}
	commit := strings.TrimSpace(output)
	if commit == "" {
		return "", fmt.Errorf("resolve ref: ref has no commit")
	}
	return commit, nil
}

func (Commands) LocalBranchExists(ctx context.Context, repoRoot string, branch string) (bool, error) {
	output, err := runGitContext(ctx, repoRoot, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err == nil {
		return true, nil
	}
	if gitExitCode(err) == 1 {
		return false, nil
	}
	return false, fmt.Errorf("check local branch %q: %w%s", branch, err, gitOutputSuffix(output))
}

func (Commands) FetchBranch(ctx context.Context, repoRoot string, branch string) error {
	output, err := runGitContext(ctx, repoRoot, "fetch", "origin", branch)
	if err != nil {
		return fmt.Errorf("fetch origin/%s: %w%s", branch, err, gitOutputSuffix(output))
	}
	return nil
}

func (c Commands) FetchTaskBranch(ctx context.Context, repoRoot string, branch string) (bool, error) {
	remoteHead := "refs/heads/" + branch
	output, err := runGitContext(ctx, repoRoot, "ls-remote", "--exit-code", "origin", remoteHead)
	if err != nil {
		if gitExitCode(err) == 2 {
			return false, nil
		}
		return false, fmt.Errorf("inspect origin/%s: %w%s", branch, err, gitOutputSuffix(output))
	}
	if strings.TrimSpace(output) == "" {
		return false, nil
	}

	refspec := fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", branch, branch)
	output, err = runGitContext(ctx, repoRoot, "fetch", "origin", refspec)
	if err != nil {
		return false, fmt.Errorf("fetch origin/%s: %w%s", branch, err, gitOutputSuffix(output))
	}

	remoteRef := "refs/remotes/origin/" + branch
	if err := c.VerifyRef(ctx, repoRoot, remoteRef); err != nil {
		return false, err
	}
	return true, nil
}

func (c Commands) CheckoutTrackingBranch(ctx context.Context, repoRoot string, defaultBranch string) error {
	branchExists, err := c.LocalBranchExists(ctx, repoRoot, defaultBranch)
	if err != nil {
		return err
	}

	if branchExists {
		output, err := runGitContext(ctx, repoRoot, "checkout", "--no-guess", defaultBranch)
		if err != nil {
			return fmt.Errorf("checkout default branch %q: %w%s", defaultBranch, err, gitOutputSuffix(output))
		}
		return nil
	}

	remoteBranch := "origin/" + defaultBranch
	output, err := runGitContext(ctx, repoRoot, "checkout", "--track", "-b", defaultBranch, remoteBranch)
	if err != nil {
		return fmt.Errorf("checkout default branch %q from %s: %w%s", defaultBranch, remoteBranch, err, gitOutputSuffix(output))
	}
	return nil
}

func (Commands) CheckoutBranch(ctx context.Context, repoRoot string, branch string) error {
	output, err := runGitContext(ctx, repoRoot, "checkout", branch)
	if err != nil {
		return fmt.Errorf("checkout task branch %q: %w%s", branch, err, gitOutputSuffix(output))
	}
	return nil
}

// HasWorkingTreeChanges reports whether dir has tracked, staged, or untracked changes.
func (c Commands) HasWorkingTreeChanges(ctx context.Context, dir string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := c.Status(ctx, dir)
	if err != nil {
		return false, err
	}
	return len(output) != 0, nil
}

// StageAll stages tracked modifications, tracked deletions, and untracked
// non-ignored files in dir using Git's normal ignore rules.
func (Commands) StageAll(ctx context.Context, dir string) error {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := runGitContext(ctx, dir, "add", "--all")
	if err != nil {
		return fmt.Errorf("stage changes: %w%s", err, gitOutputSuffix(output))
	}
	return nil
}

// HeadCommit returns the current HEAD commit SHA without mutating the repository.
func (Commands) HeadCommit(ctx context.Context, dir string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	output, err := runGitContext(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read HEAD commit: %w%s", err, gitOutputSuffix(output))
	}
	commit := strings.TrimSpace(output)
	if commit == "" {
		return "", errors.New("read HEAD commit: git returned an empty commit")
	}
	return commit, nil
}

// PushTaskBranch pushes a task branch to origin.
func (Commands) PushTaskBranch(ctx context.Context, dir string, branch string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return errors.New("task branch is required")
	}
	if err := validateBranchRef(ctx, dir, "task branch", branch); err != nil {
		return err
	}

	refspec := "refs/heads/" + branch + ":refs/heads/" + branch
	output, err := runGitContext(ctx, dir, "push", "-u", "origin", refspec)
	if err != nil {
		return fmt.Errorf("push task branch %q to origin: %w%s", branch, err, gitOutputSuffix(output))
	}
	return nil
}

func (Commands) VerifyRef(ctx context.Context, repoRoot string, ref string) error {
	output, err := runGitContext(ctx, repoRoot, "show-ref", "--verify", "--quiet", ref)
	if err == nil {
		return nil
	}
	return fmt.Errorf("verify fetched ref %q: %w%s", ref, err, gitOutputSuffix(output))
}

func (Commands) CreateBranch(ctx context.Context, repoRoot string, branch string, startPoint string) error {
	output, err := runGitContext(ctx, repoRoot, "branch", branch, startPoint)
	if err != nil {
		return fmt.Errorf("create task branch %q from %q: %w%s", branch, startPoint, err, gitOutputSuffix(output))
	}
	return nil
}

func (Commands) AddWorktree(ctx context.Context, repoRoot string, path string, branch string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create deterministic worktree parent for %q: %w", path, err)
	}

	output, err := runGitContext(ctx, repoRoot, "worktree", "add", path, branch)
	if err != nil {
		return fmt.Errorf("add deterministic worktree %q for branch %q: %w%s", path, branch, err, gitOutputSuffix(output))
	}
	return nil
}

func (Commands) WorktreeRoot(ctx context.Context, inputPath string) (string, error) {
	output, err := runGitContext(ctx, inputPath, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("read Git worktree root: %w%s", err, gitOutputSuffix(output))
	}

	root := strings.TrimSpace(output)
	if root == "" {
		return "", errors.New("read Git worktree root: git returned an empty repository root")
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(inputPath, root)
	}
	canonicalRoot, err := pathutil.CanonicalAbs(root)
	if err != nil {
		return "", fmt.Errorf("normalize Git worktree root %q: %w", root, err)
	}
	return canonicalRoot, nil
}

func (Commands) CommonDir(ctx context.Context, dir string) (string, error) {
	output, err := runGitContext(ctx, dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("read Git common dir: %w%s", err, gitOutputSuffix(output))
	}

	commonDir := strings.TrimSpace(output)
	if commonDir == "" {
		return "", errors.New("read Git common dir: git returned an empty path")
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(dir, commonDir)
	}
	canonicalCommonDir, err := pathutil.CanonicalAbs(commonDir)
	if err != nil {
		return "", fmt.Errorf("normalize Git common dir %q: %w", commonDir, err)
	}
	return canonicalCommonDir, nil
}

func (Commands) CurrentBranch(ctx context.Context, dir string) (string, error) {
	output, err := runGitContext(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read current branch: %w%s", err, gitOutputSuffix(output))
	}

	branch := strings.TrimSpace(output)
	if branch == "" {
		return "", errors.New("read current branch: git returned an empty branch")
	}
	return branch, nil
}

func gitOutputSuffix(output string) string {
	output = strings.TrimSpace(output)
	if output == "" {
		return ""
	}
	return ": " + output
}

func gitExitCode(err error) int {
	var exitErr interface{ ExitCode() int }
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
