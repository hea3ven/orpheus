//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

type memoryTaskBackend struct {
	mu        sync.Mutex
	tasks     map[string]taskmodel.Task
	prefix    string
	nextID    int
	markError error
	markCalls []string
}

func newMemoryTaskBackend(tasks []taskmodel.Task) *memoryTaskBackend {
	backend := &memoryTaskBackend{tasks: make(map[string]taskmodel.Task, len(tasks)), prefix: "op"}
	for _, item := range tasks {
		backend.tasks[item.ID] = item.Clone()
	}
	return backend
}

func (b *memoryTaskBackend) Get(_ context.Context, id string) (taskmodel.Task, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.tasks[id]
	if !ok {
		return taskmodel.Task{}, taskmodel.ErrNotFound
	}
	return item.Clone(), nil
}

func (b *memoryTaskBackend) List(context.Context) ([]taskmodel.Task, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ids := make([]string, 0, len(b.tasks))
	for id := range b.tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := make([]taskmodel.Task, 0, len(ids))
	for _, id := range ids {
		items = append(items, b.tasks[id].Clone())
	}
	return items, nil
}

// The accepted dispatch states match the Beads MarkInProgress contract.
func (b *memoryTaskBackend) MarkInProgress(_ context.Context, taskID, branch, worktree string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.markCalls = append(b.markCalls, taskID)
	if b.markError != nil {
		return b.markError
	}
	taskID, branch, worktree = strings.TrimSpace(taskID), strings.TrimSpace(branch), strings.TrimSpace(worktree)
	if taskID == "" || branch == "" || worktree == "" {
		return errors.New("task id, branch, and worktree are required")
	}
	item, ok := b.tasks[taskID]
	if !ok {
		return taskmodel.ErrNotFound
	}
	metadata := item.OrpheusMetadata()
	if strings.TrimSpace(metadata.PRURL) != "" {
		return taskmodel.MutationConflictError{TaskID: taskID, Reason: "PR URL is already set"}
	}
	switch item.Status {
	case taskmodel.StatusOpen:
		item.Status = taskmodel.StatusInProgress
		if item.Metadata == nil {
			item.Metadata = make(taskmodel.Metadata)
		}
		item.Metadata[taskmodel.MetadataBranch] = branch
		item.Metadata[taskmodel.MetadataWorktree] = worktree
		b.tasks[taskID] = item
		return nil
	case taskmodel.StatusInProgress:
		if metadata.HasBranch && strings.TrimSpace(metadata.Branch) == branch && metadata.HasWorktree && strings.TrimSpace(metadata.Worktree) == worktree {
			return nil
		}
	}
	return taskmodel.MutationConflictError{TaskID: taskID, Reason: "task status or existing target prevents dispatch"}
}

func (b *memoryTaskBackend) Cancel(_ context.Context, id, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.tasks[id]
	if !ok {
		return taskmodel.ErrNotFound
	}
	item.Status, item.CancelReason = taskmodel.StatusCancelled, reason
	b.tasks[id] = item
	return nil
}

func (b *memoryTaskBackend) SetPRURL(_ context.Context, id, url string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.tasks[id]
	if !ok {
		return taskmodel.ErrNotFound
	}
	metadata := item.OrpheusMetadata()
	if item.Status != taskmodel.StatusInProgress || metadata.HasPRURL && metadata.PRURL != url {
		return taskmodel.MutationConflictError{TaskID: id, Reason: "task status or existing PR prevents recording publication"}
	}
	if item.Metadata == nil {
		item.Metadata = make(taskmodel.Metadata)
	}
	item.Metadata[taskmodel.MetadataPRURL] = url
	b.tasks[id] = item
	return nil
}

func (*memoryTaskBackend) Close(context.Context, string) error {
	return errors.New("unexpected Close: task closure is outside this dispatch stub")
}

