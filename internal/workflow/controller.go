package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// Controller drives the persisted phase and applies its typed transitions.
// Each driver owns its sequence of operations; inspection does not select work.
type Controller struct {
	ReviewLifecycleService
	Delivery                   DeliveryService
	FinalizationBackendFactory func(task.RepositorySource) (finalization.Backend, error)
	CleanupGit                 finalization.ClosedTaskWorktreeGit
	CaptureExperiments         func() (map[string]string, error)
}

// AdvanceOptions contains operator choices, not a preselected workflow action.
// Applicability is validated once, against the invocation's initial work.
type AdvanceOptions struct {
	TaskID       string
	AgentName    string
	PipelineName string
	RepoRootMode bool
}

// ImplementationResult reports completion at an exact implementation owner.
type ImplementationResult struct {
	Owner     work.AttemptRef
	Completed bool
}

// AdvanceResult supplies semantic outcomes for frontend rendering.
type AdvanceResult struct {
	Route          TaskRunRoute
	Review         *ReviewLifecycleOutcome
	Delivery       *PublicationResult
	Finalization   *finalization.Outcome
	Implementation *ImplementationResult
	Inspection     phaseexec.AttachedExecutionInspection
	View           View
}

// advanceInvocation retains operator choices across phases, not a workflow cursor.
type advanceInvocation struct {
	options      AdvanceOptions
	base         ReviewContext
	agentName    string
	pipelineName string
	result       AdvanceResult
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
	base, err := s.resolveReviewTask(ctx, opts.TaskID)
	if err != nil {
		return AdvanceResult{}, err
	}
	runner := s.reviewRunner(base.RepoID(), base.TaskID())
	current, err := runner.Load(ctx)
	if err != nil {
		return AdvanceResult{}, err
	}
	if err := checkRunSource(base.Task, current); err != nil {
		return AdvanceResult{}, err
	}
	inv := advanceInvocation{options: opts, base: base, agentName: strings.TrimSpace(opts.AgentName), pipelineName: strings.TrimSpace(opts.PipelineName)}
	err = s.advance(ctx, runner, current, &inv)
	return s.inspectAdvanceResult(ctx, opts.TaskID, inv.result, err)
}

func (s Controller) advance(ctx context.Context, runner phaseexec.Runner, current work.State, inv *advanceInvocation) (err error) {
	var finalizing bool
	defer func() {
		if err != nil && finalizing {
			err = fmt.Errorf("task %s: delivery verified; use `orpheus task sync %s` to resume finalization: %w", inv.base.TaskID(), inv.base.TaskID(), err)
		}
	}()

	_, finalizing = current.ActiveWorkflow().LastPhase().(*work.FinalizationPhase)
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
			current, err = execute(ctx, current, op)
			continue
		}
		if _, ok := selected.Input(); ok {
			return s.Delivery.reportSnapshot(inv.base.Task, current, inv.result.Review == nil)
		}
		outcome, ok := selected.Outcome()
		if !ok {
			return errors.New("phase returned no operation, input or outcome")
		}
		if delivered, ok := outcome.(publicationDelivered); ok {
			_, finalizing = delivered.Outcome.(delivery.DirectDelivered)
		}
		driver, err = s.transition(ctx, current, inv, outcome)
		if driver.next == nil {
			return err
		}
	}
	return err
}

// driverFor selects ongoing work by persisted phase. Successor admission is
// explicit transition work; it does not change the persisted phase on its own.
func (s Controller) driverFor(current work.State, inv *advanceInvocation) (phaseDriver, error) {
	if len(current.Workflows) == 0 && importedPR(inv.base.Task) != "" {
		return s.stoppedDriver(inv), validateFixedWorkOptions(inv.base.TaskID(), inv.options, false)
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
		return s.publicationDriver(inv.base)
	case *work.FinalizationPhase:
		if err := validateFixedWorkOptions(inv.base.TaskID(), inv.options, false); err != nil {
			return phaseDriver{}, err
		}
		return s.finalizationDriver(inv.base, true)
	case *work.ExternalReviewPhase:
		if err := validateFixedWorkOptions(inv.base.TaskID(), inv.options, false); err != nil {
			return phaseDriver{}, err
		}
		if phase.Outcome != nil && phase.Outcome.State == work.PRClosedUnmerged {
			return phaseDriver{}, errors.New(prClosedUnmergedAdvice)
		}
		return s.stoppedDriver(inv), nil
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

func (s Controller) stoppedDriver(inv *advanceInvocation) phaseDriver {
	return phaseDriver{next: func(context.Context, work.State) (phaseSelection, error) {
		return s.stopWithProgress(inv)
	}}
}

func (s Controller) stopWithProgress(inv *advanceInvocation) (phaseSelection, error) {
	return endPhase(phaseStopped{}), s.notify(inv.base.RepoID(), inv.base.Task, true, nil)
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
		base, err := s.resolveReviewTask(ctx, inv.base.TaskID())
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
	case workflowFinalized:
		inv.result.Finalization = &outcome.Outcome
		return phaseDriver{}, nil
	default:
		return phaseDriver{}, fmt.Errorf("unsupported workflow outcome %T", outcome)
	}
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
	if inspectErr != nil && (result.Delivery != nil || result.Finalization != nil) {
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
