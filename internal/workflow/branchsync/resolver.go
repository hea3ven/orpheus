package branchsync

import (
	"context"
	"io"
	"log/slog"
	"sync"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// Presentation supplies frontend-owned streams, output routing, and usage
// warnings for conflict-resolution agents without exposing execution or
// persistence.
type Presentation struct {
	Stdout io.Writer
	Stderr io.Writer

	OpenOutput           func() phaseexec.ProcessOutput
	ReportAmbiguousUsage func(string, taskstate.RecordRunUsageOptions)
}

func (p Presentation) openOutput() phaseexec.ProcessOutput {
	if p.OpenOutput != nil {
		return p.OpenOutput()
	}
	return phaseexec.ProcessOutput{Stdout: p.Stdout, Stderr: p.Stderr}
}

// ConflictResolver prepares and executes conflict-resolution agents directly
// using Orpheus's agent configuration, attached launcher, and frontend
// presentation.
type ConflictResolver struct {
	Paths            state.Paths
	Launcher         agentexec.Launcher
	UsageEnvironment map[string]string
	CaptureUsage     func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions
	Presentation     Presentation
	Logger           *slog.Logger
}

// ConflictResolutionPreparation identifies the repository, task, checkout, and
// conflicted files for one fresh sync-conflict resolution launch.
type ConflictResolutionPreparation struct {
	RepoID        string
	TaskID        string
	Branch        string
	Worktree      string
	ConflictFiles []string
}

// PreparedConflictResolution holds a selected conflict-resolution agent
// between workflow reservation and attached execution.
type PreparedConflictResolution struct {
	prepared agent.PreparedExecution
	workdir  string
	branch   string
}

// Execution returns the selected agent execution facts for the owning phase to
// persist before launch. Callers assign the attempt address, start time, and
// supervisor identity.
func (p PreparedConflictResolution) Execution() taskstate.AgentExecution {
	return p.prepared.Execution()
}

// ConflictResolutionExecution pairs the observed resolver result with
// package-owned teardown that finalizes the frontend's live output display and
// releases deferred diagnostics once verification settles.
type ConflictResolutionExecution struct {
	Result       agent.ExecutionResult
	finishOutput func(phaseexec.OutputDisposition)
}

// Prepare resolves the configured conflict-resolution agent profile and fresh
// session for one conflicted branch repair.
func (r ConflictResolver) Prepare(opts ConflictResolutionPreparation) (PreparedConflictResolution, error) {
	agentConfig, err := agent.LoadConfig(r.Paths)
	if err != nil {
		return PreparedConflictResolution{}, err
	}
	prepared, err := agent.PrepareConflictResolution(agentConfig, agent.ConflictResolutionPreparation{
		Paths:  r.Paths,
		RepoID: opts.RepoID,
		TaskID: opts.TaskID,
		Files:  opts.ConflictFiles,
	})
	if err != nil {
		return PreparedConflictResolution{}, err
	}
	return PreparedConflictResolution{
		prepared: prepared,
		workdir:  opts.Worktree,
		branch:   opts.Branch,
	}, nil
}

// Execute launches a prepared conflict-resolution agent attached to its
// persisted attempt identity and synchronous child PID recorder.
func (r ConflictResolver) Execute(
	ctx context.Context,
	prepared PreparedConflictResolution,
	execution taskstate.AgentExecution,
	recordChildPID func(work.AttemptRef, int) error,
) ConflictResolutionExecution {
	output := r.Presentation.openOutput()
	attached := phaseexec.AttachedAgents{
		Launcher:  r.Launcher,
		RecordPID: recordChildPID,
	}
	env := make(map[string]string, 2)
	r.Paths.PropagateEnvironment(env)
	usageEnv := r.UsageEnvironment
	if usageEnv == nil {
		usageEnv = agent.UsageCaptureEnvironment()
	}
	result := attached.Run(ctx, execution.Address, phaseexec.AgentRun{
		Prepared:         prepared.prepared,
		Execution:        execution,
		Workdir:          prepared.workdir,
		Branch:           prepared.branch,
		Environment:      env,
		Stdout:           output.Stdout,
		Stderr:           output.Stderr,
		UsageEnvironment: usageEnv,
		CaptureUsage:     r.CaptureUsage,
		Logger:           r.Logger,
	})
	var finishOnce sync.Once
	finish := func(disposition phaseexec.OutputDisposition) {
		finishOnce.Do(func() {
			output.Close(disposition)
			if r.Presentation.ReportAmbiguousUsage != nil {
				r.Presentation.ReportAmbiguousUsage(execution.Harness, result.Usage)
			}
		})
	}
	return ConflictResolutionExecution{Result: result, finishOutput: finish}
}
