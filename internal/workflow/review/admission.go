package review

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// Admission owns checkout admission, prior-finding input, reservation and
// executable configuration of the selected Review.
type Admission struct {
	Paths            state.Paths
	Repository       task.Repository
	Task             task.Task
	Git              AdmissionGit
	HasAgentLauncher bool
	Reporter         progress.Reporter

	checkout   *admittedCheckout
	prior      PriorFindings
	configured *AdmittedReview
}

// AdmissionMode distinguishes a fresh Review, continuation, and replacement of
// a paused check. Only replacement stops the preceding Review during admission.
type AdmissionMode uint8

const (
	AdmissionFresh AdmissionMode = iota
	AdmissionResume
	AdmissionReplacePausedCheck
)

// AdmissionIntent authorizes admission at the selected owner. It is never persisted.
type AdmissionIntent struct {
	Owner work.AttemptRef
	Mode  AdmissionMode
}

type AdmissionOutcome interface{ admissionOutcome() }

// AdmissionBlocked returns the preserved finding stop boundary to workflow.
type AdmissionBlocked struct {
	Target      tasktarget.Target
	Pipeline    Pipeline
	Interrupted bool
}

func (AdmissionBlocked) admissionOutcome() {}

// AdmittedReview identifies the exact executable Review and its target.
type AdmittedReview struct {
	Target      tasktarget.Target
	Review      taskstate.ReviewAttempt
	Pipeline    Pipeline
	AgentConfig agent.Config
	Execution   ExecutionRequest
}

// RevisionSelectionNotice describes a changed commit relative to the
// implementation handoff or the review whose check failed.
type RevisionSelectionNotice struct {
	ComparedTo       string
	AfterFailedCheck bool
	Selection        ReviewRevisionSelection
}

func (AdmittedReview) admissionOutcome() {}

// Next configures the selected execution, initializes Review when necessary,
// and returns its admitted state without entering another phase.
func (s *Admission) Next(current work.State, intent AdmissionIntent) (phaseexec.Selection[PriorFindingsRequest, AdmissionOutcome], error) {
	if s.checkout == nil {
		return phaseexec.Run[PriorFindingsRequest, AdmissionOutcome](s.inspect(intent)), nil
	}
	fresh := intent.Mode != AdmissionResume && isAdmissionInput(current, intent.Owner)
	if fresh && intent.Mode == AdmissionReplacePausedCheck && current.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Abort == nil {
		return phaseexec.Run[PriorFindingsRequest, AdmissionOutcome](s.stopPausedCheck(intent.Owner)), nil
	}
	if fresh {
		s.prior.Reporter = s.Reporter
		selected, err := s.prior.Next(current, intent.Owner)
		if err != nil {
			return phaseexec.Selection[PriorFindingsRequest, AdmissionOutcome]{}, err
		}
		if op, ok := selected.Operation(); ok {
			return phaseexec.Run[PriorFindingsRequest, AdmissionOutcome](op), nil
		}
		if request, ok := selected.Input(); ok {
			return phaseexec.Await[PriorFindingsRequest, AdmissionOutcome](request), nil
		}
		if outcome, _ := selected.Outcome(); outcome.Blocked || outcome.Interrupted {
			return phaseexec.Return[PriorFindingsRequest, AdmissionOutcome](AdmissionBlocked{Target: s.checkout.target, Pipeline: s.checkout.pipeline, Interrupted: outcome.Interrupted}), nil
		}
	}
	if s.configured == nil {
		return phaseexec.Run[PriorFindingsRequest, AdmissionOutcome](s.configure(intent)), nil
	}
	if fresh {
		return phaseexec.Run[PriorFindingsRequest, AdmissionOutcome](s.initialize(intent)), nil
	}
	owner := intent.Owner
	if intent.Mode != AdmissionResume {
		owner.Phase++
	}
	owner.Step = nil
	latest, err := reviewAt(current, owner)
	if err != nil {
		return phaseexec.Selection[PriorFindingsRequest, AdmissionOutcome]{}, err
	}
	ready := *s.configured
	if err := ready.Execution.ValidateRunning(ready.Pipeline, latest); err != nil {
		return phaseexec.Selection[PriorFindingsRequest, AdmissionOutcome]{}, err
	}
	ready.Review = latest
	return phaseexec.Return[PriorFindingsRequest, AdmissionOutcome](ready), nil
}

