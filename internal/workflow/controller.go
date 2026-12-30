package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/experimentcatalog"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// ControllerBackend is the task-source capability set required by workflow
// progression across preparation, implementation, review, publication, and finalization.
type ControllerBackend interface {
	preparation.Backend
	delivery.Backend
	finalization.Backend
	task.CreateMutator
}

// ControllerBackendFactory creates a workflow-capable backend for one repository.
type ControllerBackendFactory func(task.RepositorySource) (ControllerBackend, error)

// ControllerStore reads projected workflow history for controller views and batch discovery.
type ControllerStore interface {
	Load(repoID, taskID string) (taskstate.TaskState, error)
	LoadForInspection(repoID, taskID string, sourceTerminal bool) (taskstate.TaskState, error)
}

// Controller drives persisted workflow phases and applies their typed transitions.
// Each driver owns its sequence of operations; inspection does not select work.
type Controller struct {
	Paths          state.Paths
	Sources        []task.RepositorySource
	BackendFactory ControllerBackendFactory
	ScanFactory    task.BackendFactory
	RunStore       ControllerStore
	WorkStore      phaseexec.Store
	Reporter       progress.Reporter
	Logger         *slog.Logger
	ProcessProbe   phaseexec.ProcessProbe
	Parents        task.Getter
	DispatchGit    preparation.Git
	OutputGit      implementation.OutputGit
	CandidateGit   review.ReviewCandidateGit
	ReviewEffects  review.Effects

	AgentRunner          implementation.AgentRunner
	AgentLauncher        agentexec.Launcher
	Environment          map[string]string
	RandIntN             func(int) int
	UsageCaptureEnv      map[string]string
	InspectResumeSession agent.ResumeSessionInspector
	ReviewPresentation   review.Presentation
	PublicationPrompt    delivery.RecoveryPrompt
	PublicationGit       delivery.Git
	DirectGit            delivery.DirectGit
	ExternalReviewGit    branchsync.Git
	CleanupGit           tasktarget.CleanupGit
	ConflictResolver     branchsync.ConflictResolver
	PRProvider           pullrequest.Provider
}

// AdvanceOptions controls workflow progression without ephemeral setup overrides.
type AdvanceOptions struct {
	TaskID string
	// BatchSync limits progression to external review and pending finalization,
	// updating open PR branches only to resolve conflicts.
	BatchSync bool
}

// AdvanceResult reports the outcome of one workflow progression invocation.
type AdvanceResult struct {
	SyncSkipped bool
}

// advanceInvocation retains invocation-scoped context, not a workflow cursor.
type advanceInvocation struct {
	options AdvanceOptions
	base    resolvedTask
}

type phaseSelection = phaseexec.Selection[struct{}, phaseOutcome]

type phaseDriver struct {
	phase   progress.Phase
	next    func(context.Context, work.State) (phaseSelection, error)
	execute phaseExecute
}

type phaseExecute func(context.Context, work.State, phaseexec.Operation) (work.State, error)

type phaseOutcome interface{ phaseOutcome() }

type phaseStopped struct{}

func (phaseStopped) phaseOutcome() {}

func runPhase(op phaseexec.Operation) phaseSelection {
	return phaseexec.Run[struct{}, phaseOutcome](op)
}

func endPhase(outcome phaseOutcome) phaseSelection {
	return phaseexec.Return[struct{}](outcome)
}

// Advance drives one committed operation at a time until a phase stops,
// cannot continue safely, or reaches a delivery/closure boundary.
func (s Controller) Advance(ctx context.Context, opts AdvanceOptions) (AdvanceResult, error) {
	base, err := s.resolveTask(ctx, opts.TaskID, "task run", false)
	if err != nil {
		return AdvanceResult{}, err
	}
	ctx = gitmeta.ContextWithLogger(ctx, logging.ForTask(s.Logger, base.RepoID(), base.TaskID()))
	if opts.BatchSync && !isSyncRunnableTask(base.Task) {
		return AdvanceResult{SyncSkipped: true}, nil
	}
	if base.Task.IssueType == task.IssueTypeEpic {
		return AdvanceResult{}, fmt.Errorf("task run %s: epics cannot be run; use `orpheus task start %s` to activate an epic and `orpheus task run <child-task-id>` to run a child task", base.TaskID(), base.TaskID())
	}
	if base.Task.Status == task.StatusCancelled {
		return AdvanceResult{}, fmt.Errorf("task run %s: task is %s", base.TaskID(), base.Task.Status)
	}
	runner := s.runner(base.RepoID(), base.TaskID())
	current, err := runner.Load(ctx)
	if err != nil {
		return AdvanceResult{}, err
	}
	if opts.BatchSync && !syncPending(base.Task, &current, base.Source.Repository.Path) {
		return AdvanceResult{SyncSkipped: true}, nil
	}
	if base.Task.Status == task.StatusClosed && !closedTaskCanAdvance(current, base.Source.Repository.Path) {
		return AdvanceResult{}, fmt.Errorf("task run %s: task is %s", base.TaskID(), base.Task.Status)
	}
	if err := checkRunSource(base.Task, current); err != nil {
		return AdvanceResult{}, err
	}
	if len(current.Workflows) == 0 {
		current, err = s.autoStartTask(ctx, runner, base, current)
		if err != nil {
			return AdvanceResult{}, err
		}
	} else if w := current.ActiveWorkflow(); w != nil && w.Context() == nil && w.ResetRequestedAt == nil && base.Task.Status == task.StatusOpen {
		if err := s.validateInitialEligibility(ctx, base, "task run"); err != nil {
			return AdvanceResult{}, err
		}
	}
	if err := s.announceTask(base); err != nil {
		return AdvanceResult{}, err
	}
	inv := advanceInvocation{
		options: opts,
		base:    base,
	}
	return AdvanceResult{}, s.advance(ctx, runner, current, &inv)
}

