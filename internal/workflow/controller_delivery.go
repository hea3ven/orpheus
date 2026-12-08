package workflow

import (
	"context"
	"errors"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func (s DeliveryService) runner(repoID, taskID string) phaseexec.Runner {
	return phaseexec.Runner{Store: s.Store, Paths: s.Paths, RepositoryID: repoID, TaskID: taskID, Logger: s.Logger}
}

func (s DeliveryService) deliveryPhase(base ReviewContext, backend delivery.Backend, runner phaseexec.Runner) *delivery.Service {
	return &delivery.Service{Paths: runner.Paths, Source: base.Source, Task: base.Task, Backend: backend, Git: s.Git, DirectGit: s.DirectGit, ConflictResolver: s.ConflictResolver, ProcessProbe: s.ProcessProbe, PRProvider: s.PRProvider, Commit: runner.Commit, Logger: s.Logger}
}

type publicationDelivered struct{ Outcome delivery.Outcome }

func (publicationDelivered) phaseOutcome() {}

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
	return s.publicationPhaseDriver(base, phase, nil), nil
}

func (s Controller) publicationPhaseDriver(base ReviewContext, phase *delivery.Service, pending func()) phaseDriver {
	runner := s.reviewRunner(base.RepoID(), base.TaskID())
	return phaseDriver{execute: func(ctx context.Context, current work.State, op phaseexec.Operation) (work.State, error) {
		return phase.Execute(ctx, current, op, runner.Execute)
	}, next: func(_ context.Context, snapshot work.State) (phaseSelection, error) {
		selected, err := phase.Next(snapshot)
		if err != nil {
			return phaseSelection{}, err
		}
		if op, ok := selected.Operation(); ok {
			return runPhase(op), nil
		}
		if request, ok := selected.Input(); ok {
			if pending != nil {
				pending()
			}
			return phaseexec.Await[delivery.Request, phaseOutcome](request), nil
		}
		outcome, _ := selected.Outcome()
		return endPhase(publicationDelivered{Outcome: outcome}), nil
	}}
}

func (s Controller) finalizationDriver(inv *advanceInvocation, resumed bool) (phaseDriver, error) {
	base := inv.base
	backend, err := s.FinalizationBackendFactory(base.Source)
	if err != nil {
		return phaseDriver{}, err
	}
	phase := finalization.Service{Paths: s.Paths, Repository: base.Source.Repository, Task: base.Task, Backend: backend, Git: s.CleanupGit, Logger: s.Logger,
		Progress: func(snapshot work.State) error { return s.Delivery.reportSnapshot(base.Task, snapshot, resumed) }}
	runner := s.reviewRunner(base.RepoID(), base.TaskID())
	return phaseDriver{
		execute: func(ctx context.Context, snapshot work.State, op phaseexec.Operation) (work.State, error) {
			saved, outcome, err := phase.Execute(ctx, snapshot, op, runner.Execute)
			inv.result.Finalization = outcome
			return saved, err
		},
		next: func(_ context.Context, snapshot work.State) (phaseSelection, error) {
			op, err := phase.Next(snapshot)
			if err != nil {
				return phaseSelection{}, err
			}
			return runPhase(op), nil
		},
	}, nil
}

func (s Controller) completeDelivery(current work.State, inv *advanceInvocation, outcome delivery.Outcome) (phaseDriver, error) {
	switch delivered := outcome.(type) {
	case delivery.DirectDelivered:
		w := &current.Workflows[delivered.Publication.Workflow]
		p := w.Phases[delivered.Publication.Phase].(*work.PublicationPhase)
		inv.result.Delivery = &PublicationResult{TaskID: delivered.Task.ID, InputCommit: p.Input.Code.Commit, Branch: p.Destination.Branch}
		return s.finalizationDriver(inv, false)
	case delivery.PRDelivered:
		w := &current.Workflows[delivered.Publication.Workflow]
		p := w.Phases[delivered.Publication.Phase].(*work.PublicationPhase)
		inv.result.Delivery = &PublicationResult{TaskID: delivered.Task.ID, InputCommit: p.Input.Code.Commit, Branch: w.Context().TaskBranch, PRURL: delivered.PRURL}
		return s.externalReviewEntry(delivered), nil
	default:
		return phaseDriver{}, errors.New("delivery returned no semantic outcome")
	}
}

func (s Controller) externalReviewEntry(delivered delivery.PRDelivered) phaseDriver {
	return phaseDriver{next: func(_ context.Context, current work.State) (phaseSelection, error) {
		if op, pending := externalreview.AdmitDelivery(current, delivered.Publication); pending {
			return runPhase(op), nil
		}
		return endPhase(phaseStopped{}), s.Delivery.reportSnapshot(delivered.Task, current, false)
	}}
}

func (s Controller) enterPublication(inv *advanceInvocation, passed ReviewAttemptContext) (phaseDriver, error) {
	phase, err := s.newPublicationPhase(inv.base, false)
	if err != nil {
		return phaseDriver{}, err
	}
	phase.StartAfter(passed.Review.Address)
	return s.publicationPhaseDriver(inv.base, phase, func() {
		inv.result.Review = &ReviewLifecycleOutcome{Kind: ReviewLifecycleOutcomePublicationPending, Context: passed}
	}), nil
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
