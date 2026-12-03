package workflow

import (
	"context"
	"errors"
	"fmt"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func (s DeliveryService) runner(repoID, taskID string) phaseexec.Runner {
	return phaseexec.Runner{Store: s.Store, Paths: s.Paths, RepositoryID: repoID, TaskID: taskID, Logger: s.Logger}
}

func (s DeliveryService) deliveryPhase(base ReviewContext, backend delivery.Backend, runner phaseexec.Runner) *delivery.Service {
	return &delivery.Service{Paths: runner.Paths, Source: base.Source, Task: base.Task, Backend: backend, Git: s.Git, DirectGit: s.DirectGit, ConflictResolver: s.ConflictResolver, ProcessProbe: s.ProcessProbe, PRProvider: s.PRProvider, Commit: runner.Commit}
}

type publicationDelivered struct{ Outcome delivery.Outcome }
type workflowFinalized struct{ Outcome finalization.Outcome }

func (publicationDelivered) phaseOutcome() {}
func (workflowFinalized) phaseOutcome()    {}

func (s Controller) newPublicationPhase(base ReviewContext, resumed bool) (*delivery.Service, error) {
	backend, err := s.Delivery.BackendFactory(base.Source)
	if err != nil {
		return nil, err
	}
	runner := s.Delivery.runner(base.RepoID(), base.TaskID())
	phase := s.Delivery.deliveryPhase(base, backend, runner)
	phase.Progress = func(snapshot work.State) error { return s.Delivery.reportSnapshot(base.Task, snapshot, resumed) }
	return phase, nil
}

func (s Controller) publicationDriver(base ReviewContext) (phaseDriver, error) {
	phase, err := s.newPublicationPhase(base, true)
	if err != nil {
		return phaseDriver{}, err
	}
	return publicationDriver(phase), nil
}

func publicationDriver(phase *delivery.Service) phaseDriver {
	return phaseDriver{next: func(_ context.Context, snapshot work.State) (phaseSelection, error) {
		selected, err := phase.Next(snapshot)
		if err != nil {
			return phaseSelection{}, err
		}
		if op, ok := selected.Operation(); ok {
			return runPhase(op), nil
		}
		if request, ok := selected.Input(); ok {
			return phaseexec.Await[delivery.Request, phaseOutcome](request), nil
		}
		outcome, _ := selected.Outcome()
		return endPhase(publicationDelivered{Outcome: outcome}), nil
	}}
}

func (s Controller) finalizationDriver(base ReviewContext, current work.State, resumed bool) (phaseDriver, error) {
	backend, err := s.FinalizationBackendFactory(base.Source)
	if err != nil {
		return phaseDriver{}, err
	}
	if err := s.Delivery.reportSnapshot(base.Task, current, resumed); err != nil {
		return phaseDriver{}, err
	}
	phase := finalization.Service{Paths: s.Paths, Repository: base.Source.Repository, Task: base.Task, Backend: backend, Git: s.CleanupGit}
	runner := s.reviewRunner(base.RepoID(), base.TaskID())
	return phaseDriver{
		execute: func(ctx context.Context, snapshot work.State, op phaseexec.Operation) (work.State, error) {
			return phase.Execute(ctx, snapshot, op, runner.Execute)
		},
		next: func(_ context.Context, snapshot work.State) (phaseSelection, error) {
			selected, err := phase.Next(snapshot)
			if err != nil {
				return phaseSelection{}, err
			}
			if op, ok := selected.Operation(); ok {
				return runPhase(op), nil
			}
			outcome, _ := selected.Outcome()
			return endPhase(workflowFinalized{Outcome: outcome}), nil
		},
	}, nil
}

func (s Controller) completeDelivery(ctx context.Context, current *work.State, inv *advanceInvocation, outcome delivery.Outcome, execute phaseExecute) (phaseDriver, error) {
	transition, err := deliveryTransitionFor(*current, outcome)
	if err != nil {
		return phaseDriver{}, err
	}
	inv.result.Delivery = &transition.result
	*current, err = execute(ctx, *current, transition.entry)
	if err != nil {
		return phaseDriver{}, fmt.Errorf("%s: %w", transition.entry.Name, err)
	}
	if transition.stop {
		return phaseDriver{}, s.Delivery.reportSnapshot(transition.task, *current, false)
	}
	return s.driverFor(*current, inv, false, phaseEntry{})
}

type deliveryTransition struct {
	entry  phaseexec.Operation
	stop   bool
	result PublicationResult
	task   task.Task
}

func deliveryTransitionFor(current work.State, outcome delivery.Outcome) (deliveryTransition, error) {
	switch delivered := outcome.(type) {
	case delivery.DirectDelivered:
		w := &current.Workflows[delivered.Publication.Workflow]
		p := w.Phases[delivered.Publication.Phase].(*work.PublicationPhase)
		return deliveryTransition{
			entry: finalization.Enter(), task: delivered.Task,
			result: PublicationResult{TaskID: delivered.Task.ID, InputCommit: p.Input.Code.Commit, Branch: p.Destination.Branch},
		}, nil
	case delivery.PRDelivered:
		w := &current.Workflows[delivered.Publication.Workflow]
		p := w.Phases[delivered.Publication.Phase].(*work.PublicationPhase)
		return deliveryTransition{
			entry: enterExternalReview(delivered.Publication), task: delivered.Task, stop: true,
			result: PublicationResult{TaskID: delivered.Task.ID, InputCommit: p.Input.Code.Commit, Branch: w.Context().TaskBranch, PRURL: delivered.PRURL},
		}, nil
	default:
		return deliveryTransition{}, errors.New("delivery returned no semantic outcome")
	}
}

func enterExternalReview(owner work.AttemptRef) phaseexec.Operation {
	return phaseexec.Operation{Name: "enter external review", Prepare: func(snapshot *work.State) (phaseexec.Prepared, error) {
		w := snapshot.ActiveWorkflow()
		if w == nil || owner.Workflow != len(snapshot.Workflows)-1 || owner.Phase != len(w.Phases)-1 {
			return phaseexec.Prepared{}, phaseexec.ErrStaleInput
		}
		w.Phases = append(w.Phases, &work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: owner.Phase}})
		return phaseexec.Prepared{Changed: true}, nil
	}}
}