func (s *Admission) Respond(current work.State, id phaseexec.InputID, answer PriorFindingsAnswer) (phaseexec.Operation, error) {
	return s.prior.Respond(current, id, answer)
}

func isAdmissionInput(current work.State, owner work.AttemptRef) bool {
	w := current.ActiveWorkflow()
	return w != nil && owner.RepositoryID == current.RepositoryID && owner.TaskID == current.TaskID && owner.Workflow == len(current.Workflows)-1 && owner.Phase == len(w.Phases)-1 && owner.BranchSync == nil
}

func validateAdmissionInput(current work.State, owner work.AttemptRef) error {
	if !isAdmissionInput(current, owner) {
		return errors.New("review advancement is stale; current work changed")
	}
	switch phase := current.ActiveWorkflow().LastPhase().(type) {
	case *work.ImplementationPhase:
		if owner.Step == nil && phase.Output != nil {
			return nil
		}
	case *work.ReviewPhase:
		_, _, err := currentReview(&current, owner)
		return err
	}
	return errors.New("review requires captured implementation output")
}

func implementationOutputForAdmission(w *work.Workflow, owner work.AttemptRef) work.OutputRef {
	if prior, ok := w.LastPhase().(*work.ReviewPhase); ok {
		return prior.Scope.Output
	}
	return work.OutputRef{Phase: owner.Phase}
}

func (s *Admission) configure(intent AdmissionIntent) phaseexec.Operation {
	return phaseexec.Operation{Name: "configure selected review", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		var latest taskstate.ReviewAttempt
		if intent.Mode == AdmissionResume {
			var err error
			latest, err = reviewAt(*current, intent.Owner)
			if err != nil {
				return phaseexec.Prepared{}, err
			}
		} else if err := validateAdmissionInput(*current, intent.Owner); err != nil {
			return phaseexec.Prepared{}, err
		}
		return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
			ready, err := s.configuration(intent, latest)
			if err == nil {
				s.configured = &ready
			}
			return phaseexec.Result{Err: err}
		}}, nil
	}}
}

func (s *Admission) configuration(intent AdmissionIntent, paused taskstate.ReviewAttempt) (AdmittedReview, error) {
	if intent.Mode != AdmissionResume {
		return s.prepareConfiguration(s.checkout.pipeline, s.checkout.pipeline, FreshExecution())
	}
	pipeline, err := ResolvePausedTaskReviewPipeline(s.Paths, paused)
	if err != nil {
		return AdmittedReview{}, fmt.Errorf("task run %s: %w", s.Task.ID, err)
	}
	start, err := ContinuationIndex(pipeline, paused)
	if err != nil {
		return AdmittedReview{}, err
	}
	remaining := pipeline
	remaining.Steps = pipeline.Steps[start:]
	request := FreshExecution()
	switch {
	case len(paused.Steps) == 0:
		pipeline = remaining
	case paused.Status == taskstate.ReviewStatusRunning:
		request, err = ContinueExecution(pipeline, paused)
		if request.kind == executionContinue {
			remaining.Steps = pipeline.Steps[start+1:]
		}
	default:
		request, err = ResumeExecution(pipeline, paused)
		if savedAgentCapStop(paused) {
			remaining.Steps = nil
		}
	}
	if err != nil {
		return AdmittedReview{}, err
	}
	return s.prepareConfiguration(pipeline, remaining, request)
}

func (s *Admission) prepareConfiguration(pipeline, remaining Pipeline, request ExecutionRequest) (AdmittedReview, error) {
	ready := AdmittedReview{Target: s.checkout.target, Pipeline: pipeline, Execution: request}
	config, err := ResolveReviewAgentConfig(s.Paths, remaining)
	if err != nil {
		return ready, fmt.Errorf("task run %s: %w", s.Task.ID, err)
	}
	if UsesAgentReview(remaining) && !s.HasAgentLauncher {
		return ready, fmt.Errorf("task run %s: review agent launcher is required", s.Task.ID)
	}
	ready.AgentConfig = config
	return ready, nil
}

