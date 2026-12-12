//go:build integration

package cli_test

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

type resetFixtureGit struct {
	worktreeFixtureGit
	fetchError, applyError, partialMigrationError error
	resolutions, applies                          []gitmeta.WorkflowResetRequest
}

func (g *resetFixtureGit) ResolveWorkflowReset(ctx context.Context, req gitmeta.WorkflowResetRequest) (gitmeta.Revision, error) {
	g.resolutions = append(g.resolutions, req)
	if g.fetchError != nil {
		return gitmeta.Revision{}, g.fetchError
	}
	return g.worktreeFixtureGit.ResolveWorkflowReset(ctx, req)
}

func (g *resetFixtureGit) ApplyWorkflowReset(ctx context.Context, req gitmeta.WorkflowResetRequest) error {
	g.applies = append(g.applies, req)
	if g.partialMigrationError != nil {
		targetDir := resetTargetDir(req)
		if req.Directory != targetDir {
			if err := g.applyPartialCrossModeReset(ctx, req, targetDir); err != nil {
				return err
			}
			return g.partialMigrationError
		}
	}
	if g.applyError == nil {
		return g.worktreeFixtureGit.ApplyWorkflowReset(ctx, req)
	}
	// Native reset reached the new HEAD but did not finish cleaning the checkout.
	checkout, err := g.repo.checkout(req.Directory)
	if err != nil {
		return err
	}
	checkout.head = req.Target.Commit
	checkout.refs["refs/heads/"+req.Branch] = req.Target.Commit
	return g.applyError
}

func (g *resetFixtureGit) applyPartialCrossModeReset(ctx context.Context, req gitmeta.WorkflowResetRequest, targetDir string) error {
	if err := g.retainResetRefs(ctx, req); err != nil {
		return err
	}
	if req.Directory != g.repo.root && targetDir == g.repo.root {
		// worktree -> repo-root interrupted after removing the reset worktree, before checking out in repo root.
		if err := g.checkRepoRootReadyForMigration(ctx, req.DefaultBranch); err != nil {
			return err
		}
		checkout, err := g.repo.checkout(req.Directory)
		if err != nil {
			return err
		}
		if err := checkout.resetTo(req.Branch, req.Target.Commit); err != nil {
			return err
		}
		delete(g.repo.worktrees, req.Directory)
		return nil
	}
	if req.Directory == g.repo.root && targetDir != g.repo.root {
		// repo-root -> worktree interrupted after switching repo root to default branch, before creating worktree.
		checkout, err := g.repo.checkout(g.repo.root)
		if err != nil {
			return err
		}
		if err := checkout.resetTo(req.Branch, req.Target.Commit); err != nil {
			return err
		}
		return g.repo.CheckoutBranch(ctx, g.repo.root, req.DefaultBranch)
	}
	return fmt.Errorf("unsupported partial cross-mode reset from %q to %q", req.Directory, targetDir)
}

func (r *memoryWorktreeRepo) advanceOriginMain(message string) string {
	parent := r.originHeads["main"]
	id := memoryObjectID(parent + message)
	r.commits[id] = memoryCommit{parent: parent, message: message, files: maps.Clone(r.commits[parent].files)}
	r.originHeads["main"] = id
	return id
}

func (g worktreeFixtureGit) InspectWorkflowReset(ctx context.Context, req gitmeta.WorkflowResetRequest) (string, error) {
	if err := g.checkResetTarget(req); err != nil {
		return "", err
	}
	if err := g.checkCrossModePreflight(ctx, req); err != nil {
		return "", err
	}
	checkout := g.repo.worktrees[req.Directory]
	// The reset warning needs a representative native status observation.
	// Use staged additions where present; porcelain parsing stays in Git tests.
	before := checkout.filesAt(checkout.head)
	var status strings.Builder
	for _, path := range slices.Sorted(maps.Keys(checkout.index)) {
		if _, existed := before[path]; !existed {
			fmt.Fprintf(&status, "A  %s\n", path)
		}
	}
	if status.Len() == 0 {
		return g.repo.shortStatus(ctx, req.Directory)
	}
	return status.String(), nil
}

