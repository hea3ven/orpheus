//go:build integration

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
	f.run("p\n", "task", "run", taskID)
	_, item := f.loadFinalTask(taskID)
	require.Equal(f.t, fixturePRURL, item.OrpheusMetadata().PRURL)
	return taskID, checkout, pr
}

// withPRDelivery adds boundary effects for the PR path on the same repository
// that produced and reviewed the task revision. It does not grant consent.
func (f *taskWorkflowFixture) withPRDelivery(repo *memoryWorktreeRepo) *memoryHostedPR {
	f.t.Helper()
	git := &worktreePublicationGit{reviewPublicationPreview: publicationPreviewFor(repo)}
	provider := &memoryHostedPR{repo: repo}
	f.options.Dependencies.FinalizationGit = git
	f.options.Dependencies.PRProvider = provider
	return provider
}

type worktreePublicationGit struct {
	reviewPublicationPreview
	beforePackage func(gitmeta.PublicCommitRequest)
	beforePush    func(gitmeta.PublicCommitRequest)
	beforeRelease func()
	hook          func(*memoryWorktree) error
	observeError  error
	losePush      bool
	releaseError  error
}

func (g *worktreePublicationGit) publicationAt(dir string) (gitmeta.PublicationOperations, error) {
	repo := g.worktree.repo
	checkout, err := repo.checkout(dir)
	if err != nil {
		return gitmeta.PublicationOperations{}, err
	}
	return gitmeta.NewPublicationOperations(memoryPublicationCommands{memoryWorktree: checkout, repo: repo, hook: g.hook}), nil
}

func (g *worktreePublicationGit) VerifyRevision(ctx context.Context, dir string, identity gitmeta.CheckoutIdentity, revision gitmeta.Revision) error {
	return g.worktree.VerifyRevision(ctx, dir, identity, revision)
}

func (g *worktreePublicationGit) ObservePublicationInput(ctx context.Context, req gitmeta.PublicationInputRequest) (gitmeta.PublicationInputObservation, error) {
	ops, err := g.publicationAt(req.Directory)
	if err != nil {
		return gitmeta.PublicationInputObservation{}, err
	}
	return ops.ObservePublicationInput(ctx, req)
}

func (g *worktreePublicationGit) RetainPublicationInput(ctx context.Context, req gitmeta.PublicCommitRequest) error {
	ops, err := g.publicationAt(req.Directory)
	if err != nil {
		return err
	}
	return ops.RetainPublicationInput(ctx, req)
}

func (g *worktreePublicationGit) PackagePublicCommit(ctx context.Context, req gitmeta.PublicCommitRequest) (gitmeta.Revision, error) {
	if g.beforePackage != nil {
		g.beforePackage(req)
	}
	ops, err := g.publicationAt(req.Directory)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	return ops.PackagePublicCommit(ctx, req)
}

func (g *worktreePublicationGit) InspectPublicationCheckout(ctx context.Context, dir, branch string) (gitmeta.Revision, error) {
	ops, err := g.publicationAt(dir)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	return ops.InspectPublicationCheckout(ctx, dir, branch)
}

func (g *worktreePublicationGit) PushPublicCommit(ctx context.Context, req gitmeta.PublicCommitRequest, revision gitmeta.Revision) error {
	if g.beforePush != nil {
		g.beforePush(req)
	}
	ops, err := g.publicationAt(req.Directory)
	if err != nil {
		return err
	}
	if err := ops.PushPublicCommit(ctx, req, revision); err != nil {
		return err
	}
	if g.losePush {
		g.observeError = errors.New("lost push observation")
		return g.observeError
	}
	return nil
}

func (g *worktreePublicationGit) ObservePublicHead(_ context.Context, dir, branch string) (string, error) {
	if g.observeError != nil {
		return "", g.observeError
	}
	if _, err := g.worktree.repo.checkout(dir); err != nil {
		return "", err
	}
	return g.worktree.repo.originHeads[branch], nil
}

func (g *worktreePublicationGit) PublishedRevision(ctx context.Context, dir, branch string) (gitmeta.Revision, error) {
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

func (g *worktreePublicationGit) InspectPublicationRecovery(ctx context.Context, req gitmeta.PublicCommitRequest) (gitmeta.PublicationRecovery, error) {
	checkout, err := g.worktree.repo.checkout(req.Directory)
	if err != nil {
		return gitmeta.PublicationRecovery{}, err
	}
	saved := req.Input
	if saved.Tree != "" {
		saved.RetainedRef = req.Ref + "/input"
		if err := g.worktree.VerifyRetainedRevision(ctx, req.Directory, saved); err != nil {
			return gitmeta.PublicationRecovery{}, err
		}
	}
	head, err := checkout.CheckoutIdentity(ctx, req.Directory)
	return gitmeta.PublicationRecovery{Head: head, Changes: fmt.Sprintf("Directory %s, branch %s. Discard checkout and index changes at %s and restore saved input %s", req.Directory, req.Branch, head.Commit, req.Input.Commit)}, err
}

func (g *worktreePublicationGit) RestorePublicationInput(ctx context.Context, req gitmeta.PublicCommitRequest, expected gitmeta.PublicationRecovery) error {
	observed, err := g.InspectPublicationRecovery(ctx, req)
	if err != nil {
		return err
	}
	if observed != expected || observed.Head.Ref != "refs/heads/"+req.Branch {
		return errors.New("checkout no longer matches the disclosed restoration target")
	}
	return g.worktree.repo.worktrees[req.Directory].resetTo(req.Branch, req.Input.Commit)
}

func (g *worktreePublicationGit) ReleasePrivatePublicationRefs(_ context.Context, dir string, namespaces []string) error {
	if g.beforeRelease != nil {
		g.beforeRelease()
	}
	if g.releaseError != nil {
		return g.releaseError
	}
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
	hook func(*memoryWorktree) error
}

func (g memoryPublicationCommands) PublicationDiff(ctx context.Context, dir, from, to string) (string, error) {
	return (worktreeFixtureGit{repo: g.repo}).DiffStat(ctx, dir, from, to)
}

func (g memoryPublicationCommands) VerifyDirectPublicationResult(context.Context, string, string, gitmeta.Revision, gitmeta.Revision) error {
	return errors.New("no direct integration result in PR fixture")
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
	if g.hook != nil {
		if err := g.hook(g.memoryWorktree); err != nil {
			return err
		}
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
	repo            *memoryWorktreeRepo
	request         *pullrequest.CreateRequest
	state           pullrequest.State
	statusReads     int
	statusError     error
	findError       error
	createError     error
	beforeCreate    func()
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
	if p.request == nil || req.URL != fixturePRURL || req.RepositoryPath != p.repo.root {
		return errors.New("unknown PR to update")
	}
	p.request.Title, p.request.Body = req.Title, req.Body
	return nil
}