func (b *memoryTaskBackend) Create(_ context.Context, opts taskmodel.CreateOptions) (taskmodel.Task, error) {
	opts, err := taskmodel.NormalizeCreateOptions(opts)
	if err != nil {
		return taskmodel.Task{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for {
		b.nextID++
		id := fmt.Sprintf("%s-%d", b.prefix, b.nextID)
		if _, exists := b.tasks[id]; exists {
			continue
		}
		created := openTaskFromCreateOptions(id, opts)
		b.tasks[id] = created.Clone()
		return created, nil
	}
}

type memoryGitTarget struct {
	branch string
}

type memoryDispatchGit struct {
	mu                  sync.Mutex
	heads               map[string]string
	trees               map[string]string
	retained            map[string]gitmeta.Revision
	captured            []gitmeta.RevisionCapture
	startingCommit      string
	targets             map[string]memoryGitTarget
	setups              []gitmeta.TaskWorktreeSetupResult
	hasCandidateChanges bool
	hasStagedChanges    bool
	repoRootError       error
	repoRootDirty       bool
	repoRootSetups      []gitmeta.RepoRootOptions
	worktreeSetups      []gitmeta.TaskWorktreeOptions
	diffStats           map[[2]string]string
	diffStatRequests    []diffStatRequest
	resetResolutions    []gitmeta.WorkflowResetRequest
	resetApplications   []gitmeta.WorkflowResetRequest
	resetFetchError     error
	resetApplyError     error
	beforeResetApply    func(gitmeta.WorkflowResetRequest)
}

type diffStatRequest struct {
	dir, baseline, revision string
}

func newMemoryDispatchGit() *memoryDispatchGit {
	return &memoryDispatchGit{heads: make(map[string]string), trees: map[string]string{"initial-commit": "initial-tree"}, retained: make(map[string]gitmeta.Revision), targets: make(map[string]memoryGitTarget), startingCommit: "initial-commit"}
}

func (g *memoryDispatchGit) SetupRepoRoot(_ context.Context, opts gitmeta.RepoRootOptions) (gitmeta.TaskWorktreeSetupResult, error) {
	g.repoRootSetups = append(g.repoRootSetups, opts)
	if g.repoRootError != nil {
		return gitmeta.TaskWorktreeSetupResult{}, g.repoRootError
	}
	if g.repoRootDirty && !opts.AllowDirty {
		return gitmeta.TaskWorktreeSetupResult{}, errors.New("uncommitted changes")
	}
	return g.setup(opts.RepoPath, opts.DefaultBranch, gitmeta.TaskWorktreeLifecycleReused), nil
}

func (g *memoryDispatchGit) SetupRepoRootTaskBranch(_ context.Context, opts gitmeta.TaskWorktreeOptions) (gitmeta.TaskWorktreeSetupResult, error) {
	g.repoRootSetups = append(g.repoRootSetups, gitmeta.RepoRootOptions{RepoID: opts.RepoID, RepoPath: opts.RepoPath, DefaultBranch: opts.DefaultBranch, AllowDirty: opts.AllowDirty})
	if g.repoRootError != nil {
		return gitmeta.TaskWorktreeSetupResult{}, g.repoRootError
	}
	if g.repoRootDirty && !opts.AllowDirty {
		return gitmeta.TaskWorktreeSetupResult{}, errors.New("uncommitted changes")
	}
	return g.setup(opts.RepoPath, opts.Branch, gitmeta.TaskWorktreeLifecycleTaskBranchCreated), nil
}

func (g *memoryDispatchGit) SetupTaskWorktree(_ context.Context, opts gitmeta.TaskWorktreeOptions) (gitmeta.TaskWorktreeSetupResult, error) {
	g.worktreeSetups = append(g.worktreeSetups, opts)
	worktree, err := opts.Paths.DataPath(filepath.Join("repos", opts.RepoID, "worktrees", opts.TaskID))
	if err != nil {
		return gitmeta.TaskWorktreeSetupResult{}, err
	}
	branch := opts.Branch
	if branch == "" {
		branch = "orpheus/" + opts.TaskID
	}
	return g.setup(worktree, branch, gitmeta.TaskWorktreeLifecycleCreated), nil
}

func (g *memoryDispatchGit) setup(path, branch string, initial gitmeta.TaskWorktreeLifecycle) gitmeta.TaskWorktreeSetupResult {
	g.mu.Lock()
	defer g.mu.Unlock()
	lifecycle := initial
	if existing, ok := g.targets[path]; ok {
		branch = existing.branch
		lifecycle = gitmeta.TaskWorktreeLifecycleReused
	}
	g.targets[path] = memoryGitTarget{branch: branch}
	result := gitmeta.TaskWorktreeSetupResult{Branch: branch, WorktreePath: path, Lifecycle: lifecycle, StartingCommit: g.startingCommit}
	g.setups = append(g.setups, result)
	return result
}

func (g *memoryDispatchGit) CurrentBranch(_ context.Context, dir string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	target, ok := g.targets[dir]
	if !ok {
		return "", fmt.Errorf("unknown memory Git target %q", dir)
	}
	return target.branch, nil
}

func (g *memoryDispatchGit) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hasCandidateChanges, nil
}

func (*memoryDispatchGit) StageAll(context.Context, string) error {
	return errors.New("unexpected StageAll: completion must not stage changes")
}

func (*memoryDispatchGit) Commit(context.Context, string, string) (string, error) {
	return "", errors.New("unexpected Commit: completion must not commit changes")
}

func (g *memoryDispatchGit) HasStagedChanges(_ context.Context, dir string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.targets[dir]; !ok {
		return false, fmt.Errorf("unknown memory Git target %q", dir)
	}
	return g.hasStagedChanges, nil
}

func (g *memoryDispatchGit) HasCandidateChanges(_ context.Context, dir string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.targets[dir]; !ok {
		return false, fmt.Errorf("unknown memory Git target %q", dir)
	}
	return g.hasCandidateChanges, nil
}

func (g *memoryDispatchGit) ShortStatus(_ context.Context, dir string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.targets[dir]; !ok {
		return "", fmt.Errorf("unknown memory Git target %q", dir)
	}
	if g.hasStagedChanges {
		return "A  reviewed.txt\n", nil
	}
	if g.hasCandidateChanges {
		return "?? reviewed.txt\n", nil
	}
	return "", nil
}

func (g *memoryDispatchGit) DiffStat(_ context.Context, dir, baseline, revision string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.diffStatRequests = append(g.diffStatRequests, diffStatRequest{dir: dir, baseline: baseline, revision: revision})
	return g.diffStats[[2]string{baseline, revision}], nil
}

func (g *memoryDispatchGit) lastLifecycle() gitmeta.TaskWorktreeLifecycle {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.setups) == 0 {
		return ""
	}
	return g.setups[len(g.setups)-1].Lifecycle
}

