package workflow

import (
	"context"
	"fmt"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// implementationAdmission composes dispatch and checkout preparation for the
// current phase. Only the resulting reservation enters a new Implementation.
type implementationAdmission struct {
	service  Controller
	inv      *advanceInvocation
	followUp *taskstate.ReviewFollowUp
	opts     implementation.DispatchStartOptions
	launch   implementationLaunch
	prepare  *preparation.Service
	intent   preparation.Intent
}

type implementationLaunch struct {
	dispatch *implementation.Dispatch
	setup    gitmeta.TaskWorktreeSetupResult
}

type implementationReady struct {
	reserve phaseexec.Operation
	launch  implementationLaunch
}

func (implementationReady) phaseOutcome() {}

func (s Controller) preparationDriver(inv *advanceInvocation) phaseDriver {
	admission := implementationAdmission{service: s, inv: inv}
	return phaseDriver{next: admission.next}
}

func (s *implementationAdmission) next(_ context.Context, current work.State) (phaseSelection, error) {
	if s.launch.dispatch == nil {
		if err := s.configure(); err != nil {
			return phaseSelection{}, err
		}
	}
	if s.prepare == nil {
		selected, err := s.launch.dispatch.Prepare(current, s.opts)
		if err != nil {
			return phaseSelection{}, err
		}
		if op, ok := selected.Operation(); ok {
			return runPhase(op), nil
		}
		checkout, _ := selected.Outcome()
		s.intent = checkout.Intent
		s.prepare = &preparation.Service{Paths: s.service.Paths, Repository: s.opts.Source.Repository, Task: checkout.Task, Git: s.service.DispatchGit, Backend: s.opts.Backend}
	}
	return s.prepareCheckout(current)
}

func (s *implementationAdmission) prepareCheckout(current work.State) (phaseSelection, error) {
	selected, err := s.prepare.Next(current, s.intent)
	if err != nil {
		return phaseSelection{}, err
	}
	if op, ok := selected.Operation(); ok {
		return runPhase(op), nil
	}
	outcome, _ := selected.Outcome()
	s.launch.setup = outcome.Setup
	return endPhase(implementationReady{reserve: s.launch.dispatch.Reserve(outcome.Setup), launch: s.launch}), nil
}

func (s *implementationAdmission) configure() error {
	base := s.inv.base
	if s.followUp != nil {
		s.inv.pipelineName = ""
	}
	backend, err := s.service.BackendFactory(base.Source)
	if err != nil {
		return err
	}
	runner := s.service.reviewRunner(base.RepoID(), base.TaskID())
	s.launch.dispatch = &implementation.Dispatch{
		Paths: s.service.Paths, Parents: s.service.Parents, Logger: s.service.Logger,
		UsageCaptureEnv: s.service.UsageCaptureEnv, InspectResumeSession: s.service.InspectResumeSession,
		Run: s.service.AgentRunner.RunImplementation, BeforeRun: func() error { return s.service.notifyImplementation(base) },
		Results: phaseexec.AgentResults{Commit: runner.Commit},
	}
	s.opts = implementation.DispatchStartOptions{TaskID: base.TaskID(), Source: base.Source, Backend: backend, Task: base.Task,
		AgentName: s.inv.agentName, RepoRootMode: s.followUp == nil && s.inv.options.RepoRootMode, ReviewFollowUp: s.followUp}
	return nil
}

type implementationPhaseDriver struct {
	service         Controller
	inv             *advanceInvocation
	launch          *implementationLaunch
	recovery        implementation.ExecutionRecovery
	reconciled      bool
	retryAdmission  *implementationAdmission
	reviewAdmission *reviewAdmission
	capturing       bool
	initial         bool
}

func (s Controller) implementationDriver(inv *advanceInvocation, initial bool, launch *implementationLaunch) phaseDriver {
	driver := implementationPhaseDriver{service: s, inv: inv, launch: launch, initial: initial, reconciled: !initial,
		recovery: implementation.ExecutionRecovery{Trigger: "task_run", Probe: s.ProcessProbe}}
	return phaseDriver{next: driver.next, execute: driver.execute}
}

func (s *implementationPhaseDriver) next(ctx context.Context, current work.State) (phaseSelection, error) {
	if s.reviewAdmission != nil {
		return s.reviewAdmission.next(ctx, current)
	}
	if s.launch != nil {
		selected, err := s.runLaunch(current)
		if err != nil || s.launch != nil {
			return selected, err
		}
	}
	p := current.ActiveWorkflow().LastPhase().(*work.ImplementationPhase)
	if !s.reconciled {
		if selected, running, err := s.reconcile(current); err != nil || running {
			return selected, err
		}
	}
	if exit, ok := p.Execution.Process.(*work.ExitedProcess); ok && *exit.Code == 0 && p.Completion != nil {
		return s.capture(ctx, current)
	}
	return s.retry(ctx, current)
}

func (s *implementationPhaseDriver) runLaunch(current work.State) (phaseSelection, error) {
	selected, err := s.launch.dispatch.Next(current, s.launch.setup)
	if err != nil {
		return phaseSelection{}, err
	}
	if op, ok := selected.Operation(); ok {
		return runPhase(op), nil
	}
	finished, _ := selected.Outcome()
	s.inv.result.Implementation = &ImplementationResult{Owner: finished.Start.Attempt.Address, Completed: finished.Completed}
	s.inv.agentName = finished.Start.Attempt.Execution.Agent
	if finished.Completed {
		s.launch = nil
		return phaseSelection{}, nil
	}
	if finished.Start.Attempt.ReviewFollowUp != nil {
		view, err := taskstate.Project(current)
		if err != nil {
			return phaseSelection{}, err
		}
		latest, _ := taskstate.LatestReview(view)
		base := ReviewAttemptContext{ReviewContext: s.inv.base, Review: latest}
		if err := s.service.Frontend.FollowUpRunIncomplete(base, finished.Start.Attempt.Attempt); err != nil {
			return phaseSelection{}, err
		}
		s.inv.result.Review = &ReviewLifecycleOutcome{Kind: ReviewLifecycleOutcomeBlocked, Context: base}
	}
	return endPhase(phaseStopped{}), nil
}

func (s *implementationPhaseDriver) reconcile(current work.State) (phaseSelection, bool, error) {
	selected, err := s.recovery.Next(current)
	if err != nil {
		return phaseSelection{}, false, err
	}
	if op, ok := selected.Operation(); ok {
		return runPhase(op), true, nil
	}
	s.reconciled = true
	inspection, _ := selected.Outcome()
	s.inv.result.Inspection = inspection
	switch inspection.Condition {
	case phaseexec.AttachedExecutionLive, phaseexec.AttachedExecutionUnverifiable:
		if err := validateFixedWorkOptions(s.inv.base.TaskID(), s.inv.options, false); err != nil {
			return phaseSelection{}, false, err
		}
		selected, err := s.service.stopWithProgress(s.inv)
		return selected, true, err
	default:
		return phaseSelection{}, false, nil
	}
}

func (s *implementationPhaseDriver) capture(ctx context.Context, current work.State) (phaseSelection, error) {
	base := s.inv.base
	if s.initial {
		if err := validateFixedWorkOptions(base.TaskID(), s.inv.options, true); err != nil {
			return phaseSelection{}, err
		}
	}
	output := implementation.Service{Git: s.service.OutputGit}
	selected, err := output.Next(current, implementation.Intent{Owner: activePhaseOwner(current)})
	if err != nil {
		return phaseSelection{}, err
	}
	if op, ok := selected.Operation(); ok {
		if err := s.service.notify(base.RepoID(), base.Task, false, &StepView{Name: "record-revision", Kind: "system", Attempt: 1}); err != nil {
			return phaseSelection{}, err
		}
		s.capturing = true
		return runPhase(op), nil
	}
	s.capturing = false
	// Preparation may have activated the source and established the checkout
	// since this invocation loaded it. Review admission needs those facts.
	base, err = s.service.resolveReviewTask(ctx, base.TaskID())
	if err != nil {
		return phaseSelection{}, err
	}
	s.inv.base = base
	s.reviewAdmission = s.service.newReviewAdmission(s.inv, activePhaseOwner(current), review.AdmissionFresh)
	return s.reviewAdmission.next(ctx, current)
}

func (s *implementationPhaseDriver) execute(ctx context.Context, current work.State, op phaseexec.Operation) (work.State, error) {
	runner := s.service.reviewRunner(current.RepositoryID, current.TaskID)
	if s.capturing {
		return implementation.ExecuteCapture(ctx, current, op, runner.Execute)
	}
	saved, err := runner.Execute(ctx, current, op)
	if err != nil && s.reviewAdmission != nil {
		err = fmt.Errorf("task run %s: admit review attempt: %w", s.inv.base.TaskID(), err)
	}
	return saved, err
}

func (s *implementationPhaseDriver) retry(ctx context.Context, current work.State) (phaseSelection, error) {
	if s.retryAdmission == nil {
		view, err := taskstate.Project(current)
		if err != nil {
			return phaseSelection{}, err
		}
		run, _ := taskstate.LatestRun(view)
		if run.ReviewFollowUp != nil {
			prior, _ := taskstate.LatestReview(view)
			if _, err := review.ResolvePausedTaskReviewPipeline(s.service.Paths, s.inv.base.Source.Repository, prior, s.inv.pipelineName); err != nil {
				return phaseSelection{}, err
			}
		}
		s.retryAdmission = &implementationAdmission{service: s.service, inv: s.inv, followUp: run.ReviewFollowUp}
	}
	return s.retryAdmission.next(ctx, current)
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