func (s Controller) enterPublication(ctx context.Context, current *work.State, inv *advanceInvocation, passed ReviewAttemptContext, execute phaseExecute) (phaseDriver, error) {
	phase, err := s.newPublicationPhase(inv.base, false)
	if err != nil {
		return phaseDriver{}, err
	}
	*current, err = execute(ctx, *current, phase.Initialize(passed.Review.Address))
	if err != nil {
		return phaseDriver{}, err
	}
	inv.result.Review = &ReviewLifecycleOutcome{Kind: ReviewLifecycleOutcomePublicationPending, Context: passed}
	return s.driverFor(*current, inv, false, phaseEntry{publication: phase})
}

func (s Controller) respondDelivery(ctx context.Context, id InteractionID, response any) (View, error) {
	base, err := s.resolveReviewTask(ctx, id.Owner.TaskID)
	if err != nil {
		return View{}, err
	}
	if base.RepoID() != id.Owner.RepositoryID {
		return View{}, phaseexec.ErrStaleInput
	}
	backend, err := s.Delivery.BackendFactory(base.Source)
	if err != nil {
		return View{}, err
	}
	runner := s.Delivery.runner(base.RepoID(), base.TaskID())
	current, err := runner.Load(ctx)
	if err != nil {
		return View{}, err
	}
	view, err := interactionView(base.Task, current)
	if err != nil {
		return View{}, err
	}
	if err := validateInteractionID(view.Pending, id); err != nil {
		return View{}, err
	}
	answer, ok := response.(delivery.Answer)
	if _, pause := response.(PauseResponse); pause {
		answer, ok = delivery.PauseAnswer{}, true
	}
	if !ok {
		return View{}, errors.New("response does not match pending publication interaction")
	}
	phase := s.Delivery.deliveryPhase(base, backend, runner)
	op, err := phase.Respond(current, phaseexec.InputID{Owner: id.Owner, Version: id.Version, Kind: string(id.Kind)}, answer)
	if err != nil {
		return View{}, err
	}
	saved, err := runner.Execute(ctx, current, op)
	if err != nil {
		return View{}, err
	}
	return interactionView(base.Task, saved)
}

// InspectPublicationRecovery keeps the current read-only frontend entry point.
func (s Controller) InspectPublicationRecovery(ctx context.Context, id InteractionID) (gitmeta.PublicationRecovery, error) {
	var result gitmeta.PublicationRecovery
	err := state.WithGlobalMutationLockLogger(ctx, s.Paths, "inspect publication recovery", s.Logger, func() error {
		base, err := s.resolveReviewTask(ctx, id.Owner.TaskID)
		if err != nil {
			return err
		}
		if base.RepoID() != id.Owner.RepositoryID {
			return phaseexec.ErrStaleInput
		}
		backend, err := s.Delivery.BackendFactory(base.Source)
		if err != nil {
			return err
		}
		runner := s.Delivery.runner(base.RepoID(), base.TaskID())
		current, err := runner.Load(ctx)
		if err != nil {
			return err
		}
		view, err := interactionView(base.Task, current)
		if err != nil {
			return err
		}
		if err := validateInteractionID(view.Pending, id); err != nil {
			return err
		}
		result, err = s.Delivery.deliveryPhase(base, backend, runner).InspectRecovery(ctx, current, phaseexec.InputID{Owner: id.Owner, Version: id.Version, Kind: string(id.Kind)})
		return err
	})
	return result, err
}