type semanticAgentOutcome struct {
	runCommands           func(cli.CommandOptions) error
	editWorktree          func(dir string) error
	mutateCandidate       func()
	review                bool
	stdout, stderr        string
	findings              []taskstate.ReviewFinding
	completion            *agent.CompleteOptions
	startFailure          error
	captureContext        bool
	exitWithoutCompletion bool
	err                   error
}

type semanticAgentLaunch struct {
	command     agentexec.Command
	dir         string
	environment map[string]string
}

type semanticAgentLauncher struct {
	options    *cli.CommandOptions
	outcomes   []semanticAgentOutcome
	launches   []semanticAgentLaunch
	contexts   []string
	nextPID    int
	afterStart func() error
}

func (l *semanticAgentLauncher) Run(_ context.Context, command agentexec.Command, opts agentexec.LaunchOptions) (runErr error) {
	if len(l.outcomes) == 0 {
		return fmt.Errorf("unexpected agent launch: %s in %s; no scripted outcome remains", command.Name, opts.Dir)
	}
	outcome := l.outcomes[0]
	l.outcomes = l.outcomes[1:]
	if outcome.runCommands == nil && outcome.completion == nil && outcome.err == nil && outcome.startFailure == nil && !outcome.exitWithoutCompletion && !outcome.review {
		return errors.New("agent outcome must explicitly specify completion, failure, or exit without completion")
	}
	environment := parseEnvironment(opts.Env)
	if outcome.review != (environment["ORPHEUS_AGENT_PURPOSE"] == "review") {
		return errors.New("scripted agent outcome does not match launch purpose")
	}
	l.launches = append(l.launches, semanticAgentLaunch{command: command, dir: opts.Dir, environment: environment})
	if outcome.startFailure != nil {
		return outcome.startFailure
	}
	pid := l.nextPID
	defer func() {
		if opts.OnExit != nil {
			code := 0
			if runErr != nil {
				code = 1
			}
			opts.OnExit(agentexec.ProcessExit{PID: pid, Code: code, At: time.Now().UTC()})
		}
	}()
	if opts.OnStart != nil {
		if err := opts.OnStart(l.nextPID); err != nil {
			return err
		}
		l.nextPID++
	}
	if l.afterStart != nil {
		if err := l.afterStart(); err != nil {
			return err
		}
	}
	if outcome.completion != nil || outcome.captureContext {
		if err := l.captureContext(opts, environment); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprint(opts.Stdout, outcome.stdout); err != nil {
		return err
	}
	if _, err := fmt.Fprint(opts.Stderr, outcome.stderr); err != nil {
		return err
	}
	if outcome.mutateCandidate != nil {
		outcome.mutateCandidate()
	}
	if outcome.editWorktree != nil {
		if err := outcome.editWorktree(opts.Dir); err != nil {
			return err
		}
	}
	if outcome.review {
		for _, finding := range outcome.findings {
			if err := l.recordFinding(opts, environment, finding); err != nil {
				return err
			}
		}
	}
	if outcome.runCommands != nil {
		if err := outcome.runCommands(l.childOptions(opts.Dir, environment)); err != nil {
			return err
		}
	}
	if outcome.completion != nil {
		if err := l.recordCompletion(opts, environment, *outcome.completion); err != nil {
			return err
		}
	}
	return outcome.err
}

func (l *semanticAgentLauncher) captureContext(opts agentexec.LaunchOptions, environment map[string]string) error {
	command := cli.NewRootCommandWithOptions(l.childOptions(opts.Dir, environment))
	stdout := new(bytes.Buffer)
	command.SetIn(opts.Stdin)
	command.SetOut(stdout)
	command.SetErr(opts.Stderr)
	command.SetArgs([]string{"agent", "context"})
	if err := command.Execute(); err != nil {
		return err
	}
	l.contexts = append(l.contexts, stdout.String())
	return nil
}

func (l *semanticAgentLauncher) recordCompletion(opts agentexec.LaunchOptions, environment map[string]string, completion agent.CompleteOptions) error {
	command := cli.NewRootCommandWithOptions(l.childOptions(opts.Dir, environment))
	command.SetIn(opts.Stdin)
	command.SetOut(opts.Stdout)
	command.SetErr(opts.Stderr)
	args := []string{"agent", "done", "--commit-subject", completion.CommitSubject, "--commit-body", completion.CommitBody, "--technical-explanation", completion.TechnicalExplanation}
	for _, field := range []struct{ flag, text string }{
		{"pr-description", completion.PRDescription}, {"publication-commit-subject", completion.PublicationCommitSubject}, {"publication-commit-body", completion.PublicationCommitBody},
	} {
		if field.text != "" {
			args = append(args, "--"+field.flag, field.text)
		}
	}
	command.SetArgs(args)
	return command.Execute()
}

func (l *semanticAgentLauncher) childOptions(dir string, environment map[string]string) cli.CommandOptions {
	options := *l.options
	options.Environment = maps.Clone(l.options.Environment)
	for key, value := range environment {
		options.Environment[key] = value
	}
	options.AgentWorkingDirectory = dir
	return options
}

func parseEnvironment(entries []string) map[string]string {
	values := make(map[string]string, len(entries))
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	return values
}

func (l *semanticAgentLauncher) recordFinding(opts agentexec.LaunchOptions, environment map[string]string, finding taskstate.ReviewFinding) error {
	command := cli.NewRootCommandWithOptions(l.childOptions(opts.Dir, environment))
	command.SetIn(opts.Stdin)
	command.SetOut(opts.Stdout)
	command.SetErr(opts.Stderr)
	kind := string(finding.Type)
	if finding.Type == taskstate.FindingTypeSeparateTask {
		kind = "separate-task"
	}
	args := []string{"agent", "review", "add", "--type", kind, "--title", finding.Title, "--description", finding.Description, "--suggested-action", finding.SuggestedAction}
	if !finding.TaskProposal.IsZero() {
		args = append(args, "--task-title", finding.TaskProposal.Title, "--task-description", finding.TaskProposal.Description, "--task-acceptance-criteria", finding.TaskProposal.AcceptanceCriteria)
	}
	command.SetArgs(args)
	return command.Execute()
}

func (g *memoryDispatchGit) PrepareBaseline(_ context.Context, dir, branch, ref string, recorded *gitmeta.Revision) (gitmeta.Revision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.targets[dir].branch != branch {
		return gitmeta.Revision{}, errors.New("baseline checkout branch mismatch")
	}
	if g.heads[dir] == "" {
		g.heads[dir] = g.startingCommit
		g.trees[g.startingCommit] = "initial-tree"
	}
	if recorded != nil {
		if retained, ok := g.retained[ref]; !ok || retained.Commit != recorded.Commit || retained.Tree != recorded.Tree {
			return gitmeta.Revision{}, errors.New("baseline retention differs")
		}
		return *recorded, nil
	}
	revision := gitmeta.Revision{Commit: g.heads[dir], Tree: g.trees[g.heads[dir]], RetainedRef: ref}
	if existing, ok := g.retained[ref]; ok && existing != revision {
		return gitmeta.Revision{}, errors.New("baseline ref already exists at different code")
	}
	g.retained[ref] = revision
	return revision, nil
}
func (g *memoryDispatchGit) CaptureRevision(_ context.Context, opts gitmeta.RevisionCapture) (gitmeta.Revision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if revision, ok := g.retained[opts.Ref+"/output"]; ok {
		return revision, nil
	}
	if g.targets[opts.Directory].branch == "" || "refs/heads/"+g.targets[opts.Directory].branch != opts.Input.Ref || g.heads[opts.Directory] != opts.Input.Commit {
		return gitmeta.Revision{}, errors.New("capture input does not match checkout")
	}
	reused := !g.hasCandidateChanges && !g.hasStagedChanges
	commit := opts.Input.Commit
	if !reused {
		commit = fmt.Sprintf("output-%d", len(g.captured)+1)
		g.trees[commit] = fmt.Sprintf("output-tree-%d", len(g.captured)+1)
	}
	g.captured = append(g.captured, opts)
	g.heads[opts.Directory] = commit
	g.hasCandidateChanges, g.hasStagedChanges = false, false
	revision := gitmeta.Revision{Commit: commit, Tree: g.trees[commit], RetainedRef: opts.Ref + "/output", Reused: reused}
	g.retained[revision.RetainedRef] = revision
	return revision, nil
}
func (g *memoryDispatchGit) VerifyRetainedRevision(_ context.Context, _ string, revision gitmeta.Revision) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	retained, ok := g.retained[revision.RetainedRef]
	if !ok || retained.Commit != revision.Commit || retained.Tree != revision.Tree || g.trees[revision.Commit] != revision.Tree {
		return errors.New("revision retention or tree differs")
	}
	return nil
}

