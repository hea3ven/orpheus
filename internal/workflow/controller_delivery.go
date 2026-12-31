package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

type publicationDelivered struct{ Outcome delivery.Outcome }
type externalReviewMerged struct{}

func (publicationDelivered) phaseOutcome() {}
func (externalReviewMerged) phaseOutcome() {}

func (s Controller) conflictResolver() branchsync.ConflictResolver {
	return branchsync.ConflictResolver{
		Paths:            s.Paths,
		Launcher:         s.AgentLauncher,
		UsageEnvironment: s.UsageCaptureEnv,
		CaptureUsage:     s.CaptureUsage,
		Presentation:     s.BranchSyncPresentation,
		Logger:           s.Logger,
	}
}

func (s Controller) newPublicationPhase(base resolvedTask) (*delivery.Service, error) {
	backend, err := controllerBackend[delivery.Backend](s.BackendFactory, base.Source)
	if err != nil {
		return nil, err
	}
	return &delivery.Service{
		Paths:            s.Paths,
		Source:           base.Source,
		Task:             base.Task,
		Backend:          backend,
		Git:              s.PublicationGit,
		DirectGit:        s.DirectGit,
		ConflictResolver: s.conflictResolver(),
		ProcessProbe:     s.ProcessProbe,
		PRProvider:       s.PRProvider,
		Runner:           s.runner(base.RepoID(), base.TaskID()),
		PromptRecovery:   s.PublicationPrompt,
		Reporter:         s.reporter(),
		Logger:           s.Logger,
	}, nil
}

func (s Controller) publicationDriver(base resolvedTask) (phaseDriver, error) {
	phase, err := s.newPublicationPhase(base)
	if err != nil {
		return phaseDriver{}, err
	}
	return publicationPhaseDriver(phase, true), nil
}

func publicationPhaseDriver(phase *delivery.Service, resumed bool) phaseDriver {
	return phaseDriver{
		phase:   progress.Phase{Kind: progress.PhasePublication, Resumed: resumed},
		execute: phase.Execute,
		next: func(ctx context.Context, snapshot work.State) (phaseSelection, error) {
			selected, err := phase.Next(ctx, snapshot)
			if err != nil {
				return phaseSelection{}, err
			}
			if op, ok := selected.Operation(); ok {
				return runPhase(op), nil
			}
			outcome, _ := selected.Outcome()
			if _, stopped := outcome.(delivery.Stopped); stopped {
				return endPhase(phaseStopped{}), nil
			}
			return endPhase(publicationDelivered{Outcome: outcome}), nil
		},
	}
}

func (s Controller) externalReviewDriver(inv *advanceInvocation) phaseDriver {
	base := inv.base
	phase := &externalreview.Service{
		Paths:            s.Paths,
		Repository:       base.Source.Repository,
		Task:             base.Task,
		Git:              s.ExternalReviewGit,
		PRProvider:       s.PRProvider,
		ConflictResolver: s.conflictResolver(),
		ProcessProbe:     s.ProcessProbe,
		Runner:           s.runner(base.RepoID(), base.TaskID()),
		Reporter:         s.reporter(),
		Logger:           s.Logger,
	}
	intent := externalreview.Intent{
		UpdatePolicy: inv.options.gitBranchUpdatePolicy(),
		RecoveryOnly: base.Task.Status == task.StatusClosed,
	}
	return phaseDriver{
		phase:   progress.Phase{Kind: progress.PhaseExternalReview, Resumed: true},
		execute: phase.Execute,
		next: func(ctx context.Context, current work.State) (phaseSelection, error) {
			selected, err := phase.Next(ctx, current, intent)
			if err != nil {
				return phaseSelection{}, err
			}
			if op, ok := selected.Operation(); ok {
				return runPhase(op), nil
			}
			outcome, _ := selected.Outcome()
			return s.finishExternalReview(inv, outcome)
		},
	}
}

func (s Controller) finishExternalReview(inv *advanceInvocation, outcome externalreview.Outcome) (phaseSelection, error) {
	base := inv.base
	switch outcome := outcome.(type) {
	case externalreview.Reconciled, externalreview.Open:
		return endPhase(phaseStopped{}), nil
	case externalreview.Merged:
		return endPhase(externalReviewMerged{}), nil
	case externalreview.ClosedUnmerged:
		return phaseSelection{}, fmt.Errorf("task %s PR %s is closed without merge; use `orpheus task cancel %s` to retire it; no backend state was changed", base.TaskID(), outcome.PRURL, base.TaskID())
	default:
		return phaseSelection{}, fmt.Errorf("unsupported external review outcome %T", outcome)
	}
}

func (s Controller) finalizationDriver(inv *advanceInvocation, resumed, liveHandoff bool) (phaseDriver, error) {
	base := inv.base
	backend, err := controllerBackend[finalization.Backend](s.BackendFactory, base.Source)
	if err != nil {
		return phaseDriver{}, err
	}
	phase := &finalization.Service{
		Paths:       s.Paths,
		Repository:  base.Source.Repository,
		Task:        base.Task,
		Backend:     backend,
		Git:         s.CleanupGit,
		Runner:      s.runner(base.RepoID(), base.TaskID()),
		Reporter:    s.reporter(),
		LiveHandoff: liveHandoff,
	}
	return phaseDriver{
		phase:   progress.Phase{Kind: progress.PhaseFinalization, Resumed: resumed},
		execute: phase.Execute,
		next: func(_ context.Context, snapshot work.State) (phaseSelection, error) {
			selected, err := phase.Next(snapshot)
			if err != nil {
				return phaseSelection{}, err
			}
			if op, ok := selected.Operation(); ok {
				return runPhase(op), nil
			}
			return endPhase(phaseStopped{}), nil
		},
	}, nil
}

func (s Controller) completeDelivery(inv *advanceInvocation, outcome delivery.Outcome) (phaseDriver, error) {
	switch delivered := outcome.(type) {
	case delivery.DirectDelivered:
		return s.finalizationDriver(inv, false, true)
	case delivery.PRDelivered:
		return s.externalReviewEntry(delivered.Publication), nil
	default:
		return phaseDriver{}, errors.New("delivery returned no semantic outcome")
	}
}

func (s Controller) externalReviewEntry(publication work.AttemptRef) phaseDriver {
	return phaseDriver{
		phase: progress.Phase{Kind: progress.PhaseExternalReview},
		next: func(_ context.Context, current work.State) (phaseSelection, error) {
			if op, pending := externalreview.AdmitDelivery(current, publication); pending {
				return runPhase(op), nil
			}
			s.reporter().Outcome(progress.Info("Awaiting external review"))
			return endPhase(phaseStopped{}), nil
		},
	}
}

func (s Controller) enterPublication(inv *advanceInvocation, passed work.AttemptRef) (phaseDriver, error) {
	phase, err := s.newPublicationPhase(inv.base)
	if err != nil {
		return phaseDriver{}, err
	}
	phase.StartAfter(passed)
	return publicationPhaseDriver(phase, false), nil
}
