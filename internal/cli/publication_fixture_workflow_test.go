//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/stretchr/testify/require"
)

func (f *taskWorkflowFixture) withCapturedPRInput(options ...string) (string, *memoryWorktree, *memoryHostedPR) {
	f.t.Helper()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	f.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("filters.conf", "alpha\n") })
	completion := aCompletion()
	completion.PublicationCommitSubject = completion.CommitSubject
	completion.PublicationCommitBody = "Describe the cumulative public change."
	f.agent.outcomes[0].completion = &completion
	checkout := f.captureImplementationBeforeReview(taskID, repo, options...)
	return taskID, checkout, f.withPRDelivery(repo)
}

func (f *taskWorkflowFixture) withDeliveredPR(options ...string) (string, *memoryWorktree, *memoryHostedPR) {
	f.t.Helper()
	taskID, checkout, pr := f.withCapturedPRInput(options...)
	f.run("a\n", "task", "run", taskID)
	_, item := f.loadFinalTask(taskID)
	require.Equal(f.t, fixturePRURL, item.OrpheusMetadata().PRURL)
	return taskID, checkout, pr
}

// withPRDelivery adds boundary effects for the PR path on the same repository
// that produced and reviewed the task revision.
func (f *taskWorkflowFixture) withPRDelivery(repo *memoryWorktreeRepo) *memoryHostedPR {
	f.t.Helper()
	git := publicationPreviewFor(repo)
	provider := &memoryHostedPR{repo: repo}
	f.options.Dependencies.FinalizationGit = git
	f.options.Dependencies.PRProvider = provider
	return provider
}

type worktreePublicationGit struct {
	*memoryWorktreeRepo
	beforePackage        func()
	beforePush           func()
	afterPush            func(branch, commit string)
	beforeRelease        func()
	beforeReset          func()
	hook                 func(*memoryWorktree) error
	worktreeRootOverride string
	observeError         error
	observeRemoteFunc    func(branch string) error
	trackError           error
	diffError            error
	diffCalls            int
	losePush             bool
	releaseError         error
}

func (g *worktreePublicationGit) WorktreeRoot(ctx context.Context, dir string) (string, error) {
	if g.worktreeRootOverride != "" {
		return g.worktreeRootOverride, nil
	}
	return g.memoryWorktreeRepo.WorktreeRoot(ctx, dir)
}

func (g *worktreePublicationGit) PublicationDiff(ctx context.Context, dir, from, to string) (string, error) {
	g.diffCalls++
	if g.diffError != nil {
		return "", g.diffError
	}
	return g.memoryWorktreeRepo.PublicationDiff(ctx, dir, from, to)
}

func (g *worktreePublicationGit) ResetHard(ctx context.Context, dir, commit string) error {
	if g.beforeReset != nil {
		g.beforeReset()
	}
	return g.memoryWorktreeRepo.ResetHard(ctx, dir, commit)
}

func (g *worktreePublicationGit) ResetSoft(_ context.Context, dir string, _ gitmeta.CheckoutIdentity, commit string) error {
	if g.beforePackage != nil {
		g.beforePackage()
	}
	w, err := g.checkout(dir)
	if err != nil {
		return err
	}
	if _, ok := g.commits[commit]; !ok {
		return fmt.Errorf("unknown fixture commit %q", commit)
	}
	w.head = commit
	g.refs["refs/heads/"+w.branch] = commit
	return nil
}

func (g *worktreePublicationGit) CommitPublicationIndex(ctx context.Context, dir, _, message string) (gitmeta.CheckoutIdentity, error) {
	w, err := g.checkout(dir)
	if err != nil {
		return gitmeta.CheckoutIdentity{}, err
	}
	if g.hook != nil {
		if err := g.hook(w); err != nil {
			return gitmeta.CheckoutIdentity{}, err
		}
	}
	if err := w.commitIndex(message, "publication"); err != nil {
		return gitmeta.CheckoutIdentity{}, err
	}
	return w.CheckoutIdentity(ctx, dir)
}

func (g *worktreePublicationGit) ObservePublicHead(_ context.Context, dir, branch string) (string, error) {
	if g.observeError != nil {
		return "", g.observeError
	}
	_, err := g.checkout(dir)
	return g.originHeads[branch], err
}

func (g *worktreePublicationGit) PushNewPublicBranch(_ context.Context, dir, branch, commit string) error {
	if g.beforePush != nil {
		g.beforePush()
	}
	if g.worktrees[dir] == nil || g.originHeads[branch] != "" {
		return errors.New("push requires the fixture checkout and an absent remote branch")
	}
	if _, ok := g.commits[commit]; !ok {
		return fmt.Errorf("unknown fixture commit %q", commit)
	}
	g.originHeads[branch] = commit
	if g.losePush {
		g.observeError = errors.New("lost push observation")
		return g.observeError
	}
	if g.afterPush != nil {
		g.afterPush(branch, commit)
	}
	return nil
}