func (g worktreeFixtureGit) ResolveWorkflowReset(ctx context.Context, req gitmeta.WorkflowResetRequest) (gitmeta.Revision, error) {
	if err := g.checkResetTarget(req); err != nil {
		return gitmeta.Revision{}, err
	}
	if err := g.checkCrossModePreflight(ctx, req); err != nil {
		return gitmeta.Revision{}, err
	}
	if err := g.repo.FetchDefaultBranch(ctx, req.RepoPath, req.DefaultBranch); err != nil {
		return gitmeta.Revision{}, err
	}
	commit := g.repo.refs["refs/remotes/origin/"+req.DefaultBranch]
	checkout := g.repo.worktrees[req.Directory]
	tree, err := checkout.CommitTree(ctx, req.Directory, commit)
	return gitmeta.Revision{Commit: commit, Tree: tree, RetainedRef: req.Ref}, err
}

func (g worktreeFixtureGit) ApplyWorkflowReset(ctx context.Context, req gitmeta.WorkflowResetRequest) error {
	targetDir := resetTargetDir(req)
	switch {
	case req.Directory == targetDir:
		if err := g.checkResetTarget(req); err != nil {
			return err
		}
		if err := g.retainResetRefs(ctx, req); err != nil {
			return err
		}
		return g.repo.worktrees[req.Directory].resetTo(req.Branch, req.Target.Commit)
	case req.Directory != g.repo.root && targetDir == g.repo.root:
		return g.applyWorktreeToRepoRoot(ctx, req)
	case req.Directory == g.repo.root && targetDir != g.repo.root:
		return g.applyRepoRootToWorktree(ctx, req, targetDir)
	default:
		return fmt.Errorf("unsupported cross-directory workflow reset from %q to %q", req.Directory, targetDir)
	}
}

func (g worktreeFixtureGit) applyWorktreeToRepoRoot(ctx context.Context, req gitmeta.WorkflowResetRequest) error {
	if old, exists := g.repo.worktrees[req.Directory]; exists {
		if err := g.checkResetTarget(req); err != nil {
			return err
		}
		if err := g.checkRepoRootReadyForMigration(ctx, req.DefaultBranch); err != nil {
			return err
		}
		if err := g.retainResetRefs(ctx, req); err != nil {
			return err
		}
		if err := old.resetTo(req.Branch, req.Target.Commit); err != nil {
			return err
		}
		delete(g.repo.worktrees, req.Directory)
		return g.repo.CheckoutBranch(ctx, g.repo.root, req.Branch)
	}
	if err := g.retainResetRefs(ctx, req); err != nil {
		return err
	}
	rootCheckout, err := g.repo.checkout(g.repo.root)
	if err != nil {
		return err
	}
	if rootCheckout.branch == req.Branch {
		return rootCheckout.resetTo(req.Branch, req.Target.Commit)
	}
	if err := g.checkRepoRootReadyForMigration(ctx, req.DefaultBranch); err != nil {
		return err
	}
	if g.repo.refs["refs/heads/"+req.Branch] != req.Target.Commit {
		return fmt.Errorf("reset task branch %q is at %s, expected %s", req.Branch, g.repo.refs["refs/heads/"+req.Branch], req.Target.Commit)
	}
	return g.repo.CheckoutBranch(ctx, g.repo.root, req.Branch)
}

