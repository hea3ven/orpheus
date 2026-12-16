package workflow

import (
	"context"
	"errors"
	"fmt"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// PublicationResult reports delivery, not task-source closure or worktree cleanup.
type PublicationResult struct {
	TaskID          string
	Branch          string
	DeliveredCommit string
	PRURL           string
}

type publicationDelivered struct{ Outcome delivery.Outcome }
type externalReviewMerged struct{ PRURL string }

func (publicationDelivered) phaseOutcome() {}
func (externalReviewMerged) phaseOutcome() {}

func (s Controller) deliveryPhase(base ReviewContext, backend delivery.Backend, runner phaseexec.Runner) *delivery.Service {
	return &delivery.Service{
		Paths:            runner.Paths,
		Source:           base.Source,
		Task:             base.Task,
		Backend:          backend,
		Git:              s.PublicationGit,
		DirectGit:        s.DirectGit,
		ConflictResolver: s.ConflictResolver,
		ProcessProbe:     s.ProcessProbe,
		PRProvider:       s.PRProvider,
		Commit:           runner.Commit,
		Logger:           s.Logger,
	}
}

func (s Controller) newPublicationPhase(base ReviewContext, resumed bool) (*delivery.Service, error) {
	backend, err := s.BackendFactory(base.Source)
	if err != nil {
		return nil, err
	}
	runner := s.runner(base.RepoID(), base.TaskID())
	phase := s.deliveryPhase(base, backend, runner)
	phase.Progress = func(snapshot work.State) error { return s.notifySnapshot(base.Task, snapshot, resumed, nil) }
	return phase, nil
}

func (s Controller) publicationDriver(base ReviewContext) (phaseDriver, error) {
	phase, err := s.newPublicationPhase(base, true)
	if err != nil {
		return phaseDriver{}, err
	}
	return s.publicationPhaseDriver(base, phase), nil
}

func (s Controller) publicationPhaseDriver(base ReviewContext, phase *delivery.Service) phaseDriver {
	runner := s.runner(base.RepoID(), base.TaskID())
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
			return phaseexec.Await[delivery.Request, phaseOutcome](request), nil
		}
		outcome, _ := selected.Outcome()
		return endPhase(publicationDelivered{Outcome: outcome}), nil
	}}
}

func (s Controller) externalReviewDriver(inv *advanceInvocation) phaseDriver {
	base := inv.base
	runner := s.runner(base.RepoID(), base.TaskID())
	phase := &externalreview.Service{
		Paths:            s.Paths,
		Repository:       base.Source.Repository,
		Task:             base.Task,
		Git:              s.ExternalReviewGit,
		PRProvider:       s.PRProvider,
		ConflictResolver: s.ConflictResolver,
		ProcessProbe:     s.ProcessProbe,
		Load:             runner.Load,
		Checkpoint:       runner.Commit,
		Logger:           s.Logger,
		Observed: func(prState pullrequest.State) error {
			return s.notify(base.RepoID(), base.Task, true, applyObservedPRState(prState))
		},
	}
	intent := externalreview.Intent{
		UpdatePolicy: inv.options.gitBranchUpdatePolicy(),
		RecoveryOnly: base.Task.Status == task.StatusClosed,
	}
	return phaseDriver{next: func(_ context.Context, current work.State) (phaseSelection, error) {
		selected, err := phase.Next(current, intent)
		if err != nil {
			return phaseSelection{}, err
		}
		if op, ok := selected.Operation(); ok {
			return runPhase(op), nil
		}
		outcome, _ := selected.Outcome()
		switch outcome := outcome.(type) {
		case externalreview.Reconciled:
			inv.result.ExternalReview = &ExternalReviewResult{TaskID: base.TaskID(), Reconciled: true}
			return endPhase(phaseStopped{}), nil
		case externalreview.Open:
			inv.result.ExternalReview = &ExternalReviewResult{
				TaskID:  base.TaskID(),
				PRURL:   outcome.PRURL,
				Updated: outcome.Updated,
				Reason:  outcome.Reason,
			}
			return endPhase(phaseStopped{}), nil
		case externalreview.Merged:
			if err := s.notifySnapshot(base.Task, current, true, applyObservedPRState(pullrequest.StateMerged)); err != nil {
				return phaseSelection{}, err
			}
			return endPhase(externalReviewMerged{PRURL: outcome.PRURL}), nil
		case externalreview.ClosedUnmerged:
			if err := s.notifySnapshot(base.Task, current, true, applyObservedPRState(pullrequest.StateClosed)); err != nil {
				return phaseSelection{}, err
			}
			return phaseSelection{}, fmt.Errorf("task %s PR %s is closed without merge; use `orpheus task cancel %s` to retire it; no backend state was changed", base.TaskID(), outcome.PRURL, base.TaskID())
		default:
			return phaseSelection{}, fmt.Errorf("unsupported external review outcome %T", outcome)
		}
	}}
}

