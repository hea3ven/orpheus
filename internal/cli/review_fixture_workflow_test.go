//go:build integration

package cli_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hea3ven/orpheus/internal/workfixture"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"

	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/workstate"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/require"
)

// The real CLI, workflow, pipeline and stores own all review decisions. Only
// candidate contents, commands, agents and task-source mutations are supplied.
type reviewWorkflowFixture struct {
	*taskWorkflowFixture
	tasks     *memoryReviewTasks
	candidate *memoryReviewCandidate
	*reviewCommandScript
}

func newReviewWorkflowFixture(t *testing.T, taskID, summary, description string) *reviewWorkflowFixture {
	t.Helper()
	f := newReviewDispatchFixture(t, taskID)
	f.candidate.contents = "reviewed\n"
	recordRepoRootCompletion(t, f.paths, "alpha", taskID, taskWorkflowRepoRoot, summary, description)
	return f
}

func newReviewDispatchFixture(t *testing.T, taskID string) *reviewWorkflowFixture {
	t.Helper()
	item := anInProgressTask(taskID)
	item.Title = "Ready for review"
	item.Metadata = taskmodel.Metadata{taskmodel.MetadataBranch: "orpheus/" + taskID, taskmodel.MetadataWorktree: taskWorkflowRepoRoot}
	base := newTaskWorkflowFixture(t, item)
	f := &reviewWorkflowFixture{taskWorkflowFixture: base, reviewCommandScript: base.withReviewCommands()}
	f.tasks = &memoryReviewTasks{memoryTaskBackend: base.backend}
	f.candidate = &memoryReviewCandidate{memoryDispatchGit: base.git, head: "initial-commit", contents: "fail\n"}
	base.git.targets[taskWorkflowRepoRoot] = memoryGitTarget{branch: "orpheus/" + taskID}
	base.git.hasCandidateChanges = true
	base.git.heads[taskWorkflowRepoRoot] = "initial-commit"
	base.git.retained["refs/orpheus/fixture-baseline"] = gitmeta.Revision{Commit: "initial-commit", Tree: "initial-tree", RetainedRef: "refs/orpheus/fixture-baseline"}
	f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) { return f.tasks, nil }
	f.options.Dependencies.ReviewPipeline = review.RunPipeline
	f.options.Dependencies.FinalizationGit = f.candidate
	f.options.Dependencies.OutputGit = f.candidate
	f.options.Dependencies.ReviewCandidateGit = f.candidate
	f.options.Dependencies.PRProvider = &memoryReviewPR{}
	f.options.Dependencies.ReviewStatus = f.candidate.ShortStatus
	f.options.Dependencies.ReviewEffects = review.Effects{CaptureCandidate: f.candidate.capture, RestoreCandidate: f.candidate.restore, RunCommand: f.runCheck, RunHunkCommand: f.runHunkCommand}

	return f
}

type memoryReviewTasks struct {
	*memoryTaskBackend
	created     []taskmodel.CreateOptions
	createError error
	closed      []string
}

func (b *memoryReviewTasks) Create(_ context.Context, opts taskmodel.CreateOptions) (taskmodel.Task, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.createError != nil {
		return taskmodel.Task{}, b.createError
	}
	id := fmt.Sprintf("op-%d", 41+len(b.created))
	item := taskmodel.Task{ID: id, Title: opts.Title, Description: opts.Description, AcceptanceCriteria: opts.AcceptanceCriteria, IssueType: opts.IssueType, Status: taskmodel.StatusOpen}
	b.tasks[id] = item.Clone()
	b.created = append(b.created, opts)
	return item.Clone(), nil
}
func (b *memoryReviewTasks) Cancel(_ context.Context, id, reason string) error {
	item, ok := b.tasks[id]
	if !ok {
		return taskmodel.ErrNotFound
	}
	item.Status, item.CancelReason = taskmodel.StatusCancelled, reason
	b.tasks[id] = item
	return nil
}

func (b *memoryReviewTasks) Close(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.tasks[id]
	if !ok {
		return taskmodel.ErrNotFound
	}
	item.Status = taskmodel.StatusClosed
	b.tasks[id] = item
	b.closed = append(b.closed, id)
	return nil
}

