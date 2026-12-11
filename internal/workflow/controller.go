package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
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
	Paths                state.Paths
	Sources              []task.RepositorySource
	BackendFactory       ControllerBackendFactory
	ScanFactory          task.BackendFactory
	RunStore             ControllerStore
	WorkStore            phaseexec.Store
	Progress             func(Progress) error
	Logger               *slog.Logger
	ProcessProbe         phaseexec.ProcessProbe
	Parents              task.Getter
	CaptureExperiments   func() (map[string]string, error)
	DispatchGit          preparation.Git
	OutputGit            implementation.OutputGit
	CandidateGit         review.ReviewCandidateGit
	ReviewEffects        review.Effects
	ReviewStatus         func(context.Context, string) (string, error)
	AgentRunner          implementation.AgentRunner
	AgentLauncher        agentexec.Launcher
	Environment          []string
	UsageCaptureEnv      map[string]string
	InspectResumeSession agent.ResumeSessionInspector
	Frontend             ReviewLifecycleFrontend
	PublicationGit       delivery.Git
	DirectGit            delivery.DirectGit
	ExternalReviewGit    externalreview.Git
	CleanupGit           finalization.ClosedTaskWorktreeGit
	ConflictResolver     phaseexec.ConflictResolver
	PRProvider           pullrequest.Provider
}

// BranchUpdatePolicy controls when ExternalReview updates an open PR branch.
type BranchUpdatePolicy string

const (
	// BranchUpdateAlways merges and pushes the integration destination into an open PR branch.
	BranchUpdateAlways BranchUpdatePolicy = "always"

	// BranchUpdateConflictsOnly updates an open PR branch only to resolve conflicts.
	BranchUpdateConflictsOnly BranchUpdatePolicy = "conflicts_only"
)

// AdvanceOptions controls workflow progression without ephemeral setup overrides.
type AdvanceOptions struct {
	TaskID             string
	BranchUpdatePolicy BranchUpdatePolicy
}

// ImplementationResult reports completion at an exact implementation owner.
type ImplementationResult struct {
	Owner     work.AttemptRef
	Completed bool
}

// ExternalReviewResult reports an open-PR or closed-task branch-sync recovery observation.
type ExternalReviewResult struct {
	TaskID     string
	PRURL      string
	Updated    bool
	Reconciled bool
	Reason     string
}

// AdvanceResult supplies semantic outcomes for frontend rendering.
type AdvanceResult struct {
	Route          TaskRunRoute
	Review         *ReviewLifecycleOutcome
	Delivery       *PublicationResult
	ExternalReview *ExternalReviewResult
	Finalization   *finalization.Outcome
	Implementation *ImplementationResult
	Inspection     phaseexec.AttachedExecutionInspection
	View           View
}

// advanceInvocation retains invocation-scoped context, not a workflow cursor.
type advanceInvocation struct {
	options            AdvanceOptions
	base               ReviewContext
	branchUpdatePolicy BranchUpdatePolicy
	result             AdvanceResult
}

type phaseSelection = phaseexec.Selection[delivery.Request, phaseOutcome]

type phaseDriver struct {
	next    func(context.Context, work.State) (phaseSelection, error)
	execute phaseExecute
}

type phaseExecute func(context.Context, work.State, phaseexec.Operation) (work.State, error)

type phaseOutcome interface{ phaseOutcome() }

type phaseStopped struct{}

func (phaseStopped) phaseOutcome() {}

func runPhase(op phaseexec.Operation) phaseSelection {
	return phaseexec.Run[delivery.Request, phaseOutcome](op)
}

func endPhase(outcome phaseOutcome) phaseSelection {
	return phaseexec.Return[delivery.Request](outcome)
}

// Advance drives one committed operation at a time until a phase requests
// input, cannot continue safely, or reaches a delivery/closure boundary.
func (s Controller) Advance(ctx context.Context, opts AdvanceOptions) (AdvanceResult, error) {
	ctx = gitmeta.ContextWithLogger(ctx, s.Logger)
	policy, err := resolveBranchUpdatePolicy(opts.BranchUpdatePolicy)
	if err != nil {
		return AdvanceResult{}, err
	}
	base, err := s.resolveTask(ctx, opts.TaskID, "task run", false)
	if err != nil {
		return AdvanceResult{}, err
	}
	if base.Task.Status == task.StatusCancelled {
		return AdvanceResult{}, fmt.Errorf("task run %s: task is %s", base.TaskID(), base.Task.Status)
	}
	runner := s.runner(base.RepoID(), base.TaskID())
	current, err := runner.Load(ctx)
	if err != nil {
		return AdvanceResult{}, err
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
			return s.inspectAdvanceResult(ctx, opts.TaskID, AdvanceResult{}, err)
		}
	} else if w := current.ActiveWorkflow(); w != nil && w.Context() == nil && w.ResetRequestedAt == nil && base.Task.Status == task.StatusOpen {
		if err := s.validateInitialEligibility(ctx, base, "task run"); err != nil {
			return s.inspectAdvanceResult(ctx, opts.TaskID, AdvanceResult{}, err)
		}
	}
	inv := advanceInvocation{
		options:            opts,
		base:               base,
		branchUpdatePolicy: policy,
	}
	err = s.advance(ctx, runner, current, &inv)
	return s.inspectAdvanceResult(ctx, opts.TaskID, inv.result, err)
}

