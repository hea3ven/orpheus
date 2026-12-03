package implementation

import (
	"context"
	"errors"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// PhaseOptions supplies Implementation's effects and reporting hooks.
type PhaseOptions struct {
	Runner          phaseexec.Runner
	OutputGit       OutputGit
	Probe           phaseexec.ProcessProbe
	ValidateOptions func(reviewControls bool) error
	BeforeCapture   func() error
	Finished        func(ExecutionFinished) error
	Inspected       func(phaseexec.AttachedExecutionInspection)
	StillActive     func() error
}

// Phase selects Implementation work for both successor admission and the saved
// effort. Next selects a durable reservation before it selects a launch.
type Phase struct {
	opts      PhaseOptions
	dispatch  *Dispatch
	entry     *DispatchStartOptions
	setup     gitmeta.TaskWorktreeSetupResult
	recovery  *ExecutionRecovery
	initial   bool
	capturing bool
}

// NewPhase resumes a saved implementation effort.
func NewPhase(opts PhaseOptions) *Phase {
	return &Phase{opts: opts, initial: true, recovery: &ExecutionRecovery{Trigger: "task_run", Probe: opts.Probe}}
}

// NewEntry selects admission operations for a new implementation effort.
func NewEntry(opts PhaseOptions, dispatch *Dispatch, entry DispatchStartOptions) *Phase {
	return &Phase{opts: opts, dispatch: dispatch, entry: &entry}
}

// UseCheckout supplies prepared context for the next implementation attempt.
func (s *Phase) UseCheckout(setup gitmeta.TaskWorktreeSetupResult) {
	s.setup, s.entry = setup, nil
}

// PhaseOutcome is a stop or a handoff for the workflow controller.
type PhaseOutcome interface{ phaseOutcome() }

type Stopped struct{}

// RetryRequested carries the original targets of an incomplete implementation.
type RetryRequested struct {
	FollowUp *taskstate.ReviewFollowUp
	Review   taskstate.ReviewAttempt
}

func (Stopped) phaseOutcome()          {}
func (CheckoutRequired) phaseOutcome() {}
func (OutputCaptured) phaseOutcome()   {}
func (RetryRequested) phaseOutcome()   {}

// PhaseSelection is the result of asking this phase for its next operation.
type PhaseSelection = phaseexec.Selection[struct{}, PhaseOutcome]

// Next selects one operation or hands off checkout, retry, or captured output.
func (s *Phase) Next(_ context.Context, current work.State) (PhaseSelection, error) {
	if s.entry != nil {
		selected, err := s.dispatch.Prepare(current, *s.entry)
		if err != nil {
			return PhaseSelection{}, err
		}
		if op, ok := selected.Operation(); ok {
			return phaseexec.Run[struct{}, PhaseOutcome](op), nil
		}
		checkout, _ := selected.Outcome()
		return phaseexec.Return[struct{}, PhaseOutcome](checkout), nil
	}
	if s.dispatch != nil {
		selected, err := s.dispatch.Next(current, s.setup)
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
	switch inspection.Condition {
	case phaseexec.AttachedExecutionLive, phaseexec.AttachedExecutionUnverifiable:
		if err := s.opts.ValidateOptions(false); err != nil {
			return PhaseSelection{}, false, err
		}
		return phaseexec.Return[struct{}, PhaseOutcome](Stopped{}), true, s.opts.StillActive()
	default:
		return PhaseSelection{}, false, nil
	}
}

func (s *Phase) capture(current work.State, owner work.AttemptRef) (PhaseSelection, error) {
	if s.initial {
		if err := s.opts.ValidateOptions(true); err != nil {
			return PhaseSelection{}, err
		}
	}
	output := Service{Git: s.opts.OutputGit}
	selected, err := output.Next(current, Intent{Owner: owner})
	if err != nil {
		return PhaseSelection{}, err
	}
	if op, ok := selected.Operation(); ok {
		if err := s.opts.BeforeCapture(); err != nil {
			return PhaseSelection{}, err
		}
		s.capturing = true
		return phaseexec.Run[struct{}, PhaseOutcome](op), nil
	}
	s.capturing = false
	outcome, _ := selected.Outcome()
	return phaseexec.Return[struct{}, PhaseOutcome](outcome), nil
}

// Execute applies Implementation's error policy to one selected operation.
func (s *Phase) Execute(ctx context.Context, current work.State, op phaseexec.Operation) (work.State, error) {
	if s.capturing {
		return ExecuteCapture(ctx, current, op, s.opts.Runner.Execute)
	}
	return s.opts.Runner.Execute(ctx, current, op)
}
