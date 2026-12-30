//go:build workflow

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
	git := &memoryDirectGit{memoryWorktreeRepo: pr.repo}
	f.options.Dependencies.DirectPublicationGit = git
	f.withWorktreeCleanup(pr.repo)
	return id, checkout, git
}

type memoryDirectGit struct {
	*memoryWorktreeRepo
	fetchError, mergeError                       error
	pushError, lostPushError, ambiguousPushError error
	pushCalls                                    int
	beforeSync                                   func(dir, branch string)
	beforePush                                   func(dir, branch, commit string)
	syncEdit                                     func(*memoryWorktree)
	conflictFile                                 string
	unresolvedConflicts                          []string
	mergedAncestors                              map[string]string
}

func (g *memoryDirectGit) FetchBranch(ctx context.Context, dir, branch string) error {
	if g.beforeSync != nil {
		g.beforeSync(dir, branch)
	}
	if g.fetchError != nil {
		return g.fetchError
	}
	return g.memoryWorktreeRepo.FetchBranch(ctx, dir, branch)
}

func (g *memoryDirectGit) Contains(ctx context.Context, dir, tip, ancestor string) (bool, error) {
	if tip == "HEAD" {
		if g.syncEdit != nil || g.conflictFile != "" {
			return false, nil
		}
		tip = g.worktrees[dir].head
		ancestor = g.refs[ancestor]
	}
	if merged, ok := g.mergedAncestors[tip]; ok && merged == ancestor {
		return true, nil
	}
	return g.memoryWorktreeRepo.Contains(ctx, dir, tip, ancestor)
}

func (g *memoryDirectGit) CheckMerge(context.Context, string, string) error {
	panic("unexpected conflicts-only probe")
}

func (g *memoryDirectGit) Merge(_ context.Context, dir, defaultBranch string, _ gitmeta.CheckoutIdentity) (string, error) {
	if g.mergeError != nil {
		return "", g.mergeError
	}
	if g.conflictFile != "" {
		return "", gitmeta.ErrMergeConflict
	}
	if g.syncEdit == nil {
		return "", errors.New("fixture has no synchronized result for diverging public history")
	}
	w := g.worktrees[dir]
	g.syncEdit(w)
	g.syncEdit = nil
	err := commitDirectSync(w)
	if err == nil && g.originHeads[defaultBranch] != "" {
		if g.mergedAncestors == nil {
			g.mergedAncestors = map[string]string{}
		}
		g.mergedAncestors[w.head] = g.originHeads[defaultBranch]
	}
	return w.head, err
}

func (g *memoryDirectGit) UnmergedFiles(context.Context, string) ([]string, error) {
	return []string{g.conflictFile}, nil
}

func (g *memoryDirectGit) CommitResolution(_ context.Context, dir, _ string, files []string) (string, []string, error) {
	if len(g.unresolvedConflicts) > 0 {
		return "", append([]string(nil), g.unresolvedConflicts...), nil
	}
	w := g.worktrees[dir]
	if len(files) != 1 || files[0] != g.conflictFile || w.files[g.conflictFile] == "" {
		return "", nil, errors.New("fixture conflict was not resolved")
	}
	g.conflictFile = ""
	err := commitDirectSync(w)
	return w.head, nil, err
}

func commitDirectSync(w *memoryWorktree) error {
	w.stageWorkingFiles()
	return w.commitIndex("Merge default branch", "sync")
}

func (g *memoryDirectGit) FetchDestination(ctx context.Context, dir, branch string) (string, error) {
	return g.ObserveRemoteBranch(ctx, dir, branch)
}

func (g *memoryDirectGit) CheckoutTrackingBranch(ctx context.Context, dir, branch string) error {
	return g.CheckoutBranch(ctx, dir, branch)
}

func (g *memoryDirectGit) FastForward(ctx context.Context, dir, _, commit string) error {
	w := g.worktrees[dir]
	ok, err := g.Contains(ctx, dir, commit, w.head)
	if err != nil || !ok {
		return errors.New("fixture integration is not a fast-forward")
	}
	return w.resetTo(w.branch, commit)
}

func (g *memoryDirectGit) PushExactCommit(ctx context.Context, dir, branch, commit string) (string, error) {
	g.pushCalls++
	if g.beforePush != nil {
		g.beforePush(dir, branch, commit)
	}
	if g.pushError != nil {
		return g.originHeads[branch], g.pushError
	}
	if g.ambiguousPushError != nil {
		g.originHeads[branch] = commit
		remote, err := g.ObserveRemoteBranch(ctx, dir, branch)
		return remote, errors.Join(g.ambiguousPushError, err)
	}
	g.originHeads[branch] = commit
	return g.ObserveRemoteBranch(ctx, dir, branch)
}

func (g *memoryDirectGit) ObserveRemoteBranch(ctx context.Context, dir, branch string) (string, error) {
	if g.lostPushError != nil && g.originHeads[branch] == g.refs["refs/heads/"+branch] {
		return "", g.lostPushError
	}
	return g.memoryWorktreeRepo.ObserveRemoteBranch(ctx, dir, branch)
}