func (g *memoryDispatchGit) CheckoutIdentity(_ context.Context, dir string) (gitmeta.CheckoutIdentity, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return gitmeta.CheckoutIdentity{Commit: g.heads[dir], Ref: "refs/heads/" + g.targets[dir].branch}, nil
}

func (g *memoryDispatchGit) SelectReviewRevision(ctx context.Context, req gitmeta.ReviewRevisionRequest) (gitmeta.ReviewRevisionSelection, error) {
	err := g.VerifyRevision(ctx, req.Directory, gitmeta.CheckoutIdentity{Commit: req.Comparison.Commit, Ref: "refs/heads/" + req.Branch}, req.Comparison)
	return gitmeta.ReviewRevisionSelection{Revision: req.Comparison}, err
}

func (g *memoryDispatchGit) VerifyRevision(_ context.Context, dir string, identity gitmeta.CheckoutIdentity, revision gitmeta.Revision) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.hasStagedChanges {
		return errors.New("review requires a clean Git index")
	}
	if g.hasCandidateChanges {
		return errors.New("checkout has uncommitted changes")
	}
	if g.heads[dir] != identity.Commit || "refs/heads/"+g.targets[dir].branch != identity.Ref {
		return errors.New("checkout does not match expected committed revision")
	}
	retained, ok := g.retained[revision.RetainedRef]
	if !ok || retained.Commit != revision.Commit || retained.Tree != revision.Tree || identity.Commit != revision.Commit || g.trees[revision.Commit] != revision.Tree {
		return errors.New("revision retention or tree differs")
	}
	return nil
}
func (*memoryDispatchGit) ObserveDestination(_ context.Context, _ string, branch string) (work.Destination, error) {
	if branch == "" {
		return work.Destination{}, errors.New("missing destination")
	}
	return work.Destination{Remote: "origin", Branch: branch, Commit: "initial-commit"}, nil
}