func (s Controller) finalizationDriver(inv *advanceInvocation, resumed bool) (phaseDriver, error) {
	base := inv.base
	backend, err := s.BackendFactory(base.Source)
	if err != nil {
		return phaseDriver{}, err
	}
	phase := finalization.Service{
		Paths:      s.Paths,
		Repository: base.Source.Repository,
		Task:       base.Task,
		Backend:    backend,
		Git:        s.CleanupGit,
		Progress:   func(snapshot work.State) error { return s.notifySnapshot(base.Task, snapshot, resumed, nil) },
	}
	runner := s.runner(base.RepoID(), base.TaskID())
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
		inv.result.Delivery = &PublicationResult{TaskID: delivered.Task.ID, DeliveredCommit: p.Integration.Result.Commit, Branch: p.Destination.Branch}
		return s.finalizationDriver(inv, false)
	case delivery.PRDelivered:
		w := &current.Workflows[delivered.Publication.Workflow]
		p := w.Phases[delivered.Publication.Phase].(*work.PublicationPhase)
		public, _ := w.PublicCode(p)
		inv.result.Delivery = &PublicationResult{TaskID: delivered.Task.ID, DeliveredCommit: public.Commit, Branch: w.Context().TaskBranch, PRURL: delivered.PRURL}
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
		return endPhase(phaseStopped{}), s.notifySnapshot(delivered.Task, current, false, nil)
	}}
}

func (s Controller) enterPublication(inv *advanceInvocation, passed ReviewAttemptContext) (phaseDriver, error) {
	phase, err := s.newPublicationPhase(inv.base, false)
	if err != nil {
		return phaseDriver{}, err
	}
	phase.StartAfter(passed.Review.Address)
	inv.result.Review = &ReviewLifecycleOutcome{Kind: ReviewLifecycleOutcomePassed, Context: passed}
	return s.publicationPhaseDriver(inv.base, phase), nil
}

func (s Controller) respondDelivery(ctx context.Context, id InteractionID, response any) (View, error) {
	base, err := s.resolveTask(ctx, id.Owner.TaskID, "task run", true)
	if err != nil {
		return View{}, err
	}
	if base.RepoID() != id.Owner.RepositoryID {
		return View{}, phaseexec.ErrStaleInput
	}
	backend, err := s.BackendFactory(base.Source)
	if err != nil {
		return View{}, err
	}
	runner := s.runner(base.RepoID(), base.TaskID())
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
	phase := s.deliveryPhase(base, backend, runner)
	op, err := phase.Respond(current, phaseexec.InputID{Owner: id.Owner, Version: id.Version, Kind: string(id.Kind)}, answer)
	if err != nil {
		return View{}, err
	}
	ctx = gitmeta.ContextWithLogger(ctx, logging.ForTask(s.Logger, base.RepoID(), base.TaskID()))
	saved, err := runner.Execute(ctx, current, op)
	if err != nil {
		return View{}, err
	}
	return interactionView(base.Task, saved)
}

// InspectPublicationRecovery keeps the current read-only frontend entry point.
func (s Controller) InspectPublicationRecovery(ctx context.Context, id InteractionID) (delivery.PublicationRecovery, error) {
	var result delivery.PublicationRecovery
	err := state.WithGlobalMutationLockLogger(ctx, s.Paths, "inspect publication recovery", s.Logger, func() error {
		base, err := s.resolveTask(ctx, id.Owner.TaskID, "task run", true)
		if err != nil {
			return err
		}
		if base.RepoID() != id.Owner.RepositoryID {
			return phaseexec.ErrStaleInput
		}
		backend, err := s.BackendFactory(base.Source)
		if err != nil {
			return err
		}
		runner := s.runner(base.RepoID(), base.TaskID())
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
		result, err = s.deliveryPhase(base, backend, runner).InspectRecovery(ctx, current, phaseexec.InputID{Owner: id.Owner, Version: id.Version, Kind: string(id.Kind)})
		return err
	})
	return result, err
}

func applyObservedPRState(prState pullrequest.State) func(*View) {
	return func(view *View) {
		if view.Publication != nil && prState != "" {
			view.Publication.PRState = string(prState)
			if prState == pullrequest.StateClosed {
				view.Publication.PRState = "closed without merge"
			}
		}
	}
}
