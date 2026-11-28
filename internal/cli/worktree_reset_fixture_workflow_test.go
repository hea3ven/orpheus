//go:build integration

package cli_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

type resetFixtureGit struct {
	worktreeFixtureGit
	fetchError, applyError error
	resolutions, applies   []gitmeta.WorkflowResetRequest
	beforeApply            func(gitmeta.WorkflowResetRequest)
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
	if g.beforeApply != nil {
		g.beforeApply(req)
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
	if err := g.repo.FetchDefaultBranch(ctx, req.RepoPath, req.DefaultBranch); err != nil {
		return gitmeta.Revision{}, err
	}
	commit := g.repo.refs["refs/remotes/origin/"+req.DefaultBranch]
	checkout := g.repo.worktrees[req.Directory]
	tree, err := checkout.CommitTree(ctx, req.Directory, commit)
	return gitmeta.Revision{Commit: commit, Tree: tree, RetainedRef: req.Ref}, err
}

func (g worktreeFixtureGit) ApplyWorkflowReset(ctx context.Context, req gitmeta.WorkflowResetRequest) error {
	if err := g.checkResetTarget(req); err != nil {
		return err
	}
	checkout := g.repo.worktrees[req.Directory]
	checkout.refs[req.Target.RetainedRef] = req.Target.Commit
	if err := g.VerifyRetainedRevision(ctx, req.Directory, req.Target); err != nil {
		return err
	}
	for _, commit := range req.RetainCommits {
		checkout.refs[req.Ref+"-history/"+commit] = commit
	}
	return checkout.resetTo(req.Branch, req.Target.Commit)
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
