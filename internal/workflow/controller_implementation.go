package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/workflow/review"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
)

func (s ReviewLifecycleService) outputService() implementation.Service {
	return implementation.Service{Paths: s.Paths, Store: s.WorkStore, Git: s.OutputGit, Logger: s.Logger}
}

func (s Controller) advanceImplementation(ctx context.Context, inv *advanceInvocation, view taskstate.TaskState, route TaskRunRoute, repair *review.RepairNeeded, result *AdvanceResult) (bool, error) {
	var current ReviewAttemptContext
	var followUp *taskstate.ReviewFollowUp
	if repair != nil {
		current = ReviewAttemptContext{ReviewContext: inv.base, Review: repair.Review}
		followUp = &repair.FollowUp
		if err := s.Frontend.AutonomousFollowUp(current, current.Review.Attempt, followUp.FindingIndexes); err != nil {
			return true, err
		}
	} else if route.Action == TaskRunActionTargetedRepair {
		// The previous transition already admitted this repair. Implementation
		// retries its retained targets without consuming another Review decision.
		latest, _ := taskstate.LatestReview(view)
		if _, err := review.ResolvePausedTaskReviewPipeline(s.Paths, inv.base.Source.Repository, latest, inv.pipelineName); err != nil {
			return true, err
		}
		current = ReviewAttemptContext{ReviewContext: inv.base, Review: latest}
	}
	if route.Action == TaskRunActionTargetedRepair {
		inv.pipelineName = ""
	}
	finished, err := s.runImplementation(ctx, inv, route, followUp)
	if err != nil {
		return true, err
	}
	result.Implementation = &ImplementationResult{Owner: finished.Start.Attempt.Address, Completed: finished.Completed}
	inv.agentName = finished.Start.Attempt.Execution.Agent
	if !finished.Completed {
		if route.Action == TaskRunActionTargetedRepair {
			if err := s.Frontend.FollowUpRunIncomplete(current, finished.Start.Attempt.Attempt); err != nil {
				return true, err
			}
			outcome := ReviewLifecycleOutcome{Kind: ReviewLifecycleOutcomeBlocked, Context: current}
			result.Review = &outcome
		}
		return true, nil
	}
	// The next controller turn finishes implementation before admitting review.
	return false, nil
}

func (s Controller) finishImplementation(ctx context.Context, inv *advanceInvocation, route TaskRunRoute) (bool, error) {
	if route.Owner == nil {
		return true, errors.New("implementation capture requires its phase owner")
	}
	if err := s.notify(inv.base.RepoID(), inv.base.Task, false, &StepView{Name: "record-revision", Kind: "system", Attempt: 1}); err != nil {
		return true, err
	}
	_, err := s.outputService().Capture(ctx, *route.Owner)
	return false, err
}

func (s Controller) runImplementation(ctx context.Context, inv *advanceInvocation, route TaskRunRoute, followUp *taskstate.ReviewFollowUp) (implementation.ExecutionFinished, error) {
	backend, err := s.BackendFactory(inv.base.Source)
	if err != nil {
		return implementation.ExecutionFinished{}, err
	}
	runner := s.reviewRunner(inv.base.RepoID(), inv.base.TaskID())
	current, err := runner.Load(ctx)
	if err != nil {
		return implementation.ExecutionFinished{}, err
	}
	phase := implementation.Dispatch{Paths: s.Paths, Parents: s.Parents, Logger: s.Logger, UsageCaptureEnv: s.UsageCaptureEnv, InspectResumeSession: s.InspectResumeSession, Run: s.AgentRunner.RunImplementation, BeforeRun: func() error { return s.notifyImplementation(inv.base) }, Results: phaseexec.AgentResults{Commit: runner.Commit}}
	intent := implementation.DispatchIntent{Start: implementation.DispatchStartOptions{TaskID: inv.base.TaskID(), Source: inv.base.Source, Backend: backend, Task: inv.base.Task, AgentName: inv.agentName, RepoRootMode: inv.options.RepoRootMode && route.Action == TaskRunActionStartImplementation, CheckInvocation: implementationAdmission(&route), ReviewFollowUp: followUp}}
	for {
		selected, err := phase.Next(current, intent)
		if err != nil {
			return implementation.ExecutionFinished{}, err
		}
		if op, ok := selected.Operation(); ok {
			current, err = runner.Execute(ctx, current, op)
			if err != nil {
				return implementation.ExecutionFinished{}, err
			}
			continue
		}
		outcome, _ := selected.Outcome()
		switch outcome := outcome.(type) {
		case implementation.ContextRequired:
			preparationPhase := preparation.Service{Paths: s.Paths, Repository: inv.base.Source.Repository, Task: outcome.Task, Git: s.DispatchGit, Backend: backend}
			for {
				selected, err := preparationPhase.Next(current, outcome.Intent)
				if err != nil {
					return implementation.ExecutionFinished{}, err
				}
				if op, ok := selected.Operation(); ok {
					current, err = runner.Execute(ctx, current, op)
					if err != nil {
						return implementation.ExecutionFinished{}, err
					}
					continue
				}
				established, _ := selected.Outcome()
				intent.Setup = &established.Setup
				break
			}
		case implementation.ExecutionFinished:
			return outcome, nil
		default:
			return implementation.ExecutionFinished{}, errors.New("unsupported implementation outcome")
		}
	}
}

// This check is workflow invocation policy, not implementation's target policy.
func implementationAdmission(expected *TaskRunRoute) func(task.Task, taskstate.TaskState) error {
	return func(item task.Task, view taskstate.TaskState) error {
		if err := CheckExpectedRoute(expected, item, view); err != nil {
			return err
		}
		if view.Work != nil && len(view.Work.Workflows) > 0 {
			route, err := SelectTaskRunRoute(item, view)
			if err != nil {
				return err
			}
			if route.Action != TaskRunActionStartImplementation && route.Action != TaskRunActionTargetedRepair {
				return fmt.Errorf("current phase selects %s, not implementation", route.Action)
			}
		}
		return nil
	}
}

func (s Controller) notifyImplementation(base ReviewContext) error {
	if s.Progress == nil {
		return nil
	}
	snapshot, err := s.RunStore.Load(base.RepoID(), base.TaskID())
	if err != nil {
		return err
	}
	view, err := InspectTask(base.Task, snapshot)
	if err != nil {
		return err
	}
	if view.PhaseAttempt == 1 {
		preparation := view
		preparation.Phase = PhasePreparation
		preparation.Owner = &work.AttemptRef{RepositoryID: base.RepoID(), TaskID: base.TaskID(), Workflow: view.Owner.Workflow, Phase: 0}
		preparation.Step = &StepView{Name: "prepare-workdir", Kind: "system", Attempt: 1}
		if err := s.Progress(Progress{View: preparation}); err != nil {
			return fmt.Errorf("%w: %w", ErrProgressUnavailable, err)
		}
	}
	return s.notify(base.RepoID(), base.Task, false, nil)
}