func (g *memoryDispatchGit) ObservePublicationInput(ctx context.Context, req gitmeta.PublicationInputRequest) (gitmeta.PublicationInputObservation, error) {
	commit := g.heads[req.Directory]
	input := gitmeta.Revision{Commit: commit, Tree: g.trees[commit], RetainedRef: req.Ref + "/" + commit}
	relation := "amended or rewritten history"
	changes := "fixture committed changes"
	if commit == req.Reviewed.Commit {
		input.RetainedRef, relation, changes = req.Reviewed.RetainedRef, "reviewed", ""
	} else if input.Tree == req.Reviewed.Tree {
		changes = "No tree differences; commit identity changed."
	}
	g.retained[input.RetainedRef] = input
	err := g.VerifyRevision(ctx, req.Directory, gitmeta.CheckoutIdentity{Commit: commit, Ref: "refs/heads/" + req.Branch}, input)
	return gitmeta.PublicationInputObservation{Revision: input, Relationship: relation, Changes: changes}, err
}

func (*memoryDispatchGit) PushTaskBranch(context.Context, string, string) error {
	return errors.New("unexpected delivery in review-only fixture")
}
func (*memoryDispatchGit) PublishedRevision(context.Context, string, string) (gitmeta.Revision, error) {
	return gitmeta.Revision{}, errors.New("unexpected remote observation in review-only fixture")
}