// ErrProgressUnavailable means frontend output failed without answering a decision.
var ErrProgressUnavailable = errors.New("render workflow context")

func (s Controller) reporter() progress.Reporter {
	return progress.OrNop(s.Reporter)
}

func (s Controller) announceTask(base resolvedTask) error {
	if err := s.reporter().Task(progress.Task{ID: base.TaskID(), Title: base.Task.Title}); err != nil {
		return fmt.Errorf("%w: %w", ErrProgressUnavailable, err)
	}
	return nil
}

func (s Controller) announcePhase(phase progress.Phase) error {
	if err := s.reporter().Phase(phase); err != nil {
		return fmt.Errorf("%w: %w", ErrProgressUnavailable, err)
	}
	return nil
}

func (s Controller) autoStartTask(ctx context.Context, runner phaseexec.Runner, base resolvedTask, current work.State) (work.State, error) {
	if url := unexpectedPRURL(base.Task); url != "" {
		return work.State{}, errors.New(unexpectedPRURLAdvice(url))
	}
	var cfg work.WorkflowConfig
	switch base.Task.Status {
	case task.StatusOpen:
		if err := s.validateInitialEligibility(ctx, base, "task run"); err != nil {
			return work.State{}, err
		}
		cfg = work.WorkflowConfig{WorkDirectory: work.WorkDirectoryWorktree}
	case task.StatusInProgress:
		recorded, ok, err := preparation.RecordedMetadataTarget(base.Source.Repository, base.Task, s.Paths)
		if err != nil {
			return work.State{}, err
		}
		if !ok {
			return work.State{}, fmt.Errorf("task %s is in_progress but is not tied to the deterministic Orpheus branch/worktree: %s is missing; %s is missing", base.TaskID(), task.MetadataBranch, task.MetadataWorktree)
		}
		if recorded.Kind == tasktarget.TargetMainSolo {
			return work.State{}, errors.New("recorded repository-root context is on the default branch; preserve its files and repair the task context before dispatching on a task branch")
		}
		if recorded.Kind == tasktarget.TargetRepoRootTeam {
			cfg = work.WorkflowConfig{WorkDirectory: work.WorkDirectoryRepoRoot}
		} else {
			cfg = work.WorkflowConfig{WorkDirectory: work.WorkDirectoryWorktree}
		}
	default:
		return work.State{}, s.validateInitialEligibility(ctx, base, "task run")
	}
	return s.startWorkflow(ctx, runner, base, current, cfg, "task run")
}

func closedTaskCanAdvance(current work.State, repoPath string) bool {
	return finalization.Pending(current, repoPath) || externalreview.HasActiveSync(current)
}

func (s Controller) advance(ctx context.Context, runner phaseexec.Runner, current work.State, inv *advanceInvocation) (err error) {
	finalizing := isFinalizationStart(current)
	defer func() {
		if err != nil && finalizing {
			err = fmt.Errorf("task %s: delivery verified; use `orpheus task run %s` to resume finalization: %w", inv.base.TaskID(), inv.base.TaskID(), err)
		}
	}()

	driver, err := s.driverFor(current, inv)
	for err == nil && driver.next != nil {
		if err = s.announcePhase(driver.phase); err != nil {
			return err
		}
		var outcome phaseOutcome
		current, outcome, err = driver.run(ctx, runner, current)
		if err != nil {
			return err
		}
		switch delivered := outcome.(type) {
		case publicationDelivered:
			_, finalizing = delivered.Outcome.(delivery.DirectDelivered)
		case externalReviewMerged:
			finalizing = true
		}
		driver, err = s.transition(ctx, current, inv, outcome)
	}
	return err
}

func (d phaseDriver) run(
	ctx context.Context,
	runner phaseexec.Runner,
	current work.State,
) (work.State, phaseOutcome, error) {
	execute := d.execute
	if execute == nil {
		execute = runner.Execute
	}
	for {
		selected, err := d.next(ctx, current)
		if err != nil {
			return current, nil, err
		}
		if op, ok := selected.Operation(); ok {
			saved, err := execute(ctx, current, op)
			if err != nil {
				return saved, nil, err
			}
			current = saved
			continue
		}
		outcome, ok := selected.Outcome()
		if !ok {
			return current, nil, errors.New("phase returned no operation or outcome")
		}
		return current, outcome, nil
	}
}

