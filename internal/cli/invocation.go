package cli

import (
	"cmp"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/tasksource/beads"
	"github.com/hea3ven/orpheus/internal/tasksource/gig"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

type invocationDependencies struct {
	paths          state.Paths
	logger         *slog.Logger
	environment    map[string]string
	agentCWD       string
	taskCWD        string
	registryStore  registry.Store
	taskStateStore taskstate.Store
	adapters       Dependencies
}

func newInvocationDependencies(command *cobra.Command, logger *slog.Logger, options CommandOptions) (*invocationDependencies, error) {
	ctx := command.Context()
	span := logging.Start(ctx, logger, "xdg path resolution",
		slog.String("component", "state"),
		slog.String("operation", "resolve_paths"),
	)
	paths, err := options.resolvePaths()
	if err != nil {
		span.FinishError(ctx, err)
		return nil, err
	}
	resolvedEnvironment := make(map[string]string, 2)
	paths.PropagateEnvironment(resolvedEnvironment)
	span.Finish(ctx, logging.StatusSuccess,
		slog.String("xdg_config_home", resolvedEnvironment["XDG_CONFIG_HOME"]),
		slog.String("xdg_data_home", resolvedEnvironment["XDG_DATA_HOME"]),
	)

	environment := options.Environment
	if environment == nil {
		environment = invocationEnvironmentSnapshot()
	}
	return newInvocationDependenciesWithPaths(paths, logger, environment, options), nil
}

func newInvocationDependenciesWithPaths(
	paths state.Paths,
	logger *slog.Logger,
	environment map[string]string,
	options CommandOptions,
) *invocationDependencies {
	environment = maps.Clone(environment)
	if environment == nil {
		environment = make(map[string]string)
	}
	paths.PropagateEnvironment(environment)
	return &invocationDependencies{
		paths:          paths,
		logger:         logger,
		environment:    environment,
		agentCWD:       options.AgentWorkingDirectory,
		taskCWD:        options.TaskWorkingDirectory,
		registryStore:  registry.NewStoreWithLogger(paths, logger),
		taskStateStore: taskstate.NewStoreWithLogger(paths, logger),
		adapters:       resolveDependencies(options.Dependencies, logger, environment),
	}
}

func resolveDependencies(overrides Dependencies, logger *slog.Logger, environment map[string]string) Dependencies {
	resolved := overrides
	resolved.Terminal = resolved.Terminal.withDefaults()
	resolveGitDependencies(&resolved)
	resolveTaskSourceDependencies(&resolved, logger, environment)
	resolveRuntimeDependencies(&resolved, logger, environment)
	return resolved
}

func resolveGitDependencies(d *Dependencies) {
	d.RepositoryRegistrationGit = cmp.Or[RepositoryRegistrationGit](d.RepositoryRegistrationGit, gitmeta.Commands{})
	d.RepositoryRemovalGit = cmp.Or[RepositoryRemovalGit](d.RepositoryRemovalGit, localCheckout{})
	d.SyncGit = cmp.Or[branchsync.Git](d.SyncGit, localCheckout{})
	d.CleanupGit = cmp.Or[tasktarget.CleanupGit](d.CleanupGit, localCheckout{})
	d.FinalizationGit = cmp.Or[delivery.Git](d.FinalizationGit, localCheckout{})
	if d.DirectPublicationGit == nil {
		if direct, ok := d.FinalizationGit.(delivery.DirectGit); ok {
			d.DirectPublicationGit = direct
		} else {
			d.DirectPublicationGit = localCheckout{}
		}
	}
	d.DispatchGit = cmp.Or[preparation.Git](d.DispatchGit, localCheckout{})
	d.OutputGit = cmp.Or[implementation.OutputGit](d.OutputGit, gitmeta.Commands{})
	d.AgentGit = cmp.Or[agent.GitStateReader](d.AgentGit, gitmeta.Commands{})
	d.ReviewCandidateGit = cmp.Or[review.ReviewCandidateGit](d.ReviewCandidateGit, gitmeta.Commands{})
}

func resolveTaskSourceDependencies(d *Dependencies, logger *slog.Logger, environment map[string]string) {
	if d.InitializeGig == nil {
		d.InitializeGig = gig.Initialize
	}
	if d.TaskBackendFactory == nil {
		d.TaskBackendFactory = defaultTaskBackendFactory(logger, environment)
	}
	if d.InspectLocalBeads == nil {
		d.InspectLocalBeads = defaultInspectLocalBeads(logger, environment)
	}
	if d.InitializeBeads == nil {
		d.InitializeBeads = defaultInitializeBeads(logger, environment)
	}
}

func resolveRuntimeDependencies(d *Dependencies, logger *slog.Logger, environment map[string]string) {
	if d.PRProvider == nil {
		d.PRProvider = pullrequest.GHProvider{Logger: logger, Environment: environmentEntries(environment)}
	}
	if d.AgentLauncher == nil {
		d.AgentLauncher = agentexec.AttachedLauncher{Environment: environmentEntries(environment)}
	}
	if d.ProcessProbe == nil {
		d.ProcessProbe = agentexec.ProbePID
	}
	if d.ReadAgentInputFile == nil {
		d.ReadAgentInputFile = os.ReadFile
	}
	if d.InspectWorktree == nil {
		d.InspectWorktree = func(path string) error {
			_, err := os.Lstat(path)
			return err
		}
	}
	if d.DoctorEffects.CaptureUsage == nil && d.CaptureUsage != nil {
		d.DoctorEffects.CaptureUsage = d.CaptureUsage
	}
	if d.CaptureUsage == nil {
		d.CaptureUsage = agent.CaptureUsage
	}
	if d.ReviewEffects.CaptureUsage == nil {
		d.ReviewEffects.CaptureUsage = d.CaptureUsage
	}
	if d.RandIntN == nil {
		d.RandIntN = rand.IntN
	}
	if d.Now == nil {
		d.Now = func() time.Time { return time.Now().UTC() }
	}
}

func defaultTaskBackendFactory(logger *slog.Logger, environment map[string]string) taskmodel.BackendFactory {
	return func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		switch source.Kind {
		case "gig":
			return gig.NewWithLogger(source, logger)
		case "", "beads":
			return beads.NewTaskBackendForSourceWithRunner(source, beads.CommandRunner{
				Logger:          logger,
				Environment:     environmentEntries(environment),
				DiagnosticAttrs: []slog.Attr{slog.String("repo_id", source.Repository.ID)},
			}, logger)
		default:
			return nil, fmt.Errorf("unsupported task source %q", source.Kind)
		}
	}
}

