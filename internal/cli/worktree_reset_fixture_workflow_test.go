//go:build integration

package cli_test

import (
	"context"
	"maps"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

type resetFixtureGit struct {
	lockedPath  string
	obstruction error
	*memoryWorktreeRepo
	fetchError, cleanError, partialMigrationError error
	resolutions, applies                          []string
}

func (g *resetFixtureGit) Worktrees(ctx context.Context, dir string) ([]gitmeta.Worktree, error) {
	trees, err := g.memoryWorktreeRepo.Worktrees(ctx, dir)
	for i := range trees {
		trees[i].Locked = trees[i].Path == g.lockedPath
	}
	return trees, err
}

func (g *resetFixtureGit) CheckRepoRootIgnoredObstructions(context.Context, string, string) error {
	return g.obstruction
}

func (g *resetFixtureGit) FetchBranch(ctx context.Context, dir, branch string) error {
	g.resolutions = append(g.resolutions, branch)
	if g.fetchError != nil {
		return g.fetchError
	}
	return g.memoryWorktreeRepo.FetchBranch(ctx, dir, branch)
}

func (g *resetFixtureGit) ResetHard(ctx context.Context, dir, commit string) error {
	g.applies = append(g.applies, commit)
	return g.memoryWorktreeRepo.ResetHard(ctx, dir, commit)
}

func (g *resetFixtureGit) CleanFiles(ctx context.Context, dir string) error {
	if g.cleanError != nil {
		return g.cleanError
	}
	return g.memoryWorktreeRepo.CleanFiles(ctx, dir)
}

func (g *resetFixtureGit) CheckoutTaskBranchNoOverwriteIgnore(ctx context.Context, dir, branch string) error {
	if g.partialMigrationError != nil {
		return g.partialMigrationError
	}
	return g.CheckoutBranch(ctx, dir, branch)
}

func (g *resetFixtureGit) AddWorktree(ctx context.Context, dir, path, branch string) error {
	if g.partialMigrationError != nil {
		return g.partialMigrationError
	}
	return g.memoryWorktreeRepo.AddWorktree(ctx, dir, path, branch)
}

func (r *memoryWorktreeRepo) CheckoutTaskBranchNoOverwriteIgnore(ctx context.Context, dir, branch string) error {
	return r.CheckoutBranch(ctx, dir, branch)
}

func (r *memoryWorktreeRepo) CheckoutDefaultBranchNoOverwriteIgnore(ctx context.Context, dir, branch string) error {
	return r.CheckoutBranch(ctx, dir, branch)
}

func (r *memoryWorktreeRepo) CheckRepoRootIgnoredObstructions(context.Context, string, string) error {
	return nil
}

func (r *memoryWorktreeRepo) RemovePartialWorktree(context.Context, string, string) error {
	panic("unexpected partial directory removal")
}
func (r *memoryWorktreeRepo) RemoveOwnedWorktreeRegistration(context.Context, string, string) error {
	panic("unexpected stale registration removal")
}

func (r *memoryWorktreeRepo) ResetHard(_ context.Context, dir, commit string) error {
	w, err := r.checkout(dir)
	if err != nil {
		return err
	}
	// Hard reset replaces tracked content, but not unrelated untracked files.
	files, index := w.files, w.index
	if err := w.resetTo(w.branch, commit); err != nil {
		return err
	}
	for path, content := range files {
		_, tracked := index[path]
		_, replaced := w.index[path]
		if !tracked && !replaced {
			w.write(path, content)
		}
	}
	return nil
}

func (r *memoryWorktreeRepo) CleanFiles(_ context.Context, dir string) error {
	w, err := r.checkout(dir)
	if err != nil {
		return err
	}
	for path := range w.files {
		if _, tracked := w.index[path]; !tracked {
			w.remove(path)
		}
	}
	return nil
}

func (r *memoryWorktreeRepo) advanceOriginMain(message string) string {
	parent := r.originHeads["main"]
	id := memoryObjectID(parent + message)
	r.commits[id] = memoryCommit{parent: parent, message: message, files: maps.Clone(r.commits[parent].files)}
	r.originHeads["main"] = id
	return id
}
