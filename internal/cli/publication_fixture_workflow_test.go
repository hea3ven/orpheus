//go:build integration

package cli_test

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/pullrequest"
)

// withPRDelivery adds native effects for the PR path on the same repository
// that produced and reviewed the task revision. It does not grant consent.
func (f *taskWorkflowFixture) withPRDelivery(repo *memoryWorktreeRepo) *memoryHostedPR {
	f.t.Helper()
	git := worktreePublicationGit{reviewPublicationPreview: publicationPreviewFor(repo)}
	provider := &memoryHostedPR{repo: repo}
	f.options.Dependencies.FinalizationGit = git
	f.options.Dependencies.PRProvider = provider
	return provider
}

type worktreePublicationGit struct{ reviewPublicationPreview }

func (g worktreePublicationGit) publicationAt(dir string) (gitmeta.PublicationOperations, error) {
	repo := g.worktree.repo
	checkout, err := repo.checkout(dir)
	if err != nil {
		return gitmeta.PublicationOperations{}, err
	}
	return gitmeta.NewPublicationOperations(memoryPublicationCommands{memoryWorktree: checkout, repo: repo}), nil
}

func (g worktreePublicationGit) RetainPublicationInput(ctx context.Context, req gitmeta.PublicCommitRequest) error {
	ops, err := g.publicationAt(req.Directory)
	if err != nil {
		return err
	}
	return ops.RetainPublicationInput(ctx, req)
}

func (g worktreePublicationGit) PackagePublicCommit(ctx context.Context, req gitmeta.PublicCommitRequest) (gitmeta.Revision, error) {
	ops, err := g.publicationAt(req.Directory)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	return ops.PackagePublicCommit(ctx, req)
}

func (g worktreePublicationGit) InspectPublicationCheckout(ctx context.Context, dir, branch string) (gitmeta.Revision, error) {
	ops, err := g.publicationAt(dir)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	return ops.InspectPublicationCheckout(ctx, dir, branch)
}

func (g worktreePublicationGit) PushPublicCommit(ctx context.Context, req gitmeta.PublicCommitRequest, revision gitmeta.Revision) error {
	ops, err := g.publicationAt(req.Directory)
	if err != nil {
		return err
	}
	return ops.PushPublicCommit(ctx, req, revision)
}

func (g worktreePublicationGit) ObservePublicHead(_ context.Context, dir, branch string) (string, error) {
	if _, err := g.worktree.repo.checkout(dir); err != nil {
		return "", err
	}
	return g.worktree.repo.originHeads[branch], nil
}

func (g worktreePublicationGit) PublishedRevision(ctx context.Context, dir, branch string) (gitmeta.Revision, error) {
	head, err := g.ObservePublicHead(ctx, dir, branch)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	checkout, err := g.worktree.repo.checkout(dir)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	tree, err := checkout.CommitTree(ctx, dir, head)
	return gitmeta.Revision{Commit: head, Tree: tree}, err
}

func (g worktreePublicationGit) ReleasePrivatePublicationRefs(_ context.Context, dir string, namespaces []string) error {
	checkout, err := g.worktree.repo.checkout(dir)
	if err != nil {
		return err
	}
	for ref := range checkout.refs {
		for _, namespace := range namespaces {
			if strings.HasPrefix(ref, namespace) {
				delete(checkout.refs, ref)
			}
		}
	}
	return nil
}

// memoryPublicationCommands supplies Git effects, not the decision to rewrite,
// the result to publish, or evidence that the PR was delivered.
type memoryPublicationCommands struct {
	*memoryWorktree
	repo *memoryWorktreeRepo
}

func (g memoryPublicationCommands) ResetSoft(_ context.Context, dir, commit string) error {
	if dir != g.dir {
		return fmt.Errorf("unknown fixture checkout %q", dir)
	}
	if _, ok := g.commits[commit]; !ok {
		return fmt.Errorf("unknown fixture commit %q", commit)
	}
	g.head = commit
	g.refs["refs/heads/"+g.branch] = commit
	return nil
}

