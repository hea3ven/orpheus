//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
)

type memoryTaskBackend struct {
	mu        sync.Mutex
	tasks     map[string]taskmodel.Task
	prefix    string
	nextID    int
	markError error
	markCalls []string
	listCalls int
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
	items := make([]taskmodel.Task, 0, len(b.tasks))
	for _, related := range b.tasks {
		items = append(items, related)
	}
	return taskWFDetail(item, items), nil
}

func (b *memoryTaskBackend) List(context.Context) ([]taskmodel.Task, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.listCalls++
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
	switch item.Status {
	case taskmodel.StatusOpen:
		if strings.TrimSpace(metadata.PRURL) != "" {
			return taskmodel.MutationConflictError{TaskID: taskID, Reason: "PR URL is already set"}
		}
		item.Status = taskmodel.StatusInProgress
		if item.Metadata == nil {
			item.Metadata = make(taskmodel.Metadata)
		}
		item.Metadata[taskmodel.MetadataBranch] = branch
		item.Metadata[taskmodel.MetadataWorktree] = worktree
		b.tasks[taskID] = item
		return nil
	case taskmodel.StatusInProgress:
		if metadata.HasBranch && strings.TrimSpace(metadata.Branch) == branch && metadata.HasWorktree && strings.TrimSpace(metadata.Worktree) != "" {
			if strings.TrimSpace(metadata.Worktree) != worktree {
				if item.Metadata == nil {
					item.Metadata = make(taskmodel.Metadata)
				}
				item.Metadata[taskmodel.MetadataWorktree] = worktree
				b.tasks[taskID] = item
			}
			return nil
		}
	}
	return taskmodel.MutationConflictError{TaskID: taskID, Reason: "task status or existing target prevents dispatch"}
}

func (b *memoryTaskBackend) Update(ctx context.Context, opts taskmodel.UpdateOptions) (taskmodel.Task, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return (&ownershipAuthoringBackend{tasks: b.tasks}).Update(ctx, opts)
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

func (b *memoryTaskBackend) Close(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.tasks[id]
	if !ok {
		return taskmodel.ErrNotFound
	}
	item.Status = taskmodel.StatusClosed
	b.tasks[id] = item
	return nil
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

type semanticAgentOutcome struct {
	runCommands           func(cli.CommandOptions) error
	editWorktree          func(dir string) error
	mutateCandidate       func()
	review                bool
	stdout, stderr        string
	findings              []taskstate.ReviewFinding // legacy fixture shorthand for a review thread and verdict
	verdict               string
	noVerdict             bool
	completion            *agent.CompleteOptions
	startFailure          error
	captureContext        bool
	readStdin             bool
	exitWithoutCompletion bool
	exitOffset            time.Duration
	err                   error
}

type semanticAgentLaunch struct {
	command     agentexec.Command
	dir         string
	environment map[string]string
	stdin       string
	hasStdin    bool
	exit        *agentexec.ProcessExit
	returned    bool
}

type semanticAgentLauncher struct {
	options     *cli.CommandOptions
	outcomes    []semanticAgentOutcome
	launches    []semanticAgentLaunch
	contexts    []string
	nextPID     int
	beforeStart func()
	afterStart  func() error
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
	launch := semanticAgentLaunch{command: command, dir: opts.Dir, environment: environment, hasStdin: opts.Stdin != nil}
	if outcome.readStdin && opts.Stdin != nil {
		data, err := io.ReadAll(opts.Stdin)
		if err != nil {
			return err
		}
		launch.stdin = string(data)
	}
	l.launches = append(l.launches, launch)
	launchIndex := len(l.launches) - 1
	if l.beforeStart != nil {
		l.beforeStart()
	}
	if outcome.startFailure != nil {
		l.launches[launchIndex].returned = true
		return outcome.startFailure
	}
	pid := l.nextPID
	defer func() {
		if opts.OnExit != nil {
			code := 0
			if runErr != nil {
				code = 1
				var exit interface{ ExitCode() int }
				if errors.As(runErr, &exit) {
					code = exit.ExitCode()
				}
			}
			exit := agentexec.ProcessExit{PID: pid, Code: code, At: time.Now().UTC().Add(outcome.exitOffset)}
			l.launches[launchIndex].exit = &exit
			opts.OnExit(exit)
		}
		l.launches[launchIndex].returned = true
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
	options := l.childOptions(opts.Dir, environment)
	if outcome.runCommands != nil {
		if err := outcome.runCommands(options); err != nil {
			return err
		}
	}
	if outcome.review && !outcome.noVerdict {
		verdict := outcome.verdict
		if verdict == "" {
			verdict = "approve"
		}
		for _, finding := range outcome.findings {
			if err := recordThreadFixture(options, finding.Title+"\n\n"+finding.Description); err != nil {
				return err
			}
			if finding.Type == taskstate.FindingTypeBlocking {
				verdict = "send-back"
			}
		}
		if _, err := agentSubcommand(options, "agent", "review", "verdict", verdict); err != nil {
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

func recordThreadFixture(options cli.CommandOptions, body string) error {
	options.Dependencies.ReadAgentInputFile = func(string) ([]byte, error) { return []byte(body), nil }
	_, err := agentSubcommand(options, "agent", "thread", "open", "--body-file", "/fixture/report/thread.md")
	return err
}
