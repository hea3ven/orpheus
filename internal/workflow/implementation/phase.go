package implementation

import (
	"context"
	"errors"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// PhaseOptions supplies Implementation's effects and reporting hooks.
type PhaseOptions struct {
	Runner        phaseexec.Runner
	OutputGit     OutputGit
	Probe         phaseexec.ProcessProbe
	Reporter      progress.Reporter
	BeforeCapture func() error
	Finished      func(ExecutionFinished) error
	Inspected     func(phaseexec.AttachedExecutionInspection)
	StillActive   func() error
}

// Phase selects Implementation work for both a new effort in a prepared checkout
// and a saved effort. Next selects a durable reservation before it selects a launch.
type Phase struct {
	opts                   PhaseOptions
	dispatch               *Dispatch
	startOpts              *DispatchStartOptions
	recovery               *ExecutionRecovery
	reconciledInterruption bool
	launchedInVisit        bool
	capturedInVisit        bool
	resumedContextReported bool
	pendingCapture         *captureObservation
}

func (s *Phase) reporter() progress.Reporter {
	return progress.OrNop(s.opts.Reporter)
}

// NewPhase resumes a saved implementation effort.
func NewPhase(opts PhaseOptions) *Phase {
	return &Phase{opts: opts, recovery: &ExecutionRecovery{Trigger: "task_run", Probe: opts.Probe}}
}

// NewEntry selects operations for a new implementation effort in a prepared checkout.
func NewEntry(opts PhaseOptions, dispatch *Dispatch, entry DispatchStartOptions) *Phase {
	return &Phase{opts: opts, dispatch: dispatch, startOpts: &entry, launchedInVisit: true}
}

// PhaseOutcome is a stop or a handoff for the workflow controller.
type PhaseOutcome interface{ phaseOutcome() }

type Stopped struct{}

// RetryRequested carries the original targets of an incomplete implementation.
type RetryRequested struct {
	FollowUp *taskstate.ReviewFollowUp
	Review   taskstate.ReviewAttempt
}

func (Stopped) phaseOutcome()        {}
func (OutputCaptured) phaseOutcome() {}
func (RetryRequested) phaseOutcome() {}

// PhaseSelection is the result of asking this phase for its next operation.
type PhaseSelection = phaseexec.Selection[struct{}, PhaseOutcome]

// Next selects one operation or hands off retry or captured output.
func (s *Phase) Next(_ context.Context, current work.State) (PhaseSelection, error) {
	if s.dispatch != nil {
		selected, err := s.dispatch.Next(current, *s.startOpts)
		if err != nil {
			return PhaseSelection{}, err
		}
		if op, ok := selected.Operation(); ok {
			return phaseexec.Run[struct{}, PhaseOutcome](op), nil
		}
		finished, _ := selected.Outcome()
		if err := s.opts.Finished(finished); err != nil {
			return PhaseSelection{}, err
		}
		if !finished.Completed {
			return phaseexec.Return[struct{}, PhaseOutcome](Stopped{}), nil
		}
		s.dispatch = nil
	}
	if s.recovery != nil {
		if selected, handled, err := s.reconcile(current); err != nil || handled {
			return selected, err
		}
	}
	w := current.ActiveWorkflow()
	p, ok := w.LastPhase().(*work.ImplementationPhase)
	if !ok {
		return PhaseSelection{}, errors.New("implementation requires its saved effort")
	}
	if exit, ok := p.Execution.Process.(*work.ExitedProcess); ok && *exit.Code == 0 && p.Completion != nil {
		owner := work.AttemptRef{RepositoryID: current.RepositoryID, TaskID: current.TaskID, Workflow: len(current.Workflows) - 1, Phase: len(w.Phases) - 1}
		return s.capture(current, owner)
	}
	if !s.reconciledInterruption {
		if fields := priorAttemptContextFields(w, len(w.Phases)-1, p); len(fields) > 0 {
			if err := s.reporter().Context(fields...); err != nil {
				return PhaseSelection{}, err
			}
		}
	}
	view, err := taskstate.Project(current)
	if err != nil {
		return PhaseSelection{}, err
	}
	run, _ := taskstate.LatestRun(view)
	prior, _ := taskstate.LatestReview(view)
	return phaseexec.Return[struct{}, PhaseOutcome](RetryRequested{FollowUp: run.ReviewFollowUp, Review: prior}), nil
}

func (s *Phase) reconcile(current work.State) (PhaseSelection, bool, error) {
	selected, err := s.recovery.Next(current)
	if err != nil {
		return PhaseSelection{}, false, err
	}
	if op, ok := selected.Operation(); ok {
		return phaseexec.Run[struct{}, PhaseOutcome](op), true, nil
	}
	s.recovery = nil
	inspection, _ := selected.Outcome()
	s.opts.Inspected(inspection)
	reportRecoveryInspection(s.reporter(), current, inspection)
	switch inspection.Condition {
	case phaseexec.AttachedExecutionRecoverable:
		s.reconciledInterruption = true
		return PhaseSelection{}, false, nil
	case phaseexec.AttachedExecutionLive, phaseexec.AttachedExecutionUnverifiable:
		return phaseexec.Return[struct{}, PhaseOutcome](Stopped{}), true, s.opts.StillActive()
	default:
		return PhaseSelection{}, false, nil
	}
}

func (s *Phase) capture(current work.State, owner work.AttemptRef) (PhaseSelection, error) {
	output := Service{Git: s.opts.OutputGit}
	obs := &captureObservation{}
	selected, err := output.next(current, Intent{Owner: owner}, obs)
	if err != nil {
		return PhaseSelection{}, err
	}
	w := &current.Workflows[owner.Workflow]
	if op, ok := selected.Operation(); ok {
		if err := s.prepareCapture(w, owner.Phase); err != nil {
			return PhaseSelection{}, err
		}
		s.pendingCapture = obs
		return phaseexec.Run[struct{}, PhaseOutcome](op), nil
	}
	s.pendingCapture = nil
	if err := s.reportExistingOutput(w, owner.Phase); err != nil {
		return PhaseSelection{}, err
	}
	outcome, _ := selected.Outcome()
	return phaseexec.Return[struct{}, PhaseOutcome](outcome), nil
}

func (s *Phase) prepareCapture(w *work.Workflow, phaseIndex int) error {
	if !s.launchedInVisit && !s.resumedContextReported {
		if attempt := implementationAttemptNumber(w, phaseIndex); attempt > 1 {
			if err := s.reporter().Context(progress.Fieldf("Attempt", "%d", attempt)); err != nil {
				return err
			}
		}
		s.resumedContextReported = true
	}
	if s.opts.BeforeCapture != nil {
		return s.opts.BeforeCapture()
	}
	return nil
}

func (s *Phase) reportExistingOutput(w *work.Workflow, phaseIndex int) error {
	if s.capturedInVisit {
		return nil
	}
	rev, err := w.Revision(work.OutputRef{Phase: phaseIndex})
	if err != nil {
		return err
	}
	if err := s.reporter().Context(existingOutputContextFields(w, phaseIndex, rev)...); err != nil {
		return err
	}
	s.resumedContextReported = true
	return nil
}

// Execute applies Implementation's error policy to one selected operation.
func (s *Phase) Execute(ctx context.Context, current work.State, op phaseexec.Operation) (work.State, error) {
	if obs := s.pendingCapture; obs != nil {
		s.pendingCapture = nil
		saved, err := ExecuteCapture(ctx, current, op, s.opts.Runner.Execute)
		if err != nil {
			reportCaptureFailure(s.reporter(), current.TaskID, *obs)
			return saved, err
		}
		s.capturedInVisit = true
		reportCaptureSuccess(s.reporter(), saved, *obs)
		return saved, nil
	}
	return s.opts.Runner.Execute(ctx, current, op)
}