func (g memoryPublicationCommands) CommitPublicationIndex(_ context.Context, dir, message string) error {
	if dir != g.dir {
		return fmt.Errorf("unknown fixture checkout %q", dir)
	}
	return g.commitIndex(message, "publication")
}

func (g memoryPublicationCommands) ReadPublicHead(_ context.Context, dir, branch string) (string, error) {
	if dir != g.dir {
		return "", fmt.Errorf("unknown fixture checkout %q", dir)
	}
	return g.repo.originHeads[branch], nil
}

func (g memoryPublicationCommands) PushNewPublicBranch(_ context.Context, dir, branch, commit string) error {
	if dir != g.dir || g.repo.originHeads[branch] != "" {
		return errors.New("push requires the fixture checkout and an absent remote branch")
	}
	if _, ok := g.commits[commit]; !ok {
		return fmt.Errorf("unknown fixture commit %q", commit)
	}
	g.repo.originHeads[branch] = commit
	return nil
}

func (g memoryPublicationCommands) TrackPublicBranch(_ context.Context, dir, branch, commit string) error {
	if dir != g.dir || commit == "" || g.repo.originHeads[branch] != commit {
		return errors.New("tracking requires the observed remote commit")
	}
	g.refs["refs/remotes/origin/"+branch] = commit
	return nil
}

// memoryHostedPR is stateful at the Provider boundary: the native gh adapter
// owns flags and JSON, and the workflow independently reads branch and PR facts.
type memoryHostedPR struct {
	repo        *memoryWorktreeRepo
	request     *pullrequest.CreateRequest
	state       pullrequest.State
	statusReads int
}

const fixturePRURL = "https://github.test/org/alpha/pull/42"

func (p *memoryHostedPR) FindByBranch(_ context.Context, req pullrequest.FindByBranchRequest) (pullrequest.PullRequest, bool, error) {
	if req.RepositoryPath != p.repo.root {
		return pullrequest.PullRequest{}, false, errors.New("unknown PR repository")
	}
	if p.request != nil && p.request.HeadBranch == req.HeadBranch {
		return pullrequest.PullRequest{URL: fixturePRURL}, true, nil
	}
	return pullrequest.PullRequest{}, false, nil
}

func (p *memoryHostedPR) Create(_ context.Context, req pullrequest.CreateRequest) (pullrequest.PullRequest, error) {
	if p.request != nil || req.RepositoryPath != p.repo.root || p.repo.originHeads[req.HeadBranch] == "" || p.repo.originHeads[req.BaseBranch] == "" {
		return pullrequest.PullRequest{}, errors.New("PR requires published head and base and no existing PR")
	}
	p.request = &req
	p.state = pullrequest.StateOpen
	return pullrequest.PullRequest{URL: fixturePRURL}, nil
}

func (p *memoryHostedPR) StatusByURL(_ context.Context, req pullrequest.StatusByURLRequest) (pullrequest.PullRequestStatus, error) {
	if p.request == nil || req.URL != fixturePRURL {
		return pullrequest.PullRequestStatus{}, errors.New("unknown PR URL")
	}
	p.statusReads++
	return pullrequest.PullRequestStatus{
		URL: fixturePRURL, State: p.state, HeadBranch: p.request.HeadBranch, BaseBranch: p.request.BaseBranch,
		HeadCommit: p.repo.originHeads[p.request.HeadBranch], Title: p.request.Title, Body: p.request.Body,
	}, nil
}

func (p *memoryHostedPR) Update(_ context.Context, req pullrequest.UpdateRequest) error {
	if p.request == nil || req.URL != fixturePRURL || req.RepositoryPath != p.repo.root {
		return errors.New("unknown PR to update")
	}
	p.request.Title, p.request.Body = req.Title, req.Body
	return nil
}
