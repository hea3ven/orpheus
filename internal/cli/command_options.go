package cli

import (
	"cmp"
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/doctor"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/tasksource/beads"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// CommandOptions supplies invocation inputs and external collaborators.
// The zero value uses the process environment and production adapters.
// Registry and task-state stores are always constructed by the CLI.
type CommandOptions struct {
	// Paths overrides XDG resolution. Supply a value constructed by state.
	Paths *state.Paths
	// Environment replaces, rather than extends, the process environment.
	// Nil uses the process environment; an empty map provides no inherited values.
	// The selected Paths always determine the XDG roots passed to children.
	Environment map[string]string
	// AgentWorkingDirectory overrides current-directory discovery for agent commands.
	// Empty uses the process working directory.
	AgentWorkingDirectory string
	// TaskWorkingDirectory overrides current-directory discovery for task creation and shell completion.
	// Empty uses the process working directory.
	TaskWorkingDirectory string
	Dependencies         Dependencies
}

// Dependencies supplies external effects used by CLI workflows. Nil fields use
// production adapters. Collaborators are shared by reference and must remain
// valid for the lifetime of commands constructed with them.
type Dependencies struct {
	RepositoryRemovalGit RepositoryRemovalGit
	// InspectWorktree reports whether a deterministic checkout path exists for cancellation.
	// It returns fs.ErrNotExist for an absent path.
	InspectWorktree func(string) error

	Terminal      TerminalCapabilities
	DoctorEffects doctor.Effects
	PRProvider    pullrequest.Provider
	SyncGit       branchsync.Git
	CleanupGit    tasktarget.CleanupGit
	ReviewEffects review.Effects

	FinalizationGit delivery.Git
	// DirectPublicationGit overrides direct Git effects. If nil, a FinalizationGit
	// that implements delivery.DirectGit is reused before selecting the local adapter.
	DirectPublicationGit delivery.DirectGit
	TaskBackendFactory   taskmodel.BackendFactory
	InspectGit           func(context.Context, string) (Inspection, error)
	InspectLocalBeads    func(string, ...slog.Attr) (beads.LocalInspection, error)
	InitializeBeads      func(string, string, ...slog.Attr) error
	InitializeGig        func(string, string) error
	AgentLauncher        agentexec.Launcher
	ReadAgentInputFile   func(string) ([]byte, error)
	DispatchGit          preparation.Git
	OutputGit            implementation.OutputGit
	AgentGit             agent.GitStateReader
	ReviewCandidateGit   review.ReviewCandidateGit
	ProcessProbe         phaseexec.ProcessProbe
	// CaptureUsage reads session usage for implementation, review, sync conflict resolution, and doctor recovery.
	CaptureUsage func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions
	// InspectResumeSession observes a prior session before preparing an implementation repair.
	InspectResumeSession agent.ResumeSessionInspector
	// CaptureExperiments resolves registered selections from the invocation's environment.
	CaptureExperiments func(lookup func(string) string) (map[string]string, error)
	// RandIntN overrides uniform random integer selection in [0, n) for default experiment assignment.
	RandIntN func(int) int
	// Now overrides the current UTC clock for time-windowed read commands.
	Now func() time.Time
}

func (o CommandOptions) resolvePaths() (state.Paths, error) {
	if o.Paths != nil {
		return *o.Paths, nil
	}
	if o.Environment != nil {
		return state.Resolve(state.ResolveOptions{HomeDir: o.Environment["HOME"], Env: o.Environment})
	}
	return state.ResolveFromEnvironment()
}

func (d Dependencies) doctorDependencies() doctor.Effects {
	effects := d.DoctorEffects
	if effects.CaptureUsage == nil {
		effects.CaptureUsage = d.CaptureUsage
	}
	return effects
}

func (d Dependencies) applyTo(invocation *invocationDependencies) {
	invocation.terminal = d.Terminal
	invocation.inspectWorktree = d.InspectWorktree
	invocation.doctorEffects = d.doctorDependencies()
	invocation.prProvider = d.PRProvider
	invocation.syncGit = cmp.Or(d.SyncGit, invocation.syncGit)
	invocation.cleanupGit = cmp.Or(d.CleanupGit, invocation.cleanupGit)
	invocation.repositoryRemovalGit = cmp.Or(d.RepositoryRemovalGit, invocation.repositoryRemovalGit)
	invocation.reviewEffects = d.ReviewEffects

	invocation.finalizationGit = cmp.Or[delivery.Git](d.FinalizationGit, localCheckout{})
	invocation.directPublicationGit = d.DirectPublicationGit
	if invocation.directPublicationGit == nil {
		direct, ok := invocation.finalizationGit.(delivery.DirectGit)
		if !ok {
			direct = localCheckout{}
		}
		invocation.directPublicationGit = direct
	}
	invocation.outputGit = cmp.Or(d.OutputGit, invocation.outputGit)
	if d.CaptureUsage != nil {
		invocation.captureUsage = d.CaptureUsage
	}
	if d.TaskBackendFactory != nil {
		invocation.taskBackendFactory = d.TaskBackendFactory
	}
	if d.InspectGit != nil {
		invocation.inspectGit = d.InspectGit
	}
	if d.InspectLocalBeads != nil {
		invocation.inspectLocalBeads = d.InspectLocalBeads
	}
	if d.InitializeBeads != nil {
		invocation.initializeBeads = d.InitializeBeads
	}
	if d.InitializeGig != nil {
		invocation.initializeGig = d.InitializeGig
	}
	if d.AgentLauncher != nil {
		invocation.agentLauncher = d.AgentLauncher
	}
	if d.DispatchGit != nil {
		invocation.dispatchGit = d.DispatchGit
	}
	if d.AgentGit != nil {
		invocation.agentGit = d.AgentGit
	}
	if d.ReviewCandidateGit != nil {
		invocation.reviewCandidateGit = d.ReviewCandidateGit
	}
	if d.ProcessProbe != nil {
		invocation.processProbe = d.ProcessProbe
	}
	if d.Now != nil {
		invocation.now = d.Now
	}
}

// TerminalCapabilities supplies invocation-scoped observations of attached I/O.
// Nil functions retain the OS terminal probes.
type TerminalCapabilities struct {
	InputIsTerminal  func(io.Reader) bool
	OutputIsTerminal func(io.Writer) bool
	OutputWidth      func(io.Writer) (int, bool)
	// WatchWidth observes the pane width if launched under watch.
	WatchWidth func() (int, bool)
	// FlushInput discards pending terminal input and reports whether it flushed.
	FlushInput func(io.Reader) (bool, error)
	// AssessReview overrides the attached terminal browser, not the assessment save.
	AssessReview func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error)
}

func (t TerminalCapabilities) withDefaults() TerminalCapabilities {
	if t.InputIsTerminal == nil {
		t.InputIsTerminal = readerIsTerminal
	}
	if t.OutputIsTerminal == nil {
		t.OutputIsTerminal = writerIsTerminal
	}
	if t.OutputWidth == nil {
		t.OutputWidth = interactiveTerminalWidth
	}
	if t.WatchWidth == nil {
		t.WatchWidth = watchTerminalWidth
	}
	if t.FlushInput == nil {
		t.FlushInput = flushTerminalInput
	}
	return t
}
