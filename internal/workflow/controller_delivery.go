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

// deliverySelection adapts the typed phase protocols without interpreting their
// outcomes. The controller loop is the only consumer of phase transitions.
type deliverySelection struct {
	operation *phaseexec.Operation
	request   delivery.Request
	delivered delivery.Outcome
	finalized *finalization.Outcome
}

type deliveryDriver struct {
	next    func(work.State) (deliverySelection, error)
	execute func(context.Context, work.State, phaseexec.Operation) (work.State, error)
}

func (s Controller) deliveryDriver(base ReviewContext, current work.State, resumed bool) (deliveryDriver, error) {
	switch current.ActiveWorkflow().LastPhase().(type) {
	case *work.PublicationPhase:
		return s.publicationDriver(base)
	case *work.FinalizationPhase:
		return s.finalizationDriver(base, current, resumed)
	default:
		return deliveryDriver{}, errors.New("expected a persisted publication or finalization phase")
	}
}

func (s Controller) publicationDriver(base ReviewContext) (deliveryDriver, error) {
	backend, err := s.Delivery.BackendFactory(base.Source)
	if err != nil {
		return deliveryDriver{}, err
	}
	runner := s.Delivery.runner(base.RepoID(), base.TaskID())
	phase := s.Delivery.deliveryPhase(base, backend, runner)
	phase.Progress = func(snapshot work.State) error { return s.Delivery.reportSnapshot(base.Task, snapshot, true) }
	return deliveryDriver{execute: runner.Execute, next: func(snapshot work.State) (deliverySelection, error) {
		selected, err := phase.Next(snapshot)
		if err != nil {
			return deliverySelection{}, err
		}
		if op, ok := selected.Operation(); ok {
			return deliverySelection{operation: &op}, nil
		}
		if request, ok := selected.Input(); ok {
			return deliverySelection{request: request}, nil
		}
		outcome, _ := selected.Outcome()
		return deliverySelection{delivered: outcome}, nil
	}}, nil
}

func (s Controller) finalizationDriver(base ReviewContext, current work.State, resumed bool) (deliveryDriver, error) {
	backend, err := s.FinalizationBackendFactory(base.Source)
	if err != nil {
		return deliveryDriver{}, err
	}
	if err := s.Delivery.reportSnapshot(base.Task, current, resumed); err != nil {
		return deliveryDriver{}, err
	}
	phase := finalization.Service{Paths: s.Paths, Repository: base.Source.Repository, Task: base.Task, Backend: backend, Git: s.CleanupGit}
	runner := s.reviewRunner(base.RepoID(), base.TaskID())
	return deliveryDriver{
		execute: func(ctx context.Context, snapshot work.State, op phaseexec.Operation) (work.State, error) {
			return phase.Execute(ctx, snapshot, op, runner.Execute)
		},
		next: func(snapshot work.State) (deliverySelection, error) {
			selected, err := phase.Next(snapshot)
			if err != nil {
				return deliverySelection{}, err
			}
			if op, ok := selected.Operation(); ok {
				return deliverySelection{operation: &op}, nil
			}
			if outcome, ok := selected.Outcome(); ok {
				return deliverySelection{finalized: &outcome}, nil
			}
			return deliverySelection{}, errors.New("finalization returned no operation or outcome")
		},
	}, nil
}

// advanceDeliveryPhases drives Publication and Finalization from committed state.
// Keep the driver across operations so phase-local observations reach Next.
func (s Controller) advanceDeliveryPhases(ctx context.Context, base ReviewContext, current work.State, result *AdvanceResult) (err error) {
	_, finalizing := current.ActiveWorkflow().LastPhase().(*work.FinalizationPhase)
	defer func() {
		if err != nil && finalizing {
			err = fmt.Errorf("task %s: delivery verified; use `orpheus task sync %s` to resume finalization: %w", base.TaskID(), base.TaskID(), err)
		}
	}()

	driver, err := s.deliveryDriver(base, current, true)
	if err != nil {
		return err
	}
	for {
		selected, err := driver.next(current)
		if err != nil {
			return err
		}
		switch {
		case selected.operation != nil:
			current, err = driver.execute(ctx, current, *selected.operation)
			if err != nil {
				return err
			}
		case selected.request != nil:
			return s.Delivery.reportSnapshot(base.Task, current, true)
		case selected.finalized != nil:
			result.Finalization = selected.finalized
			return nil
		case selected.delivered != nil:
			transition, err := deliveryTransitionFor(current, selected.delivered)
			if err != nil {
				return err
			}
			result.Delivery = &transition.result
			finalizing = !transition.stop
			current, err = driver.execute(ctx, current, transition.entry)
			if err != nil {
				return fmt.Errorf("%s: %w", transition.entry.Name, err)
			}
			if transition.stop {
				return s.Delivery.reportSnapshot(transition.task, current, false)
			}
			driver, err = s.deliveryDriver(base, current, false)
			if err != nil {
				return err
			}
		default:
			return errors.New("phase returned no operation, input or outcome")
		}
	}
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

func (s Controller) preparePublication(ctx context.Context, current ReviewAttemptContext) error {
	backend, err := s.Delivery.BackendFactory(current.Source)
	if err != nil {
		return err
	}
	runner := s.Delivery.runner(current.RepoID(), current.TaskID())
	snapshot, err := runner.Load(ctx)
	if err != nil {
		return err
	}
	phase := s.Delivery.deliveryPhase(current.ReviewContext, backend, runner)
	_, err = runner.Execute(ctx, snapshot, phase.Initialize(current.Review.Address))
	return err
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