// The review fixture supports default-branch and PR publication after approval.
// Direct merge and publication retry contracts live outside these scenarios.
type memoryReviewCandidate struct {
	publicationRelationship string
	addedReviewCommits      []string
	*memoryDispatchGit
	head, contents       string
	destinationHeads     map[string]string
	observedDestinations []string
	snapshots            int
	restorations         int
	restorationError     error
	commits              []string
	pushes               []string
}

func (g *memoryReviewCandidate) capture(ctx context.Context, dir string, expected review.CommittedCandidate, _ *slog.Logger, _ ...slog.Attr) (review.CandidateCheck, error) {
	if err := g.VerifyRevision(ctx, dir, expected.Identity, expected.Revision); err != nil {
		return nil, err
	}
	g.snapshots++
	contents := g.contents
	return func() error {
		if contents != g.contents || g.head != expected.Identity.Commit {
			return errors.New("review step changed the checkout; changes preserved")
		}
		return nil
	}, nil
}
func (g *memoryReviewCandidate) restore(_ context.Context, dir string, candidate review.CommittedCandidate) error {
	g.restorations++
	if g.restorationError != nil {
		return g.restorationError
	}
	g.contents = "reviewed\n"
	g.head = candidate.Identity.Commit
	g.heads[dir] = g.head
	g.targets[dir] = memoryGitTarget{branch: strings.TrimPrefix(candidate.Identity.Ref, "refs/heads/")}
	g.hasCandidateChanges = false
	return nil
}
func (g *memoryReviewCandidate) CurrentBranch(ctx context.Context, dir string) (string, error) {
	return g.memoryDispatchGit.CurrentBranch(ctx, dir)
}
func (g *memoryReviewCandidate) HasWorkingTreeChanges(ctx context.Context, dir string) (bool, error) {
	return g.memoryDispatchGit.HasWorkingTreeChanges(ctx, dir)
}
func (g *memoryReviewCandidate) HeadCommit(context.Context, string) (string, error) {
	return g.head, nil
}
func (g *memoryReviewCandidate) StageAll(context.Context, string) error {
	g.hasStagedChanges = true
	return nil
}
func (g *memoryReviewCandidate) Commit(_ context.Context, _ string, message string) (string, error) {
	if !g.hasStagedChanges || !g.hasCandidateChanges {
		return "", errors.New("commit requires staged candidate changes")
	}
	g.commits = append(g.commits, message)
	g.head = fmt.Sprintf("commit-%d", len(g.commits))
	g.hasStagedChanges = false
	g.hasCandidateChanges = false
	return g.head, nil
}
func (g *memoryReviewCandidate) PushDefaultBranch(_ context.Context, _ string, branch string) error {
	g.pushes = append(g.pushes, branch)
	return nil
}
func (g *memoryReviewCandidate) VerifyCommit(_ context.Context, _ string, commit, parent, message string) error {
	if commit != g.head || parent != "initial-commit" || len(g.commits) != 1 || g.commits[0] != message {
		return errors.New("commit does not match recorded intent")
	}
	return nil
}