func (s *Admission) initialize(intent AdmissionIntent) phaseexec.Operation {
	owner := intent.Owner
	return phaseexec.Operation{Name: "reserve task review", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		if err := validateAdmissionInput(*current, owner); err != nil {
			return phaseexec.Prepared{}, err
		}
		w := current.ActiveWorkflow()
		output := implementationOutputForAdmission(w, owner)
		effort := w.Phases[output.Phase].(*work.ImplementationPhase)
		destinationBranch := s.Repository.DefaultBranch
		if fixed := w.FixedDestination(); fixed != nil {
			destinationBranch = fixed.Branch
		}
		version := current.Version
		options := Reservation{
			Pipeline: s.configured.Pipeline.Name, Contract: capturedContract(s.configured.Pipeline),
			Scope:           work.ReviewScope{Requirements: CaptureRequirements(s.Task), Output: output, DeltaFrom: effort.Input},
			ExpectedVersion: &version,
		}
		options.Scope.Selected = s.checkout.selected
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			destination, err := revisions.ObserveDestination(ctx, s.Git, s.configured.Target.Worktree, destinationBranch)
			if err != nil {
				return phaseexec.BeforeEffect(nil, err)
			}
			if intent.Mode != AdmissionReplacePausedCheck {
				if err := s.reportSelection(); err != nil {
					return phaseexec.BeforeEffect(nil, err)
				}
			}
			options.Scope.Destination = &destination
			return phaseexec.BeforeEffect(ReserveChange(options), nil)
		}}, nil
	}}
}

// CaptureRequirements formats the task facts retained when a new review is reserved.
func CaptureRequirements(item task.Task) string {
	sections := []string{"Title: " + item.Title, "Description:\n" + item.Description}
	if strings.TrimSpace(item.Design) != "" {
		sections = append(sections, "Design:\n"+item.Design)
	}
	return strings.Join(append(sections, "Acceptance criteria:\n"+item.AcceptanceCriteria), "\n\n")
}

// Stop the old assessment before accepting prior-finding dispositions. A
// disposition for the new review must never authorize continuing or publishing
// the old revision if fresh admission is interrupted.
func (s *Admission) stopPausedCheck(owner work.AttemptRef) phaseexec.Operation {
	return phaseexec.Operation{Name: "stop paused check for changed revision", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		waiting, err := waitingForAutomatedDecision(*current, owner)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		if !waiting {
			return phaseexec.Prepared{}, errors.New("check no longer awaits a finding decision")
		}
		return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
			if err := s.reportSelection(); err != nil {
				return phaseexec.Result{Err: err}
			}
			notice := s.checkout.notice
			reason := fmt.Sprintf("task branch changed from %s to %s after the failed check", notice.ComparedTo, notice.Selection.Revision.Commit)
			return phaseexec.Result{Update: AbortChange(owner, reason)}
		}}, nil
	}}
}

// Report before saving: resuming a reserved review does not repeat the notice.
func (s *Admission) reportSelection() error {
	if s.checkout.notice == nil {
		return nil
	}
	if s.Reporter == nil {
		return errors.New("review revision selection requires a progress reporter")
	}
	if err := s.Reporter.Context(selectionDisclosureFields(*s.checkout.notice)...); err != nil {
		return fmt.Errorf("%w: report selected review revision: %w", ErrPresentationUnavailable, err)
	}
	return nil
}

func capturedContract(pipeline Pipeline) work.ReviewContract {
	contract := work.ReviewContract{PipelineKey: pipeline.Name, BuiltinManual: pipeline.builtinManual}
	for _, step := range pipeline.Steps {
		contract.Slots = append(contract.Slots, work.ReviewSlot{Kind: work.ReviewStepKind(step.Kind), ConfigKey: step.Name})
	}
	return contract
}

// The complete contract and exact scope retain their existing persisted shape.
// ReserveChange retains a selected review subject and its complete contract.
func ReserveChange(options Reservation) phaseexec.Change {
	if options.StartedAt.IsZero() {
		options.StartedAt = time.Now().UTC()
	}
	return func(current *work.State) (bool, error) {
		if options.ExpectedVersion != nil && current.Version != *options.ExpectedVersion {
			return false, errors.New("review reservation is stale; current work changed")
		}
		w := current.ActiveWorkflow()
		if w == nil || w.Context() == nil {
			return false, errors.New("review requires an established workflow context")
		}
		if len(options.Contract.Slots) == 0 || options.Contract.PipelineKey != options.Pipeline {
			return false, errors.New("review requires its complete captured pipeline contract")
		}
		contract := len(w.ReviewContracts)
		w.ReviewContracts = append(w.ReviewContracts, options.Contract)
		w.Phases = append(w.Phases, &work.ReviewPhase{Contract: contract, Scope: options.Scope, StartedAt: options.StartedAt})
		return true, nil
	}
}