func (*memoryDispatchGit) ObservePublicHead(context.Context, string, string) (string, error) {
	return "", errors.New("unexpected publication observation")
}
func (*memoryDispatchGit) PackagePublicCommit(context.Context, gitmeta.PublicCommitRequest) (gitmeta.Revision, error) {
	return gitmeta.Revision{}, errors.New("unexpected public packaging")
}
func (*memoryDispatchGit) PushPublicCommit(context.Context, gitmeta.PublicCommitRequest, gitmeta.Revision) error {
	return errors.New("unexpected publication push")
}

func (*memoryDispatchGit) RetainPublicationInput(context.Context, gitmeta.PublicCommitRequest) error {
	return errors.New("unexpected publication retention")
}
func (*memoryDispatchGit) InspectPublicationCheckout(context.Context, string, string) (gitmeta.Revision, error) {
	return gitmeta.Revision{}, errors.New("unexpected public checkout inspection")
}
func (*memoryDispatchGit) InspectPublicationRecovery(context.Context, gitmeta.PublicCommitRequest) (gitmeta.PublicationRecovery, error) {
	return gitmeta.PublicationRecovery{}, errors.New("unexpected publication recovery")
}
func (*memoryDispatchGit) RestorePublicationInput(context.Context, gitmeta.PublicCommitRequest, gitmeta.PublicationRecovery) error {
	return errors.New("unexpected publication restore")
}
func (*memoryDispatchGit) ReleasePrivatePublicationRefs(context.Context, string, []string) error {
	return errors.New("unexpected private ref cleanup")
}
