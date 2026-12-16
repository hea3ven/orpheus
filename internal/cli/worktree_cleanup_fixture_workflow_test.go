//go:build integration

package cli_test

import (
	"context"
	"errors"
	"io/fs"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

func (f *taskWorkflowFixture) withWorktreeCleanup(repo *memoryWorktreeRepo) {
	f.options.Dependencies.CleanupGit = repo
	f.options.Dependencies.InspectWorktree = func(path string) error {
		if repo.worktrees[path] == nil {
			return fs.ErrNotExist
		}
		return nil
	}
	f.options.Dependencies.DoctorEffects.WorktreeExists = func(path string) bool { return repo.worktrees[path] != nil }
}

func (r *memoryWorktreeRepo) Worktrees(context.Context, string) ([]gitmeta.Worktree, error) {
	var result []gitmeta.Worktree
	for path, w := range r.worktrees {
		result = append(result, gitmeta.Worktree{Path: path, Branch: w.branch, Head: w.head})
	}
	return result, nil
}

func (r *memoryWorktreeRepo) RemoveWorktree(ctx context.Context, _, path string) error {
	dirty, err := r.HasWorkingTreeChanges(ctx, path)
	if err != nil {
		return err
	}
	if dirty {
		return errors.New("worktree contains modified or untracked files")
	}
	delete(r.worktrees, path)
	return nil
}
