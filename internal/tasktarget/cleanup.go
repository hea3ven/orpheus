package tasktarget

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

// ClosedTaskWorktreeOutcome classifies a safe closed-task worktree inspection
// or removal attempt.
type ClosedTaskWorktreeOutcome string

const (
	ClosedTaskWorktreeEligible ClosedTaskWorktreeOutcome = "eligible"
	ClosedTaskWorktreeAbsent   ClosedTaskWorktreeOutcome = "already_absent"
	ClosedTaskWorktreeUnsafe   ClosedTaskWorktreeOutcome = "unsafe"
	ClosedTaskWorktreeRemoved  ClosedTaskWorktreeOutcome = "removed"
	ClosedTaskWorktreeFailed   ClosedTaskWorktreeOutcome = "failed"
)

// ClosedTaskWorktreeInspection reports identity and lock safety only.
// Git decides whether contents prevent removal when removal is attempted.
type ClosedTaskWorktreeInspection struct {
	Outcome  ClosedTaskWorktreeOutcome
	Worktree string
	Reason   string
}

// ClosedTaskWorktreeRemoval reports one non-forced worktree removal attempt.
type ClosedTaskWorktreeRemoval struct {
	Outcome  ClosedTaskWorktreeOutcome
	Worktree string
	Reason   string
}

// InspectClosedTaskWorktree validates a deterministic worktree before a
// closed-task cleanup attempt. It never removes a path.
func InspectClosedTaskWorktree(ctx context.Context, git InspectionGit, opts TaskWorktreeOptions) ClosedTaskWorktreeInspection {
	if ctx == nil {
		ctx = context.Background()
	}
	plan, err := ExpectedTaskWorktree(opts)
	if err != nil {
		return closedTaskWorktreeUnsafe("resolve deterministic worktree", "", err)
	}

	repoRoot, err := git.WorktreeRoot(ctx, plan.RepoPath)
	if err != nil {
		return closedTaskWorktreeUnsafe("inspect registered repository root", plan.WorktreePath, err)
	}
	if repoRoot != plan.RepoPath {
		return closedTaskWorktreeUnsafe(
			"verify registered repository root",
			plan.WorktreePath,
			fmt.Errorf("registered path %q resolves to Git root %q", plan.RepoPath, repoRoot),
		)
	}
	expectedCommonDir, err := git.CommonDir(ctx, repoRoot)
	if err != nil {
		return closedTaskWorktreeUnsafe("inspect registered repository ownership", plan.WorktreePath, err)
	}

	exists, err := CheckPath(git, plan.WorktreePath)
	if err != nil {
		return closedTaskWorktreeUnsafe("inspect deterministic worktree path", plan.WorktreePath, err)
	}
	if !exists {
		return absentClosedTaskWorktreeInspection(ctx, git, repoRoot, plan.WorktreePath)
	}
	if err := CheckWorktree(ctx, git, plan.WorktreePath, plan.Branch, expectedCommonDir); err != nil {
		return closedTaskWorktreeUnsafe("verify deterministic worktree identity", plan.WorktreePath, err)
	}
	locked, lockReason, err := WorktreeLock(ctx, git, repoRoot, plan.WorktreePath)
	if err != nil {
		return closedTaskWorktreeUnsafe("inspect deterministic worktree lock", plan.WorktreePath, err)
	}
	if locked {
		reason := "Git marks the deterministic worktree as locked"
		if lockReason != "" {
			reason += ": " + lockReason
		}
		return ClosedTaskWorktreeInspection{Outcome: ClosedTaskWorktreeUnsafe, Worktree: plan.WorktreePath, Reason: reason}
	}

	return ClosedTaskWorktreeInspection{Outcome: ClosedTaskWorktreeEligible, Worktree: plan.WorktreePath}
}

// RemoveClosedTaskWorktree asks Git to remove an eligible worktree without
// force. It rechecks identity and lock safety, leaving content protection to Git.
func RemoveClosedTaskWorktree(ctx context.Context, git CleanupGit, opts TaskWorktreeOptions) ClosedTaskWorktreeRemoval {
	if ctx == nil {
		ctx = context.Background()
	}
	inspection := InspectClosedTaskWorktree(ctx, git, opts)
	removal := ClosedTaskWorktreeRemoval(inspection)
	if inspection.Outcome != ClosedTaskWorktreeEligible {
		return removal
	}

	err := git.RemoveWorktree(ctx, inspection.Worktree, inspection.Worktree)
	if err == nil {
		removal.Outcome = ClosedTaskWorktreeRemoved
		return removal
	}
	removal.Outcome = ClosedTaskWorktreeFailed
	removal.Reason = fmt.Sprintf("remove deterministic worktree without force: %v", err)
	return removal
}

func absentClosedTaskWorktreeInspection(ctx context.Context, git WorktreeLister, repoRoot string, worktreePath string) ClosedTaskWorktreeInspection {
	registered, _, _, err := Registration(ctx, git, repoRoot, worktreePath)
	if err != nil {
		return closedTaskWorktreeUnsafe("inspect deterministic worktree registration", worktreePath, err)
	}
	if registered {
		return ClosedTaskWorktreeInspection{
			Outcome:  ClosedTaskWorktreeFailed,
			Worktree: worktreePath,
			Reason:   "Git still registers the absent deterministic worktree after incomplete removal; inspect and repair the Git worktree registration manually",
		}
	}
	return ClosedTaskWorktreeInspection{Outcome: ClosedTaskWorktreeAbsent, Worktree: worktreePath}
}

func WorktreeLock(ctx context.Context, git WorktreeLister, repoRoot string, worktreePath string) (bool, string, error) {
	registered, locked, reason, err := Registration(ctx, git, repoRoot, worktreePath)
	if err != nil {
		return false, "", err
	}
	if !registered {
		return false, "", fmt.Errorf("deterministic worktree %q is not registered", worktreePath)
	}
	return locked, reason, nil
}

type WorktreeLister interface {
	Worktrees(context.Context, string) ([]gitmeta.Worktree, error)
}

type InspectionGit interface {
	IdentityGit
	WorktreeLister
	PathMode(string) (fs.FileMode, error)
}

type CleanupGit interface {
	InspectionGit
	RemoveWorktree(context.Context, string, string) error
}

func Registration(ctx context.Context, git WorktreeLister, repoRoot, path string) (bool, bool, string, error) {
	trees, err := git.Worktrees(ctx, repoRoot)
	for _, tree := range trees {
		if tree.Path == filepath.Clean(path) {
			return true, tree.Locked, tree.LockReason, nil
		}
	}
	return false, false, "", err
}

func closedTaskWorktreeUnsafe(operation string, worktree string, err error) ClosedTaskWorktreeInspection {
	return ClosedTaskWorktreeInspection{
		Outcome:  ClosedTaskWorktreeUnsafe,
		Worktree: worktree,
		Reason:   fmt.Sprintf("%s: %v", operation, err),
	}
}