func (g *worktreePublicationGit) ObserveRemoteBranch(ctx context.Context, dir, branch string) (string, error) {
	if g.observeRemoteFunc != nil {
		if err := g.observeRemoteFunc(branch); err != nil {
			return "", err
		}
	}
	return g.memoryWorktreeRepo.ObserveRemoteBranch(ctx, dir, branch)
}

func (g *worktreePublicationGit) TrackPublicBranch(_ context.Context, dir, branch, commit string) error {
	if g.trackError != nil {
		return g.trackError
	}
	if g.worktrees[dir] == nil || commit == "" || g.originHeads[branch] != commit {
		return errors.New("tracking requires the observed remote commit")
	}
	g.refs["refs/remotes/origin/"+branch] = commit
	return nil
}

func (g *worktreePublicationGit) CheckoutChanges(ctx context.Context, dir, commit string) (string, string, string, error) {
	w, err := g.checkout(dir)
	if err != nil {
		return "", "", "", err
	}
	status, err := w.shortStatus(ctx, dir)
	return status, memoryTreeID(w.files), memoryTreeID(w.index), err
}

func (g *worktreePublicationGit) DeleteDirectRefs(_ context.Context, dir, prefix string) error {
	if g.beforeRelease != nil && strings.Contains(prefix, "/revisions/") {
		g.beforeRelease()
	}
	if g.releaseError != nil {
		return g.releaseError
	}
	if _, err := g.checkout(dir); err != nil {
		return err
	}
	for ref := range g.refs {
		if strings.HasPrefix(ref, prefix) {
			delete(g.refs, ref)
		}
	}
	return nil
}

// memoryHostedPR is stateful at the Provider boundary: the native gh adapter
// owns flags and JSON, and the workflow independently reads branch and PR facts.
type memoryHostedPR struct {
	repo            *memoryWorktreeRepo
	request         *pullrequest.CreateRequest
	state           pullrequest.State
	statusReads     int
	statusError     error
	findError       error
	createError     error
	updateError     error
	beforeCreate    func()
	afterCreate     func(*pullrequest.CreateRequest)
	crossRepository bool
	statuses        map[string]pullrequest.State
}

const fixturePRURL = "https://github.test/org/alpha/pull/42"

func (p *memoryHostedPR) FindByBranch(_ context.Context, req pullrequest.FindByBranchRequest) (pullrequest.PullRequest, bool, error) {
	if p.repo == nil {
		return pullrequest.PullRequest{}, false, errors.New("no hosted PR fixture configured")
	}
	if p.findError != nil && p.repo.originHeads[req.HeadBranch] != "" {
		return pullrequest.PullRequest{}, false, p.findError
	}
	if req.RepositoryPath != p.repo.root {
		return pullrequest.PullRequest{}, false, errors.New("unknown PR repository")
	}
	if p.request != nil && p.request.HeadBranch == req.HeadBranch {
		return pullrequest.PullRequest{URL: fixturePRURL}, true, nil
	}
	return pullrequest.PullRequest{}, false, nil
}

func (p *memoryHostedPR) Create(_ context.Context, req pullrequest.CreateRequest) (pullrequest.PullRequest, error) {
	if p.repo == nil || p.request != nil || req.RepositoryPath != p.repo.root || p.repo.originHeads[req.HeadBranch] == "" || p.repo.originHeads[req.BaseBranch] == "" {
		return pullrequest.PullRequest{}, errors.New("PR requires published head and base and no existing PR")
	}
	if p.beforeCreate != nil {
		p.beforeCreate()
	}
	p.request = &req
	p.state = pullrequest.StateOpen
	if p.afterCreate != nil {
		p.afterCreate(p.request)
	}
	if p.createError != nil {
		return pullrequest.PullRequest{}, p.createError
	}
	return pullrequest.PullRequest{URL: fixturePRURL}, nil
}

func (p *memoryHostedPR) StatusByURL(_ context.Context, req pullrequest.StatusByURLRequest) (pullrequest.PullRequestStatus, error) {
	p.statusReads++
	if p.statusError != nil {
		return pullrequest.PullRequestStatus{}, p.statusError
	}
	if state, ok := p.statuses[req.URL]; ok {
		return pullrequest.PullRequestStatus{URL: req.URL, State: state}, nil
	}
	if p.request == nil || req.URL != fixturePRURL {
		return pullrequest.PullRequestStatus{}, errors.New("unknown PR URL")
	}
	return pullrequest.PullRequestStatus{
		URL: fixturePRURL, State: p.state, HeadBranch: p.request.HeadBranch, BaseBranch: p.request.BaseBranch, CrossRepository: p.crossRepository,
		HeadCommit: p.repo.originHeads[p.request.HeadBranch], Title: p.request.Title, Body: p.request.Body,
	}, nil
}

func (p *memoryHostedPR) Update(_ context.Context, req pullrequest.UpdateRequest) error {
	if p.updateError != nil {
		return p.updateError
	}
	if p.request == nil || req.URL != fixturePRURL || req.RepositoryPath != p.repo.root {
		return errors.New("unknown PR to update")
	}
	p.request.Title, p.request.Body = req.Title, req.Body
	return nil
}
