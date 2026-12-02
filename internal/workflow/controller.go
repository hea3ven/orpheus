package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// Controller owns built-in progression. Each phase handler performs only its
// selected work; progression follows committed state.
// No cursor or executable route is accepted from the caller or persisted.
type Controller struct {
	ReviewLifecycleService
	Delivery                   DeliveryService
	FinalizationBackendFactory func(task.RepositorySource) (finalization.Backend, error)
	CleanupGit                 finalization.ClosedTaskWorktreeGit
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

// advanceInvocation carries invocation policy and presentation context, never an
// authoritative position. Every iteration derives current work from storage.
type advanceInvocation struct {
	options      AdvanceOptions
	base         ReviewContext
	agentName    string
	pipelineName string
	lastReview   ReviewAttemptContext
	lastStatus   taskstate.ReviewStatus
}

// advanceSelection carries either the persisted state for the phase-driven slice
// or the route and effective admission mode for the remaining phases.
type advanceSelection struct {
	view       taskstate.TaskState
	delivery   *work.State // Non-nil when Publication or Finalization owns progression.
	route      TaskRunRoute
	reviewMode review.AdmissionMode
}

// Advance continues until work needs operator input, execution cannot safely
// proceed, or delivery/closure reaches a boundary.
// Reservation and result writes are protected; attached work releases the lock.
func (s Controller) Advance(ctx context.Context, opts AdvanceOptions) (AdvanceResult, error) {
	var result AdvanceResult
	base, err := s.resolveReviewTask(ctx, opts.TaskID)
	if err != nil {
		return result, err
	}
	prepared, err := s.prepareAdvance(ctx, base)
	if err != nil {
		return result, err
	}
	result.Inspection = prepared.Inspection
	if reviewStartupStopsForInspection(prepared.ReviewInspection) {
		latest, _ := taskstate.LatestReview(prepared.State)
		outcome := reviewLifecycleOutcome(ReviewAttemptContext{ReviewContext: base, Review: latest}, prepared.ReviewInspection)
		result.Review = &outcome
		return s.inspectAdvanceResult(ctx, opts.TaskID, result, nil)
	}
	invocation := advanceInvocation{options: opts, base: base, agentName: strings.TrimSpace(opts.AgentName), pipelineName: strings.TrimSpace(opts.PipelineName)}
	first := true
	for {
		if !first {
			invBase, err := s.resolveReviewTask(ctx, opts.TaskID)
			if err != nil {
				return result, err
			}
			invocation.base = invBase
		}
		var choices *AdvanceOptions
		if first {
			choices = &opts
		}
		selected, err := s.selectWork(ctx, invocation.base, choices)
		if err != nil {
			return result, err
		}
		if selected.delivery != nil {
			err := s.advanceDeliveryPhases(ctx, invocation.base, *selected.delivery, &result)
			return s.inspectAdvanceResult(ctx, opts.TaskID, result, err)
		}
		result.Route = selected.route
		first = false
		stop, err := s.advancePhase(ctx, &invocation, selected, &result)
		if err != nil || stop {
			return s.inspectAdvanceResult(ctx, opts.TaskID, result, err)
		}
	}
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

func (s Controller) selectWork(ctx context.Context, base ReviewContext, choices *AdvanceOptions) (advanceSelection, error) {
	var selected advanceSelection
	err := state.WithGlobalMutationLockLogger(ctx, s.Paths, "select workflow work", s.Logger, func() error {
		view, err := s.RunStore.Load(base.RepoID(), base.TaskID())
		if err != nil {
			return err
		}
		switch view.Work.ActiveWorkflow().LastPhase().(type) {
		case *work.PublicationPhase, *work.FinalizationPhase:
			if advice := sourceWorkAdvice(base.Task, view); advice != "" {
				return errors.New(advice)
			}
			selected.delivery = view.Work
			if choices != nil {
				return validateFixedWorkOptions(base.TaskID(), *choices, false)
			}
			return nil
		}
		route, err := SelectTaskRunRoute(base.Task, view)
		if err != nil {
			return err
		}
		selected = advanceSelection{view: view, route: route}
		validate := func(action TaskRunAction) error {
			if choices == nil {
				return nil
			}
			return validateAdvanceOptions(base.TaskID(), action, *choices)
		}
		if route.Action != TaskRunActionResumeReview && route.Action != TaskRunActionPreparePublication {
			return validate(route.Action)
		}
		runner := s.reviewRunner(base.RepoID(), base.TaskID())
		current, mode, err := review.ContinueHeld(ctx, runner, *view.Work, *route.Owner, s.CandidateGit, func(mode review.AdmissionMode) error {
			if mode == review.AdmissionReplacePausedCheck {
				return validate(TaskRunActionStartReview)
			}
			return validate(route.Action)
		})
		if err != nil {
			return err
		}
		selected.reviewMode = mode
		selected.view, err = taskstate.Project(current)
		if err != nil {
			return err
		}
		selected.route, err = SelectTaskRunRoute(base.Task, selected.view)
		return err
	})
	return selected, err
}

func (s Controller) advancePhase(ctx context.Context, inv *advanceInvocation, selected advanceSelection, result *AdvanceResult) (bool, error) {
	view, route := selected.view, selected.route
	switch route.Action {
	case TaskRunActionTargetedRepair:
		if _, reviewing := view.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase); reviewing {
			return s.advanceReviewRepair(ctx, inv, selected, result)
		}
		fallthrough
	case TaskRunActionStartImplementation:
		return s.advanceImplementation(ctx, inv, view, route, nil, result)
	case TaskRunActionFinishImplementation:
		return s.finishImplementation(ctx, inv, route)
	case TaskRunActionStartReview, TaskRunActionResumeReview, TaskRunActionRecoverReviewCheckout:
		return s.advanceReview(ctx, inv, selected, result)
	case TaskRunActionPreparePublication:
		return s.advancePublication(ctx, inv, route, result)
	case TaskRunActionNeedsAttention:
		return true, errors.New(route.Advice)
	case TaskRunActionImplementationActive, TaskRunActionReviewActive, TaskRunActionOpenPR, TaskRunActionRetryFinalization, TaskRunActionCompleted:
		return true, s.notify(inv.base.RepoID(), inv.base.Task, true, nil)
	default:
		return true, fmt.Errorf("unsupported workflow action %q", route.Action)
	}
}

func validateAdvanceOptions(taskID string, action TaskRunAction, opts AdvanceOptions) error {
	if action == TaskRunActionStartImplementation || action == TaskRunActionTargetedRepair {
		return nil
	}
	return validateFixedWorkOptions(taskID, opts, action == TaskRunActionStartReview || action == TaskRunActionFinishImplementation)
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

func (s Controller) prepareAdvance(ctx context.Context, base ReviewContext) (PreparedTaskRun, error) {
	if base.Task.Status == task.StatusOpen {
		snapshot, err := s.RunStore.Load(base.RepoID(), base.TaskID())
		if err != nil {
			return PreparedTaskRun{}, err
		}
		if advice := sourceWorkAdvice(base.Task, snapshot); advice != "" {
			return PreparedTaskRun{}, errors.New(advice)
		}
	}
	return reconcileTaskRun(ctx, PrepareTaskRunOptions{Runner: s.reviewRunner(base.RepoID(), base.TaskID()), Task: base.Task, Probe: s.ProcessProbe, Trigger: "task_run"})
}