func defaultInspectLocalBeads(logger *slog.Logger, environment map[string]string) func(string, ...slog.Attr) (beads.LocalInspection, error) {
	return func(path string, attrs ...slog.Attr) (beads.LocalInspection, error) {
		runner := beads.NewInspectLocalRunner(logger, attrs...)
		if commandRunner, ok := runner.(beads.CommandRunner); ok {
			commandRunner.Environment = environmentEntries(environment)
			runner = commandRunner
		}
		return beads.InspectLocalWithRunner(path, runner)
	}
}

func defaultInitializeBeads(logger *slog.Logger, environment map[string]string) func(string, string, ...slog.Attr) error {
	return func(path string, prefix string, attrs ...slog.Attr) error {
		return beads.InitializeManagedWithRunner(path, prefix, beads.CommandRunner{
			Logger:          logger,
			DiagnosticAttrs: attrs,
			Environment:     environmentEntries(environment),
		})
	}
}

func invocationEnvironmentSnapshot() map[string]string {
	values := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	for key, value := range agent.UsageCaptureEnvironment() {
		values[key] = value
	}
	return values
}

func environmentEntries(values map[string]string) []string {
	entries := make([]string, 0, len(values))
	for key, value := range values {
		entries = append(entries, key+"="+value)
	}
	slices.Sort(entries)
	return entries
}

func stateEnvironment(paths state.Paths) map[string]string {
	environment := make(map[string]string, 2)
	paths.PropagateEnvironment(environment)
	return environment
}

func (d *invocationDependencies) environmentValue(name string) string {
	return d.environment[name]
}

func (d *invocationDependencies) noColor() bool {
	_, disabled := d.environment["NO_COLOR"]
	return disabled
}

func (d *invocationDependencies) taskWorkingDirectory() (string, error) {
	if cwd := strings.TrimSpace(d.taskCWD); cwd != "" {
		return cwd, nil
	}
	return os.Getwd()
}

func (d *invocationDependencies) usageCaptureEnvironment() map[string]string {
	values := make(map[string]string, 5)
	for _, key := range []string{"ANTIGRAVITY_CLI_DIR", "CODEX_HOME", "HOME", "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"} {
		if value, ok := d.environment[key]; ok {
			values[key] = value
		}
	}
	return values
}

func (o *rootOptions) invocation(command *cobra.Command) (*invocationDependencies, error) {
	if o.invocationDeps != nil {
		return o.invocationDeps, nil
	}
	deps, err := newInvocationDependencies(command, o.log(), o.commandOptions)
	if err != nil {
		return nil, err
	}
	o.invocationDeps = deps
	return deps, nil
}

// localCheckout combines Git with the ordinary path effects used by checkout operations.
type localCheckout struct {
	gitmeta.Commands
	tasktarget.Disk
}
