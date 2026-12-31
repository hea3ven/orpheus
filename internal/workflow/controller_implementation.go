package workflow

import (
	"context"
	"errors"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

type preparationCompleted struct {
	preparation.ContextEstablished
}

type implementationCaptured struct{ owner work.AttemptRef }
type implementationRetry struct{ implementation.RetryRequested }

func (preparationCompleted) phaseOutcome()   {}
func (implementationCaptured) phaseOutcome() {}
func (implementationRetry) phaseOutcome()    {}

func (s Controller) retryImplementation(ctx context.Context, current work.State, inv *advanceInvocation, retry implementation.RetryRequested) (phaseDriver, error) {
	w := current.ActiveWorkflow()
	if retry.FollowUp != nil {
		if _, err := review.ResolveFollowUpReviewPipeline(s.Paths, inv.base.Source.Repository, w.Config); err != nil {
			return phaseDriver{}, err
		}
	}
	setup := preparation.SetupFromContext(*w.Context(), preparation.TaskWorktreeLifecycleReused)
	return s.implementationEntry(ctx, inv, retry.FollowUp, setup, true)
}

func (s Controller) preparationDriver(inv *advanceInvocation, resumed bool) (phaseDriver, error) {
	base := inv.base
	backend, err := controllerBackend[preparation.Backend](s.BackendFactory, base.Source)
	if err != nil {
		return phaseDriver{}, err
	}
	phase := preparation.Service{
		Paths:      s.Paths,
		Repository: base.Source.Repository,
		Task:       base.Task,
		Git:        s.DispatchGit,
		Backend:    backend,
		Parents:    s.relationships(),
		Reporter:   s.reporter(),
		Logger:     s.Logger,
	}
	return phaseDriver{
		phase: progress.Phase{Kind: progress.PhasePreparation, Resumed: resumed},
		next: func(ctx context.Context, current work.State) (phaseSelection, error) {
			selected, err := phase.Next(ctx, current)
			if err != nil {
				return phaseSelection{}, err
			}
			if op, ok := selected.Operation(); ok {
				return runPhase(op), nil
			}
			outcome, _ := selected.Outcome()
			return endPhase(preparationCompleted{ContextEstablished: outcome}), nil
		},
	}, nil
}

func (s Controller) implementationEntry(ctx context.Context, inv *advanceInvocation, followUp *taskstate.ReviewFollowUp, setup preparation.Setup, verifyCheckout bool) (phaseDriver, error) {
	if verifyCheckout {
		if err := preparation.VerifyEstablishedCheckout(ctx, s.DispatchGit, setup.WorktreePath, setup.Branch); err != nil {
			return phaseDriver{}, err
		}
	}
	// Preparation can activate the task, and its title can change during an attached review.
	base, err := s.resolveTask(ctx, inv.base.TaskID(), "task run", true)
	if err != nil {
		return phaseDriver{}, err
	}
	inv.base = base
	runner := s.runner(base.RepoID(), base.TaskID())
	dispatch := &implementation.Dispatch{
		Paths:                s.Paths,
		Logger:               s.Logger,
		Reporter:             s.reporter(),
		UsageCaptureEnv:      s.UsageCaptureEnv,
		InspectResumeSession: s.InspectResumeSession,
		Run:                  s.AgentRunner.RunImplementation,
		Results:              phaseexec.AgentResults{Commit: runner.Commit},
	}
	opts := implementation.DispatchStartOptions{
		TaskID:         base.TaskID(),
		Source:         base.Source,
		Task:           base.Task,
		Setup:          setup,
		ReviewFollowUp: followUp,
	}
	return implementationDriver(implementation.NewEntry(s.implementationOptions(inv), dispatch, opts), false), nil
}

func (s Controller) implementationOptions(inv *advanceInvocation) implementation.PhaseOptions {
	base := inv.base
	return implementation.PhaseOptions{
		Runner:    s.runner(base.RepoID(), base.TaskID()),
		OutputGit: s.OutputGit,
		Probe:     s.ProcessProbe,
		Reporter:  s.reporter(),
	}
}

func implementationDriver(phase *implementation.Phase, resumed bool) phaseDriver {
	return phaseDriver{
		phase:   progress.Phase{Kind: progress.PhaseImplementation, Resumed: resumed},
		execute: phase.Execute,
		next: func(ctx context.Context, current work.State) (phaseSelection, error) {
			selected, err := phase.Next(ctx, current)
			if err != nil {
				return phaseSelection{}, err
			}
			if op, ok := selected.Operation(); ok {
				return runPhase(op), nil
			}
			outcome, _ := selected.Outcome()
			switch outcome := outcome.(type) {
			case implementation.Stopped:
				return endPhase(phaseStopped{}), nil
			case implementation.OutputCaptured:
				return endPhase(implementationCaptured{owner: outcome.Owner}), nil
			case implementation.RetryRequested:
				return endPhase(implementationRetry{outcome}), nil
			default:
				return phaseSelection{}, errors.New("implementation returned no operation or outcome")
			}
		}}
}