func latestWorkflow(current *work.State) *work.Workflow {
	if current == nil || len(current.Workflows) == 0 {
		return nil
	}
	return &current.Workflows[len(current.Workflows)-1]
}

func isFinalizationStart(current work.State) bool {
	switch phase := latestWorkflow(&current).LastPhase().(type) {
	case *work.FinalizationPhase:
		return true
	case *work.PublicationPhase:
		_, direct := phase.Delivery.(*work.DirectDelivery)
		return direct
	default:
		return false
	}
}

// driverFor selects ongoing work by persisted phase. Successor admission is
// explicit transition work; it does not change the persisted phase on its own.
func (s Controller) driverFor(current work.State, inv *advanceInvocation) (phaseDriver, error) {
	if _, ok := latestWorkflow(&current).LastPhase().(*work.FinalizationPhase); ok {
		return s.finalizationDriver(inv, true, false)
	}
	w := current.ActiveWorkflow()
	if w == nil {
		return phaseDriver{}, errors.New("task has no active workflow")
	}
	if w.Context() == nil {
		_, resumed := w.LastPhase().(*work.PreparationPhase)
		return s.preparationDriver(inv, resumed)
	}
	switch phase := w.LastPhase().(type) {
	case nil, *work.PreparationPhase:
		_, resumed := phase.(*work.PreparationPhase)
		return s.preparationDriver(inv, resumed)
	case *work.ImplementationPhase:
		return implementationDriver(implementation.NewPhase(s.implementationOptions(inv)), true), nil
	case *work.ReviewPhase:
		return reviewDriver(s.reviewPhase(inv, nil), true), nil
	case *work.PublicationPhase:
		if _, direct := phase.Delivery.(*work.DirectDelivery); direct {
			return s.finalizationDriver(inv, false, false)
		}
		return s.publicationDriver(inv.base)
	case *work.ExternalReviewPhase:
		return s.externalReviewDriver(inv), nil
	default:
		return phaseDriver{}, errors.New("unsupported workflow phase")
	}
}

func (s Controller) captureExperiments() (map[string]string, error) {
	return experimentcatalog.Capture(func(name string) string { return s.Environment[name] }, s.RandIntN)
}

// transition selects the next driver; only the main loop executes operations.
func (s Controller) transition(ctx context.Context, current work.State, inv *advanceInvocation, outcome phaseOutcome) (phaseDriver, error) {
	switch outcome := outcome.(type) {
	case phaseStopped:
		return phaseDriver{}, nil
	case preparationCompleted:
		return s.implementationEntry(ctx, inv, nil, outcome.Setup, false)
	case implementationRetry:
		return s.retryImplementation(ctx, current, inv, outcome.RetryRequested)
	case repairRequested:
		setup := preparation.SetupFromContext(*current.ActiveWorkflow().Context(), preparation.TaskWorktreeLifecycleReused)
		return s.implementationEntry(ctx, inv, &outcome.FollowUp, setup, !outcome.PipelineRanThisInvocation)
	case implementationCaptured:
		base, err := s.resolveTask(ctx, inv.base.TaskID(), "task run", true)
		if err != nil {
			return phaseDriver{}, err
		}
		inv.base = base
		return reviewDriver(s.reviewPhase(inv, &outcome.owner), false), nil
	case publicationReady:
		return s.enterPublication(inv, outcome.review)
	case publicationDelivered:
		return s.completeDelivery(inv, outcome.Outcome)
	case externalReviewMerged:
		return s.finalizationDriver(inv, false, true)
	default:
		return phaseDriver{}, fmt.Errorf("unsupported workflow outcome %T", outcome)
	}
}

func (opts AdvanceOptions) gitBranchUpdatePolicy() branchsync.TaskBranchUpdatePolicy {
	if opts.BatchSync {
		return branchsync.TaskBranchUpdateConflictsOnly
	}
	return branchsync.TaskBranchUpdateAlways
}

func checkRunSource(item task.Task, current work.State) error {
	if len(current.Workflows) > 0 && item.Status != task.StatusOpen && item.Status != task.StatusInProgress && item.Status != task.StatusClosed {
		status := strings.TrimSpace(string(item.Status))
		if status == "" {
			status = "-"
		}
		return fmt.Errorf("task %s is not eligible for dispatch: status %s is not open or Orpheus-owned in_progress", item.ID, status)
	}
	if item.Status != task.StatusOpen {
		return nil
	}
	view, err := taskstate.Project(current)
	if err != nil {
		return err
	}
	if advice := sourceWorkAdvice(item, view); advice != "" {
		return errors.New(advice)
	}
	return nil
}