func (s Controller) autoStartTask(ctx context.Context, runner phaseexec.Runner, base ReviewContext, current work.State) (work.State, error) {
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
	selections, err := s.captureExperiments()
	if err != nil {
		return work.State{}, err
	}
	return runner.Commit(ctx, func(snapshot *work.State) (bool, error) {
		if len(snapshot.Workflows) != 0 {
			return false, nil
		}
		if base.Task.Status == task.StatusOpen {
			if err := s.recheckInitialParent(ctx, base, "task run"); err != nil {
				return false, err
			}
		}
		snapshot.Workflows = append(snapshot.Workflows, work.Workflow{
			Config:      cfg,
			Experiments: selections,
		})
		return true, nil
	})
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
	for err == nil {
		selected, selectErr := driver.next(ctx, current)
		if selectErr != nil {
			return selectErr
		}
		if op, ok := selected.Operation(); ok {
			execute := driver.execute
			if execute == nil {
				execute = runner.Execute
			}
			saved, err := execute(ctx, current, op)
			if err != nil || inv.result.Finalization != nil {
				return err
			}
			current = saved
			continue
		}
		if _, ok := selected.Input(); ok {
			return s.notifySnapshot(inv.base.Task, current, inv.result.Review == nil, nil)
		}
		outcome, ok := selected.Outcome()
		if !ok {
			return errors.New("phase returned no operation, input or outcome")
		}
		switch delivered := outcome.(type) {
		case publicationDelivered:
			_, finalizing = delivered.Outcome.(delivery.DirectDelivered)
		case externalReviewMerged:
			finalizing = true
		}
		driver, err = s.transition(ctx, current, inv, outcome)
		if driver.next == nil {
			return err
		}
	}
	return err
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
		return s.finalizationDriver(inv, true)
	}
	w := current.ActiveWorkflow()
	if w == nil {
		return phaseDriver{}, errors.New("task has no active workflow")
	}
	if w.Context() == nil {
		return s.preparationDriver(inv, nil)
	}
	switch phase := w.LastPhase().(type) {
	case nil, *work.PreparationPhase:
		return s.preparationDriver(inv, nil)
	case *work.ImplementationPhase:
		return implementationDriver(implementation.NewPhase(s.implementationOptions(inv))), nil
	case *work.ReviewPhase:
		return reviewDriver(inv.base, s.reviewPhase(inv, nil)), nil
	case *work.PublicationPhase:
		if _, direct := phase.Delivery.(*work.DirectDelivery); direct {
			return s.finalizationDriver(inv, true)
		}
		return s.publicationDriver(inv.base)
	case *work.ExternalReviewPhase:
		return s.externalReviewDriver(inv), nil
	default:
		return phaseDriver{}, errors.New("unsupported workflow phase")
	}
}

func (s Controller) captureExperiments() (map[string]string, error) {
	if s.CaptureExperiments == nil {
		return nil, nil
	}
	return s.CaptureExperiments()
}

// transition selects the next driver; only the main loop executes operations.
func (s Controller) transition(ctx context.Context, current work.State, inv *advanceInvocation, outcome phaseOutcome) (phaseDriver, error) {
	switch outcome := outcome.(type) {
	case phaseStopped:
		return phaseDriver{}, nil
	case preparationCompleted:
		// Preparation may have activated the task source from open to in_progress.
		base, err := s.resolveTask(ctx, inv.base.TaskID(), "task run", true)
		if err != nil {
			return phaseDriver{}, err
		}
		inv.base = base
		return s.implementationEntry(inv, outcome.followUp, outcome.Setup), nil
	case implementationRetry:
		return s.retryImplementation(current, inv, outcome.RetryRequested)
	case repairRequested:
		prior := ReviewAttemptContext{ReviewContext: inv.base, Review: outcome.Review}
		if err := s.Frontend.AutonomousFollowUp(prior, prior.Review.Attempt, outcome.FollowUp.FindingIndexes); err != nil {
			return phaseDriver{}, err
		}
		return s.preparationDriver(inv, &outcome.FollowUp)
	case implementationCaptured:
		base, err := s.resolveTask(ctx, inv.base.TaskID(), "task run", true)
		if err != nil {
			return phaseDriver{}, err
		}
		inv.base = base
		return reviewDriver(base, s.reviewPhase(inv, &outcome.owner)), nil
	case publicationReady:
		return s.enterPublication(inv, outcome.review)
	case publicationDelivered:
		return s.completeDelivery(current, inv, outcome.Outcome)
	case externalReviewMerged:
		return s.finalizationDriver(inv, false)
	default:
		return phaseDriver{}, fmt.Errorf("unsupported workflow outcome %T", outcome)
	}
}

func resolveBranchUpdatePolicy(policy BranchUpdatePolicy) (BranchUpdatePolicy, error) {
	if policy == "" {
		return BranchUpdateAlways, nil
	}
	switch policy {
	case BranchUpdateAlways, BranchUpdateConflictsOnly:
		return policy, nil
	default:
		return "", fmt.Errorf("unsupported sync branch update policy %q", policy)
	}
}

func gitBranchUpdatePolicy(policy BranchUpdatePolicy) gitmeta.TaskBranchUpdatePolicy {
	if policy == BranchUpdateConflictsOnly {
		return gitmeta.TaskBranchUpdateConflictsOnly
	}
	return gitmeta.TaskBranchUpdateAlways
}

func checkRunSource(item task.Task, current work.State) error {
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

func (s Controller) inspectAdvanceResult(ctx context.Context, taskID string, result AdvanceResult, advanceErr error) (AdvanceResult, error) {
	view, inspectErr := s.Inspect(ctx, taskID)
	result.View = view
	if inspectErr == nil {
		result.Route = view.Next
	}
	if advanceErr != nil {
		return result, advanceErr
	}
	if inspectErr != nil && (result.Delivery != nil || result.Finalization != nil || result.ExternalReview != nil) {
		return result, fmt.Errorf("inspect task %s after workflow progress: %w", taskID, inspectErr)
	}
	return result, inspectErr
}