func recordRepoRootCompletion(t *testing.T, paths state.Paths, repoID string, taskID string, repoPath string, summary string, description string) {
	t.Helper()
	store := workfixture.NewStore(paths)
	attempt, err := store.SeedImplementation(repoID, taskID, implementation.Reservation{
		Agent: "recorder", Harness: "pi", Command: "fixture-agent",
		Context:        &work.WorkContext{Directory: repoPath, TaskBranch: "orpheus/" + taskID, CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: work.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Branch:         "orpheus/" + taskID,
		Worktree:       repoPath,
		BaselineCommit: "initial-commit",
	})
	if err != nil {
		t.Fatalf("start main run: %v", err)
	}
	if _, err := store.CompleteImplementation(attempt.Address, taskstate.CompleteRunOptions{
		CommitSubject:        summary,
		CommitBody:           description,
		PRDescription:        "Detailed PR body.",
		TechnicalExplanation: "Technical explanation.",
	}); err != nil {
		t.Fatalf("complete main run: %v", err)
	}
	if _, err := store.ObserveProcess(attempt.Address, &work.ExitedProcess{Code: fixtureExitCode(0), At: time.Now().UTC()}, 0); err != nil {
		t.Fatalf("finish main run: %v", err)
	}
}

func recordReviewFollowUpCompletion(
	t *testing.T,
	paths state.Paths,
	repoID string,
	taskID string,
	repoPath string,
	reviewAttempt int,
	summary string,
	description string,
) {
	t.Helper()
	store := workfixture.NewStore(paths)
	attempt, err := store.SeedImplementation(repoID, taskID, implementation.Reservation{
		Agent: "recorder", Harness: "pi", Command: "fixture-agent",
		Context:        &work.WorkContext{Directory: repoPath, TaskBranch: "orpheus/" + taskID, CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: work.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Branch:         "orpheus/" + taskID,
		Worktree:       repoPath,
		BaselineCommit: "initial-commit",
		ReviewFollowUp: &taskstate.ReviewFollowUp{
			ReviewAttempt:  reviewAttempt,
			FindingIndexes: []int{0},
		},
	})
	if err != nil {
		t.Fatalf("start review follow-up run: %v", err)
	}
	if _, err := store.CompleteImplementation(attempt.Address, taskstate.CompleteRunOptions{
		CommitSubject:        summary,
		CommitBody:           description,
		PRDescription:        "Detailed follow-up body.",
		TechnicalExplanation: "Technical explanation.",
	}); err != nil {
		t.Fatalf("complete review follow-up run: %v", err)
	}
	if _, err := store.ObserveProcess(attempt.Address, &work.ExitedProcess{Code: fixtureExitCode(0), At: time.Now().UTC()}, 0); err != nil {
		t.Fatalf("finish review follow-up run: %v", err)
	}
}

func (f *reviewWorkflowFixture) reviewers(outcomes ...semanticAgentOutcome) {
	f.t.Helper()
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "implementer", Reviewer: "reviewer"}, map[string]agent.Profile{
		"implementer": {Command: "unused-implementer"},
		"reviewer":    {Command: "review-agent", Args: []string{"{{session_name}} - {{prompt}}"}},
	})
	for i := range outcomes {
		outcomes[i].review = true
	}
	f.agent.outcomes = append(f.agent.outcomes, outcomes...)
}
func (f *reviewWorkflowFixture) repairExitsWithoutCompletion() {
	f.t.Helper()
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "followup", Reviewer: "reviewer"}, map[string]agent.Profile{"followup": {Command: "followup-agent"}, "reviewer": {Command: "review-agent"}})
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true, captureContext: true})
}

type memoryReviewPR struct{ created *pullrequest.CreateRequest }

func (p *memoryReviewPR) FindByBranch(_ context.Context, req pullrequest.FindByBranchRequest) (pullrequest.PullRequest, bool, error) {
	if p.created != nil && p.created.RepositoryPath == req.RepositoryPath && p.created.HeadBranch == req.HeadBranch {
		return pullrequest.PullRequest{URL: "https://github.test/org/alpha/pull/2"}, true, nil
	}
	return pullrequest.PullRequest{}, false, nil
}
func (p *memoryReviewPR) Create(_ context.Context, req pullrequest.CreateRequest) (pullrequest.PullRequest, error) {
	if p.created != nil {
		return pullrequest.PullRequest{}, errors.New("unexpected duplicate PR creation")
	}
	p.created = &req
	return pullrequest.PullRequest{URL: "https://github.test/org/alpha/pull/2"}, nil
}
func (*memoryReviewPR) StatusByURL(context.Context, pullrequest.StatusByURLRequest) (pullrequest.PullRequestStatus, error) {
	return pullrequest.PullRequestStatus{}, errors.New("unexpected PR status lookup")
}
func (b *memoryReviewTasks) SetPRURL(_ context.Context, id, url string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.tasks[id]
	if !ok {
		return taskmodel.ErrNotFound
	}
	item.Metadata[taskmodel.MetadataPRURL] = url
	b.tasks[id] = item
	return nil
}
func (g *memoryReviewCandidate) PushTaskBranch(ctx context.Context, dir, branch string) error {
	return g.PushDefaultBranch(ctx, dir, branch)
}

