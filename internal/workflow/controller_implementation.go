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
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

type checkoutRequested struct {
	implementation.CheckoutRequired
	phase *implementation.Phase
}

type implementationReady struct {
	preparation.ContextEstablished
	phase *implementation.Phase
}

type implementationCaptured struct{ owner work.AttemptRef }
type implementationRetry struct{ implementation.RetryRequested }

func (checkoutRequested) phaseOutcome()      {}
func (implementationReady) phaseOutcome()    {}
func (implementationCaptured) phaseOutcome() {}
func (implementationRetry) phaseOutcome()    {}

func (s Controller) retryImplementation(inv *advanceInvocation, retry implementation.RetryRequested) (phaseDriver, error) {
	if retry.FollowUp != nil {
		if _, err := review.ResolvePausedTaskReviewPipeline(s.Paths, inv.base.Source.Repository, retry.Review, inv.pipelineName); err != nil {
			return phaseDriver{}, err
		}
	}
	return s.implementationEntry(inv, retry.FollowUp)
}

func (s Controller) implementationEntry(inv *advanceInvocation, followUp *taskstate.ReviewFollowUp) (phaseDriver, error) {
	base := inv.base
	if followUp != nil {
		inv.pipelineName = ""
	}
	backend, err := s.BackendFactory(base.Source)
	if err != nil {
		return phaseDriver{}, err
	}
	runner := s.runner(base.RepoID(), base.TaskID())
	dispatch := &implementation.Dispatch{
		Paths: s.Paths, Parents: s.Parents, Logger: s.Logger,
		UsageCaptureEnv: s.UsageCaptureEnv, InspectResumeSession: s.InspectResumeSession,
		Run: s.AgentRunner.RunImplementation, BeforeRun: func() error { return s.notifyImplementation(base) },
		Results: phaseexec.AgentResults{Commit: runner.Commit},
	}
	opts := implementation.DispatchStartOptions{TaskID: base.TaskID(), Source: base.Source, Backend: backend, Task: base.Task,
		AgentName: inv.agentName, RepoRootMode: followUp == nil && inv.options.RepoRootMode, ReviewFollowUp: followUp}
	return implementationDriver(implementation.NewEntry(s.implementationOptions(inv), dispatch, opts)), nil
}

func (s Controller) preparationDriver(current work.State, inv *advanceInvocation, requested checkoutRequested) (phaseDriver, error) {
	var selections map[string]string
	if len(current.Workflows) == 0 {
		var err error
		selections, err = s.captureExperiments()
		if err != nil {
			return phaseDriver{}, err
		}
	}
	base := inv.base
	phase := preparation.Service{Paths: s.Paths, Repository: base.Source.Repository, Task: requested.Task, Git: s.DispatchGit, Backend: requested.Backend, Experiments: selections, Logger: s.Logger}
	return phaseDriver{next: func(_ context.Context, current work.State) (phaseSelection, error) {
		selected, err := phase.Next(current, requested.Intent)
		if err != nil {
			return phaseSelection{}, err
		}
		if op, ok := selected.Operation(); ok {
			return runPhase(op), nil
		}
		outcome, _ := selected.Outcome()
		return endPhase(implementationReady{ContextEstablished: outcome, phase: requested.phase}), nil
	}}, nil
}

func (s Controller) implementationOptions(inv *advanceInvocation) implementation.PhaseOptions {
	base := inv.base
	return implementation.PhaseOptions{
		Runner: s.runner(base.RepoID(), base.TaskID()), OutputGit: s.OutputGit, Probe: s.ProcessProbe,
		ValidateOptions: func(controls bool) error { return validateFixedWorkOptions(base.TaskID(), inv.options, controls) },
		BeforeCapture: func() error {
			return s.notify(base.RepoID(), base.Task, false, func(view *View) {
				view.Step = &StepView{Name: "record-revision", Kind: "system", Attempt: 1}
			})
		},
		Finished: func(finished implementation.ExecutionFinished) error {
			attempt := finished.Start.Attempt
			inv.result.Implementation = &ImplementationResult{Owner: attempt.Address, Completed: finished.Completed}
			inv.agentName = attempt.Execution.Agent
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

func implementationDriver(phase *implementation.Phase) phaseDriver {
	return phaseDriver{execute: phase.Execute, next: func(ctx context.Context, current work.State) (phaseSelection, error) {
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
		case implementation.CheckoutRequired:
			return endPhase(checkoutRequested{CheckoutRequired: outcome, phase: phase}), nil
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
	return s.notify(base.RepoID(), base.Task, false, nil)
}
