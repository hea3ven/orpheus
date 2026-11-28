//go:build integration

package cli_test

import (
	"context"
	"path/filepath"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

type memoryWorktreeCleanup struct{ repo *memoryWorktreeRepo }

func (f *taskWorkflowFixture) withWorktreeCleanup(repo *memoryWorktreeRepo) {
	f.options.Dependencies.CleanupGit = memoryWorktreeCleanup{repo: repo}
}

func (g memoryWorktreeCleanup) InspectClosedTaskWorktree(_ context.Context, opts gitmeta.ClosedTaskWorktreeOptions) gitmeta.ClosedTaskWorktreeInspection {
	dir, err := opts.Paths.DataPath(filepath.Join("repos", opts.RepoID, "worktrees", opts.TaskID))
	if err != nil {
		return gitmeta.ClosedTaskWorktreeInspection{Outcome: gitmeta.ClosedTaskWorktreeUnsafe, Reason: err.Error()}
	}
	checkout := g.repo.worktrees[dir]
	switch {
	case checkout == nil:
		return gitmeta.ClosedTaskWorktreeInspection{Outcome: gitmeta.ClosedTaskWorktreeAbsent, Worktree: dir, Reason: "worktree is absent"}
	case checkout.branch != opts.Branch:
		return gitmeta.ClosedTaskWorktreeInspection{Outcome: gitmeta.ClosedTaskWorktreeUnsafe, Worktree: dir, Reason: "unexpected checkout branch"}
	default:
		return gitmeta.ClosedTaskWorktreeInspection{Outcome: gitmeta.ClosedTaskWorktreeEligible, Worktree: dir}
	}
}

func (g memoryWorktreeCleanup) RemoveClosedTaskWorktree(ctx context.Context, opts gitmeta.ClosedTaskWorktreeOptions) gitmeta.ClosedTaskWorktreeRemoval {
	inspection := g.InspectClosedTaskWorktree(ctx, opts)
	if inspection.Outcome != gitmeta.ClosedTaskWorktreeEligible {
		return gitmeta.ClosedTaskWorktreeRemoval(inspection)
	}
	checkout := g.repo.worktrees[inspection.Worktree]
	dirty, _ := checkout.HasWorkingTreeChanges(ctx, inspection.Worktree)
	if dirty {
		return gitmeta.ClosedTaskWorktreeRemoval{Outcome: gitmeta.ClosedTaskWorktreeFailed, Worktree: inspection.Worktree, Reason: "worktree contains modified or untracked files"}
	}
	delete(g.repo.worktrees, inspection.Worktree)
	return gitmeta.ClosedTaskWorktreeRemoval{Outcome: gitmeta.ClosedTaskWorktreeRemoved, Worktree: inspection.Worktree}
}
