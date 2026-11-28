//go:build integration

package cli_test

import (
	"context"
	"errors"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/publication"
)

func (f *taskWorkflowFixture) withCapturedDirectInput(options ...string) (string, *memoryWorktree, *memoryDirectGit) {
	f.setConfig("publication", map[string]any{"integration_flow": publication.IntegrationFlowDirectMerge})
	id, checkout, pr := f.withCapturedPRInput(options...)
	git := &memoryDirectGit{repo: pr.repo}
	f.options.Dependencies.DirectPublicationGit = git
	f.withWorktreeCleanup(pr.repo)
	return id, checkout, git
}

type memoryDirectGit struct {
	repo          *memoryWorktreeRepo
	pushError     error
	lostPushError error
	beforeSync    func(gitmeta.TaskBranchSyncOptions, string)
	beforePush    func(gitmeta.DirectIntegrationRequest, gitmeta.Revision)
	syncEdit      func(*memoryWorktree)
	conflictFile  string
}

func (g *memoryDirectGit) DescribePublicChanges(ctx context.Context, dir, from, to string) (string, error) {
	return (worktreeFixtureGit{repo: g.repo}).DiffStat(ctx, dir, from, to)
}

func (g *memoryDirectGit) ResumeDirectTaskCheckout(_ context.Context, dir, branch string) error {
	checkout, err := g.repo.checkout(dir)
	if err != nil {
		return err
	}
	return checkout.resetTo(branch, g.repo.refs["refs/heads/"+branch])
}

func (g *memoryDirectGit) BeginLocalTaskBranchSync(ctx context.Context, opts gitmeta.TaskBranchSyncOptions, destination string) (gitmeta.TaskBranchSyncResult, error) {
	if g.beforeSync != nil {
		g.beforeSync(opts, destination)
	}
	checkout, err := g.repo.checkout(opts.Worktree)
	if err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	if opts.RepoPath != g.repo.root || checkout.branch != opts.Branch || destination != g.repo.originHeads[opts.DefaultBranch] {
		return gitmeta.TaskBranchSyncResult{}, errors.New("unexpected fixture sync target")
	}
	base, err := checkout.MergeBase(ctx, checkout.dir, checkout.head, destination)
	if err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	if base != destination {
		return gitmeta.TaskBranchSyncResult{}, errors.New("fixture has no synchronized result for diverging public history")
	}
	if g.syncEdit != nil {
		g.syncEdit(checkout)
		return commitDirectSync(checkout)
	}
	if g.conflictFile != "" {
		return gitmeta.TaskBranchSyncResult{Status: gitmeta.TaskBranchSyncConflicted, Head: checkout.head, ConflictFiles: []string{g.conflictFile}}, nil
	}
	return gitmeta.TaskBranchSyncResult{Status: gitmeta.TaskBranchSyncAlreadyCurrent, Head: checkout.head}, nil
}

func (g *memoryDirectGit) CommitTaskBranchConflictResolution(_ context.Context, opts gitmeta.TaskBranchSyncOptions, files []string) (gitmeta.TaskBranchSyncResult, error) {
	checkout, err := g.repo.checkout(opts.Worktree)
	if err != nil {
		return gitmeta.TaskBranchSyncResult{}, err
	}
	if len(files) != 1 || files[0] != g.conflictFile || checkout.files[g.conflictFile] == "" {
		return gitmeta.TaskBranchSyncResult{}, errors.New("fixture conflict was not resolved")
	}
	g.conflictFile = ""
	return commitDirectSync(checkout)
}

func commitDirectSync(checkout *memoryWorktree) (gitmeta.TaskBranchSyncResult, error) {
	checkout.stageWorkingFiles()
	err := checkout.commitIndex("Merge default branch", "sync")
	return gitmeta.TaskBranchSyncResult{Status: gitmeta.TaskBranchSyncUpdated, Head: checkout.head}, err
}

func (g *memoryDirectGit) PrepareDirectIntegration(ctx context.Context, req gitmeta.DirectIntegrationRequest) (gitmeta.Revision, error) {
	checkpoints, err := g.InspectDirectIntegrationCheckpoints(ctx, req)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	if checkpoints.Source != req.Source || g.repo.originHeads[req.Destination] != req.DestinationCommit {
		return gitmeta.Revision{}, errors.New("fixture integration source or destination changed")
	}
	root := g.repo.worktrees[g.repo.root]
	base, err := root.MergeBase(ctx, root.dir, req.Source.Commit, req.DestinationCommit)
	if err != nil || base != req.DestinationCommit {
		return gitmeta.Revision{}, errors.New("fixture integration is not a fast-forward")
	}
	if err := root.resetTo(req.Destination, req.Source.Commit); err != nil {
		return gitmeta.Revision{}, err
	}
	return req.Source, nil
}

func (g *memoryDirectGit) PushDirectIntegration(ctx context.Context, req gitmeta.DirectIntegrationRequest, result gitmeta.Revision) (gitmeta.Revision, error) {
	if g.beforePush != nil {
		g.beforePush(req, result)
	}
	checkpoints, err := g.InspectDirectIntegrationCheckpoints(ctx, req)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	remote := g.repo.originHeads[req.Destination]
	if checkpoints.Destination != result || checkpoints.Source != req.Source || (remote != req.DestinationCommit && remote != result.Commit) {
		return gitmeta.Revision{}, errors.New("fixture integration checkpoint moved")
	}
	if g.pushError != nil {
		return gitmeta.Revision{}, g.pushError
	}
	g.repo.originHeads[req.Destination] = result.Commit
	return result, g.lostPushError
}

func (g *memoryDirectGit) InspectDirectIntegrationCheckpoints(ctx context.Context, req gitmeta.DirectIntegrationRequest) (gitmeta.DirectIntegrationCheckpoints, error) {
	root := g.repo.worktrees[g.repo.root]
	checkout, err := g.repo.checkout(req.Directory)
	if err != nil {
		return gitmeta.DirectIntegrationCheckpoints{}, err
	}
	for _, w := range []*memoryWorktree{root, checkout} {
		dirty, err := w.HasWorkingTreeChanges(ctx, w.dir)
		if err != nil || dirty {
			return gitmeta.DirectIntegrationCheckpoints{}, errors.New("fixture integration checkout is dirty")
		}
	}
	source := g.repo.refs["refs/heads/"+req.Branch]
	destination := g.repo.refs["refs/heads/"+req.Destination]
	sourceTree, err := root.CommitTree(ctx, root.dir, source)
	if err != nil {
		return gitmeta.DirectIntegrationCheckpoints{}, err
	}
	destinationTree, err := root.CommitTree(ctx, root.dir, destination)
	return gitmeta.DirectIntegrationCheckpoints{Source: gitmeta.Revision{Commit: source, Tree: sourceTree}, Destination: gitmeta.Revision{Commit: destination, Tree: destinationTree}}, err
}
