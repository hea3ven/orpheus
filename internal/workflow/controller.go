package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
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
// progression across implementation, review, publication, and finalization.
type ControllerBackend interface {
	implementation.DispatchBackend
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

// AdvanceOptions contains operator choices, not a preselected workflow action.
// Applicability is validated once, against the invocation's initial work.
type AdvanceOptions struct {
	TaskID             string
	AgentName          string
	PipelineName       string
	RepoRootMode       bool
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

// advanceInvocation retains operator choices across phases, not a workflow cursor.
type advanceInvocation struct {
	options            AdvanceOptions
	base               ReviewContext
	agentName          string
	pipelineName       string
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
	inv := advanceInvocation{
		options:            opts,
		base:               base,
		agentName:          strings.TrimSpace(opts.AgentName),
		pipelineName:       strings.TrimSpace(opts.PipelineName),
		branchUpdatePolicy: policy,
	}
	err = s.advance(ctx, runner, current, &inv)
	return s.inspectAdvanceResult(ctx, opts.TaskID, inv.result, err)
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
	if len(current.Workflows) == 0 {
		if url := unexpectedPRURL(inv.base.Task); url != "" {
			return phaseDriver{}, errors.New(unexpectedPRURLAdvice(url))
		}
	}
	if _, ok := latestWorkflow(&current).LastPhase().(*work.FinalizationPhase); ok {
		if err := validateFixedWorkOptions(inv.base.TaskID(), inv.options, false); err != nil {
			return phaseDriver{}, err
		}
		return s.finalizationDriver(inv, true)
	}
	switch phase := current.ActiveWorkflow().LastPhase().(type) {
	case nil, *work.PreparationPhase:
		return s.implementationEntry(inv, nil)
	case *work.ImplementationPhase:
		return implementationDriver(implementation.NewPhase(s.implementationOptions(inv))), nil
	case *work.ReviewPhase:
		return reviewDriver(inv.base, s.reviewPhase(inv, nil)), nil
	case *work.PublicationPhase:
		if err := validateFixedWorkOptions(inv.base.TaskID(), inv.options, false); err != nil {
			return phaseDriver{}, err
		}
		if _, direct := phase.Delivery.(*work.DirectDelivery); direct {
			return s.finalizationDriver(inv, true)
		}
		return s.publicationDriver(inv.base)
	case *work.ExternalReviewPhase:
		if err := validateFixedWorkOptions(inv.base.TaskID(), inv.options, false); err != nil {
			return phaseDriver{}, err
		}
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
	case checkoutRequested:
		return s.preparationDriver(current, inv, outcome)
	case implementationRetry:
		return s.retryImplementation(inv, outcome.RetryRequested)
	case repairRequested:
		prior := ReviewAttemptContext{ReviewContext: inv.base, Review: outcome.Review}
		if err := s.Frontend.AutonomousFollowUp(prior, prior.Review.Attempt, outcome.FollowUp.FindingIndexes); err != nil {
			return phaseDriver{}, err
		}
		return s.implementationEntry(inv, &outcome.FollowUp)
	case implementationCaptured:
		// Preparation may have activated the source since the invocation began.
		base, err := s.resolveTask(ctx, inv.base.TaskID(), "task run", true)
		if err != nil {
			return phaseDriver{}, err
		}
		inv.base = base
		return reviewDriver(base, s.reviewPhase(inv, &outcome.owner)), nil
	case implementationReady:
		outcome.phase.UseCheckout(outcome.Setup)
		return implementationDriver(outcome.phase), nil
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

func validateFixedWorkOptions(taskID string, opts AdvanceOptions, reviewControls bool) error {
	if opts.RepoRootMode {
		return fmt.Errorf("task run %s: --repo-root only applies when launching implementation work", taskID)
	}
	if reviewControls {
		return nil
	}
	if strings.TrimSpace(opts.AgentName) != "" {
		return fmt.Errorf("task run %s: --agent cannot affect the selected workflow path", taskID)
	}
	if strings.TrimSpace(opts.PipelineName) != "" {
		return fmt.Errorf("task run %s: --pipeline cannot affect the selected workflow path", taskID)
	}
	return nil
}