func (f *reviewWorkflowFixture) completingRepairs(name string, count int, repair bool) {
	f.t.Helper()
	f.configureImplementer(name, agent.Profile{Command: "unused-implementer"})
	for i := 0; i < count; i++ {
		completion := aRepairCompletion()
		if i == 0 {
			completion.PRDescription = "Cumulative feature description."
		}
		outcome := semanticAgentOutcome{completion: &completion}
		if repair && i == count-1 {
			outcome.mutateCandidate = func() { f.candidate.contents = "pass\n" }
		}
		f.agent.outcomes = append(f.agent.outcomes, outcome)
	}
}
func (f *reviewWorkflowFixture) candidateCheck() string {
	f.options.Dependencies.ReviewEffects.RunCommand = func(opts review.CommandOptions) (*int, error) {
		if opts.Step.Command != "candidate-check" {
			return nil, fmt.Errorf("unexpected candidate check %q", opts.Step.Command)
		}
		f.checkCalls = append(f.checkCalls, opts.Step.Name)
		code := 0
		if f.candidate.contents != "pass\n" {
			code = 7
			return &code, checkExit(code)
		}
		return &code, nil
	}
	return "candidate-check"
}

var _ delivery.Git = (*memoryReviewCandidate)(nil)

func (*memoryReviewCandidate) VerifyRemoteDestination(context.Context, taskmodel.Repository, string) error {
	return errors.New("unexpected named publication destination")
}
func (*memoryReviewCandidate) MergeTaskBranchIntoDestination(context.Context, taskmodel.Repository, string, string) (string, error) {
	return "", errors.New("unexpected direct merge")
}
func (*memoryReviewCandidate) ValidateRecordedDirectMerge(context.Context, taskmodel.Repository, string, string) (bool, error) {
	return false, errors.New("unexpected direct merge retry")
}

func fixtureExitCode(code int) *int { return &code }
func (g *memoryReviewCandidate) CaptureRevision(ctx context.Context, opts gitmeta.RevisionCapture) (gitmeta.Revision, error) {
	if g.heads[opts.Directory] == "" {
		g.heads[opts.Directory] = g.head
		g.trees[g.head] = "initial-tree"
	}
	if g.head != g.heads[opts.Directory] {
		return gitmeta.Revision{}, errors.New("candidate and checkout heads disagree")
	}
	desired := fmt.Sprintf("tree-%x", sha256.Sum256([]byte(g.contents)))
	// The fixture models raw candidate content, so a second unchanged effort can
	// explicitly reuse code rather than pretending every handoff changes Git.
	g.hasCandidateChanges = g.trees[g.head] != desired
	revision, err := g.memoryDispatchGit.CaptureRevision(ctx, opts)
	if err != nil {
		return gitmeta.Revision{}, err
	}
	if !revision.Reused {
		g.commits = append(g.commits, opts.Message)
		revision.Tree = desired
		g.trees[revision.Commit] = desired
		g.retained[revision.RetainedRef] = revision
	}
	g.head = revision.Commit
	return revision, nil
}
func (g *memoryReviewCandidate) ObserveDestination(ctx context.Context, dir, branch string) (work.Destination, error) {
	g.observedDestinations = append(g.observedDestinations, branch)
	if g.destinationHeads == nil {
		return g.memoryDispatchGit.ObserveDestination(ctx, dir, branch)
	}
	commit, ok := g.destinationHeads[branch]
	if !ok {
		return work.Destination{}, errors.New("unknown native destination branch")
	}
	return work.Destination{Remote: "origin", Branch: branch, Commit: commit}, nil
}

func (g *memoryReviewCandidate) SelectReviewRevision(ctx context.Context, req gitmeta.ReviewRevisionRequest) (gitmeta.ReviewRevisionSelection, error) {
	if g.head == req.Comparison.Commit {
		err := g.VerifyRevision(ctx, req.Directory, gitmeta.CheckoutIdentity{Commit: g.head, Ref: "refs/heads/" + req.Branch}, req.Comparison)
		return gitmeta.ReviewRevisionSelection{Revision: req.Comparison}, err
	}
	if err := g.VerifyRetainedRevision(ctx, req.Directory, req.Comparison); err != nil {
		return gitmeta.ReviewRevisionSelection{}, err
	}
	if len(g.addedReviewCommits) == 0 {
		return gitmeta.ReviewRevisionSelection{}, errors.New("unexpected fresh review of a different commit")
	}
	revision := gitmeta.Revision{Commit: g.head, Tree: g.trees[g.head], RetainedRef: req.Ref + "/review-input/" + g.head}
	g.retained[revision.RetainedRef] = revision
	err := g.VerifyRevision(ctx, req.Directory, gitmeta.CheckoutIdentity{Commit: g.head, Ref: "refs/heads/" + req.Branch}, revision)
	return gitmeta.ReviewRevisionSelection{Revision: revision, Relationship: "additional commits", AddedCommits: g.addedReviewCommits}, err
}

