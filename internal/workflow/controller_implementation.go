package workflow

import (
	"context"
	"errors"
	"fmt"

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
	followUp *taskstate.ReviewFollowUp
}

type implementationCaptured struct{ owner work.AttemptRef }
type implementationRetry struct{ implementation.RetryRequested }

func (preparationCompleted) phaseOutcome()   {}
func (implementationCaptured) phaseOutcome() {}
func (implementationRetry) phaseOutcome()    {}

func (s Controller) retryImplementation(current work.State, inv *advanceInvocation, retry implementation.RetryRequested) (phaseDriver, error) {
	if retry.FollowUp != nil {
		var cfg work.WorkflowConfig
		if w := current.ActiveWorkflow(); w != nil {
			cfg = w.Config
		}
		if _, err := review.ResolveFollowUpReviewPipeline(s.Paths, inv.base.Source.Repository, cfg); err != nil {
			return phaseDriver{}, err
		}
	}
	return s.preparationDriver(inv, retry.FollowUp, false)
}

func (s Controller) preparationDriver(inv *advanceInvocation, followUp *taskstate.ReviewFollowUp, resumed bool) (phaseDriver, error) {
	base := inv.base
	backend, err := s.BackendFactory(base.Source)
	if err != nil {
		return phaseDriver{}, err
	}
	phase := preparation.Service{
		Paths:      s.Paths,
		Repository: base.Source.Repository,
		Task:       base.Task,
		Git:        s.DispatchGit,
		Backend:    backend,
		Parents:    s.Parents,
		FollowUp:   followUp,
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
			return endPhase(preparationCompleted{ContextEstablished: outcome, followUp: followUp}), nil
		},
	}, nil
}

func (s Controller) implementationEntry(ctx context.Context, inv *advanceInvocation, followUp *taskstate.ReviewFollowUp, setup preparation.Setup) (phaseDriver, error) {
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
		UsageCaptureEnv:      s.UsageCaptureEnv,
		InspectResumeSession: s.InspectResumeSession,
		Run:                  s.AgentRunner.RunImplementation,
		BeforeRun:            func() error { return s.notifyImplementation(base) },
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
		Runner: s.runner(base.RepoID(), base.TaskID()), OutputGit: s.OutputGit, Probe: s.ProcessProbe,
		BeforeCapture: func() error {
			return s.notify(base.RepoID(), base.Task, false, func(view *View) {
				view.Step = &StepView{Name: "record-revision", Kind: "system", Attempt: 1}
			})
		},
		Finished: func(finished implementation.ExecutionFinished) error {
			attempt := finished.Start.Attempt
			inv.result.Implementation = &ImplementationResult{Owner: attempt.Address, Completed: finished.Completed}
			if finished.Completed || attempt.ReviewFollowUp == nil {
				return nil
			}
			view, err := s.RunStore.Load(base.RepoID(), base.TaskID())
			if err != nil {
				return err
			}
			latest, _ := taskstate.LatestReview(view)
			review := ReviewAttemptContext{ReviewContext: base, Review: latest}
			if err := s.Frontend.FollowUpRunIncomplete(review, attempt.Attempt); err != nil {
				return err
			}
			inv.result.Review = &ReviewLifecycleOutcome{Kind: ReviewLifecycleOutcomeBlocked, Context: review}
			return nil
		},
		Inspected:   func(inspection phaseexec.AttachedExecutionInspection) { inv.result.Inspection = inspection },
		StillActive: func() error { return s.notify(base.RepoID(), base.Task, true, nil) },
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
	return s.emitProgress(view, false, nil)
}