func (g worktreeFixtureGit) applyRepoRootToWorktree(ctx context.Context, req gitmeta.WorkflowResetRequest, targetDir string) error {
	rootCheckout, err := g.repo.checkout(g.repo.root)
	if err != nil {
		return err
	}
	if rootCheckout.branch == req.Branch {
		if g.repo.worktrees[targetDir] != nil {
			return fmt.Errorf("deterministic worktree path %q already exists", targetDir)
		}
		if err := g.retainResetRefs(ctx, req); err != nil {
			return err
		}
		if err := rootCheckout.resetTo(req.Branch, req.Target.Commit); err != nil {
			return err
		}
		if err := g.repo.CheckoutBranch(ctx, g.repo.root, req.DefaultBranch); err != nil {
			return err
		}
		return g.repo.AddWorktree(ctx, g.repo.root, targetDir, req.Branch)
	}
	if wt, exists := g.repo.worktrees[targetDir]; exists {
		if wt.branch != req.Branch {
			return fmt.Errorf("worktree %q is on branch %q, expected %q", targetDir, wt.branch, req.Branch)
		}
		if err := g.retainResetRefs(ctx, req); err != nil {
			return err
		}
		return wt.resetTo(req.Branch, req.Target.Commit)
	}
	if err := g.retainResetRefs(ctx, req); err != nil {
		return err
	}
	if g.repo.refs["refs/heads/"+req.Branch] != req.Target.Commit {
		return fmt.Errorf("reset task branch %q is at %s, expected %s", req.Branch, g.repo.refs["refs/heads/"+req.Branch], req.Target.Commit)
	}
	return g.repo.AddWorktree(ctx, g.repo.root, targetDir, req.Branch)
}

func (g worktreeFixtureGit) retainResetRefs(ctx context.Context, req gitmeta.WorkflowResetRequest) error {
	g.repo.refs[req.Target.RetainedRef] = req.Target.Commit
	if err := g.VerifyRetainedRevision(ctx, g.repo.root, req.Target); err != nil {
		return err
	}
	for _, commit := range req.RetainCommits {
		g.repo.refs[req.Ref+"-history/"+commit] = commit
	}
	return nil
}

func (g worktreeFixtureGit) checkCrossModePreflight(ctx context.Context, req gitmeta.WorkflowResetRequest) error {
	targetDir := resetTargetDir(req)
	if req.Directory == targetDir {
		return nil
	}
	if req.Directory != g.repo.root && targetDir == g.repo.root {
		return g.checkRepoRootReadyForMigration(ctx, req.DefaultBranch)
	}
	if req.Directory == g.repo.root && targetDir != g.repo.root {
		if g.repo.worktrees[targetDir] != nil {
			return fmt.Errorf("deterministic worktree path %q already exists", targetDir)
		}
		return nil
	}
	return fmt.Errorf("unsupported cross-directory workflow reset from %q to %q", req.Directory, targetDir)
}

func (g worktreeFixtureGit) checkRepoRootReadyForMigration(ctx context.Context, defaultBranch string) error {
	dirty, err := g.repo.HasWorkingTreeChanges(ctx, g.repo.root)
	if err != nil {
		return err
	}
	if dirty {
		return fmt.Errorf("cannot use checkout for workflow reset migration to repository root: working tree has uncommitted changes")
	}
	rootCheckout, err := g.repo.checkout(g.repo.root)
	if err != nil {
		return err
	}
	if defaultBranch != "" && rootCheckout.branch != defaultBranch {
		return fmt.Errorf("repo root is on unrelated branch %q; expected default branch %q", rootCheckout.branch, defaultBranch)
	}
	return nil
}

func resetTargetDir(req gitmeta.WorkflowResetRequest) string {
	if strings.TrimSpace(req.TargetDirectory) == "" {
		return filepath.Clean(req.Directory)
	}
	return filepath.Clean(req.TargetDirectory)
}

func (g worktreeFixtureGit) checkResetTarget(req gitmeta.WorkflowResetRequest) error {
	checkout, err := g.repo.checkout(req.Directory)
	if err != nil {
		return err
	}
	if req.RepoPath != g.repo.root || req.Branch != checkout.branch {
		return fmt.Errorf("reset target does not match checkout %q", req.Directory)
	}
	return nil
}
