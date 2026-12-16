package tasktarget

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/state"
)

const taskWorktreeBranchPrefix = "orpheus/"

// TaskWorktreeOptions describes the deterministic Git context for one task run.
type TaskWorktreeOptions struct {
	RepoID        string
	RepoName      string
	RepoPath      string
	DefaultBranch string
	TaskID        string
	// Branch is the already-resolved task branch. An empty value preserves the
	// historical orpheus/<task-id> convention for direct package callers.
	Branch string
	Paths  state.Paths
}

// RepoRootOptions describes a repo-root/default-branch task run target.
type RepoRootOptions struct {
	Paths         state.Paths
	RepoID        string
	RepoName      string
	RepoPath      string
	DefaultBranch string
}

type Plan struct {
	RepoID        string
	RepoName      string
	RepoPath      string
	DefaultBranch string
	TaskID        string
	Branch        string
	WorktreePath  string
}

type repoRootPlan struct {
	RepoID        string
	RepoName      string
	RepoPath      string
	DefaultBranch string
}

func ExpectedTaskWorktree(opts TaskWorktreeOptions) (Plan, error) {
	repoID, err := cleanPathComponent("repo id", opts.RepoID)
	if err != nil {
		return Plan{}, err
	}
	taskID, err := cleanPathComponent("task id", opts.TaskID)
	if err != nil {
		return Plan{}, err
	}

	repoPath, err := CanonicalRepoPath(opts.RepoPath, opts.Paths.CanonicalPath)
	if err != nil {
		return Plan{}, err
	}

	defaultBranch := strings.TrimSpace(opts.DefaultBranch)
	if defaultBranch == "" {
		return Plan{}, fmt.Errorf("repo %q has no default branch; register it again or edit the repo registry before running tasks", repoID)
	}

	worktreePath, err := opts.Paths.DataPath(filepath.Join("repos", repoID, "worktrees", taskID))
	if err != nil {
		return Plan{}, fmt.Errorf("resolve deterministic task worktree path: %w", err)
	}

	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = taskWorktreeBranchPrefix + taskID
	}

	return Plan{
		RepoID:        repoID,
		RepoName:      strings.TrimSpace(opts.RepoName),
		RepoPath:      repoPath,
		DefaultBranch: defaultBranch,
		TaskID:        taskID,
		Branch:        branch,
		WorktreePath:  worktreePath,
	}, nil
}

func newRepoRootPlan(opts RepoRootOptions) (repoRootPlan, error) {
	repoID, err := cleanPathComponent("repo id", opts.RepoID)
	if err != nil {
		return repoRootPlan{}, err
	}

	repoPath, err := CanonicalRepoPath(opts.RepoPath, opts.Paths.CanonicalPath)
	if err != nil {
		return repoRootPlan{}, err
	}

	defaultBranch := strings.TrimSpace(opts.DefaultBranch)
	if defaultBranch == "" {
		return repoRootPlan{}, fmt.Errorf("repo %q has no default branch; register it again or edit the repo registry before running tasks", repoID)
	}

	return repoRootPlan{
		RepoID:        repoID,
		RepoName:      strings.TrimSpace(opts.RepoName),
		RepoPath:      repoPath,
		DefaultBranch: defaultBranch,
	}, nil
}

func CanonicalRepoPath(repoPath string, canonicalPath func(string) (string, error)) (string, error) {
	repoPath = strings.TrimSpace(repoPath)
	if repoPath == "" {
		return "", errors.New("registered repo path is required")
	}
	if !filepath.IsAbs(repoPath) {
		return "", fmt.Errorf("registered repo path must be absolute, got %q", repoPath)
	}
	canonicalRepoPath, err := canonicalPath(repoPath)
	if err != nil {
		return "", fmt.Errorf("normalize registered repo path %q: %w", repoPath, err)
	}
	return canonicalRepoPath, nil
}

func cleanPathComponent(label string, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("%s is required", label)
	}
	if value == "." || value == ".." || strings.ContainsAny(value, `/\\`) || filepath.VolumeName(value) != "" {
		return "", fmt.Errorf("%s %q cannot be used in deterministic task worktree path", label, value)
	}
	return value, nil
}

func CheckPath(commands interface {
	PathMode(string) (fs.FileMode, error)
}, path string) (bool, error) {
	mode, err := commands.PathMode(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("inspect deterministic worktree path %q: %w", path, err)
	}
	if mode&os.ModeSymlink != 0 {
		return false, fmt.Errorf("deterministic worktree path %q exists as a symlink; refusing to use ambiguous path", path)
	}
	if !mode.IsDir() {
		return false, fmt.Errorf("deterministic worktree path %q exists but is not a directory", path)
	}
	return true, nil
}

func CheckWorktree(ctx context.Context, commands IdentityGit, path, expectedBranch, expectedCommonDir string) error {
	root, err := commands.WorktreeRoot(ctx, path)
	if err != nil {
		return fmt.Errorf("deterministic worktree path %q exists but is not a Git worktree: %w", path, err)
	}
	if root != filepath.Clean(path) {
		return fmt.Errorf("deterministic worktree path %q resolves to Git root %q; expected the path itself to be a task worktree root", path, root)
	}

	branch, err := commands.CurrentBranch(ctx, path)
	if err != nil {
		return fmt.Errorf("deterministic worktree path %q is not on expected branch %q: %w", path, expectedBranch, err)
	}
	if branch != expectedBranch {
		return fmt.Errorf("deterministic worktree path %q is on branch %q; expected %q", path, branch, expectedBranch)
	}

	commonDir, err := commands.CommonDir(ctx, path)
	if err != nil {
		return fmt.Errorf("inspect deterministic worktree path %q common Git dir: %w", path, err)
	}
	if commonDir != expectedCommonDir {
		return fmt.Errorf("deterministic worktree path %q points at Git common dir %q; expected %q", path, commonDir, expectedCommonDir)
	}
	return nil
}

func CheckOrigin(ctx context.Context, commands interface {
	RemoteURL(context.Context, string, string) (string, error)
}, repoRoot, purpose string) error {
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		purpose = "task runs"
	}

	url, err := commands.RemoteURL(ctx, repoRoot, "origin")
	if err != nil {
		return fmt.Errorf("registered repository requires an origin remote for %s: %w", purpose, err)
	}
	if url == "" {
		return fmt.Errorf("registered repository requires an origin remote for %s", purpose)
	}
	return nil
}

func FetchDefaultBranchRef(ctx context.Context, commands interface {
	FetchBranch(context.Context, string, string) error
	VerifyRef(context.Context, string, string) error
}, repoRoot, defaultBranch string) (string, error) {
	if err := commands.FetchBranch(ctx, repoRoot, defaultBranch); err != nil {
		return "", err
	}

	remoteRef := "refs/remotes/origin/" + defaultBranch
	if err := commands.VerifyRef(ctx, repoRoot, remoteRef); err != nil {
		return "", err
	}
	return remoteRef, nil
}

type IdentityGit interface {
	WorktreeRoot(context.Context, string) (string, error)
	CurrentBranch(context.Context, string) (string, error)
	CommonDir(context.Context, string) (string, error)
}

// Disk implements ordinary path effects separately from Git administration.
type Disk struct{}

func (Disk) CanonicalPath(path string) (string, error) { return pathutil.CanonicalAbs(path) }
func (Disk) PathMode(path string) (fs.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return info.Mode(), nil
}

func (Disk) RemoveAll(path string) error                { return os.RemoveAll(path) }
func (Disk) ReadDir(path string) ([]fs.DirEntry, error) { return os.ReadDir(path) }