func (g *memoryReviewCandidate) VerifyRevision(ctx context.Context, dir string, identity gitmeta.CheckoutIdentity, revision gitmeta.Revision) error {
	if g.head != revision.Commit {
		return fmt.Errorf("candidate is not at the reviewed commit: %w", gitmeta.ErrCheckoutIdentityMismatch)
	}
	if len(g.commits) > 0 && g.trees[g.head] != fmt.Sprintf("tree-%x", sha256.Sum256([]byte(g.contents))) {
		return errors.New("candidate content differs from its committed tree")
	}
	return g.memoryDispatchGit.VerifyRevision(ctx, dir, identity, revision)
}
func (*memoryReviewCandidate) PublishedRevision(context.Context, string, string) (gitmeta.Revision, error) {
	return gitmeta.Revision{}, errors.New("unexpected publication before explicit authorization")
}

// beginConfiguredFixtureReview arranges admission from explicitly captured
// semantic Git output and the complete configured contract. It does not supply
// reviewer exits, findings, operator decisions, consent or a pipeline outcome.
func beginConfiguredFixtureReview(f *reviewWorkflowFixture, store workfixture.Store, taskID string, opts review.Reservation) (taskstate.ReviewAttempt, error) {
	view, err := store.Load("alpha", taskID)
	if err != nil {
		return taskstate.ReviewAttempt{}, err
	}
	run, ok := taskstate.LatestRun(view)
	if !ok {
		return taskstate.ReviewAttempt{}, errors.New("fixture needs a completed implementation")
	}
	service := implementation.Service{Paths: f.paths, Store: workstate.NewStore(f.paths), Git: f.candidate}
	if _, err := service.Capture(context.Background(), run.Address); err != nil {
		return taskstate.ReviewAttempt{}, err
	}
	configured, err := review.LoadConfig(f.paths)
	if err != nil {
		return taskstate.ReviewAttempt{}, err
	}
	pipeline, err := review.ResolvePipeline(configured, opts.Pipeline, "")
	if err != nil {
		return taskstate.ReviewAttempt{}, err
	}
	opts.Pipeline = pipeline.Name
	opts.Contract = work.ReviewContract{PipelineKey: pipeline.Name}
	for _, step := range pipeline.Steps {
		opts.Contract.Slots = append(opts.Contract.Slots, work.ReviewSlot{Kind: work.ReviewStepKind(step.Kind), ConfigKey: step.Name})
	}
	opts.Scope.Requirements = "Explicit fixture task requirements"
	opts.Scope.Output = work.OutputRef{Phase: run.Address.Phase}
	opts.Scope.Destination = &work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}
	return store.SeedReview("alpha", taskID, opts)
}

func (f *reviewWorkflowFixture) inspectWorkflow(taskID string) workflow.View {
	f.t.Helper()
	output, _ := f.run("", "task", "show", "workflow", taskID, "--json")
	var view workflow.View
	require.NoError(f.t, json.Unmarshal([]byte(output), &view))
	return view
}

func (g *memoryReviewCandidate) ObservePublicationInput(ctx context.Context, req gitmeta.PublicationInputRequest) (gitmeta.PublicationInputObservation, error) {
	observed, err := g.memoryDispatchGit.ObservePublicationInput(ctx, req)
	if err != nil {
		return observed, err
	}
	err = g.VerifyRevision(ctx, req.Directory, gitmeta.CheckoutIdentity{Commit: observed.Revision.Commit, Ref: "refs/heads/" + req.Branch}, observed.Revision)
	if observed.Revision.Commit != req.Reviewed.Commit && g.publicationRelationship != "" {
		observed.Relationship = g.publicationRelationship
	}
	return observed, err
}

func (*memoryReviewPR) Update(context.Context, pullrequest.UpdateRequest) error {
	return errors.New("unexpected PR update")
}
