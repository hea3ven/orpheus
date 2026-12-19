package review

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

// ErrInvalidExecution means a pipeline request was rejected before execution.
// Callers must not mark the review failed or otherwise mutate it for this error.
var ErrInvalidExecution = errors.New("invalid review execution")

type executionKind uint8

const (
	executionFresh executionKind = iota + 1
	executionResumeStep
	executionResumeDecision
	executionContinue
	executionRetryCheck
	executionLimit
)

// ExecutionRequest selects exactly one execution alternative. Its zero value is
// invalid; use FreshExecution, ResumeExecution or ContinueExecution.
// Resume requests bind the waiting interaction to its attempt, pipeline and step.
type ExecutionRequest struct {
	owner    work.AttemptRef
	kind     executionKind
	attempt  int
	pipeline string
	step     string
}

// FreshExecution starts a new attempt at the first pipeline step.
func FreshExecution() ExecutionRequest {
	return ExecutionRequest{kind: executionFresh}
}

// ResumeExecution derives the continuation from a persisted waiting attempt.
// Waiting is derived from the actual owned step; resumption never persists a
// second running flag or cursor.
func ResumeExecution(pipeline Pipeline, paused taskstate.ReviewAttempt) (ExecutionRequest, error) {
	if len(paused.Steps) == 0 {
		return ExecutionRequest{}, fmt.Errorf("%w: waiting review has no actual owned step", ErrInvalidExecution)
	}
	owner := paused.Steps[len(paused.Steps)-1].Address
	if owner.Step != nil {
		index := *owner.Step
		owner.Step = &index
	}
	request := ExecutionRequest{owner: owner, attempt: paused.Attempt, pipeline: paused.Pipeline, step: paused.Step}
	switch paused.Status {
	case taskstate.ReviewStatusBlocked:
		request.kind = executionLimit
	case taskstate.ReviewStatusWaitingForManual:
		request.kind = executionResumeStep
	case taskstate.ReviewStatusWaitingForAutomatedDecision:
		request.kind = executionResumeDecision
	default:
		return ExecutionRequest{}, fmt.Errorf("%w: attempt %d is not waiting", ErrInvalidExecution, paused.Attempt)
	}
	if err := request.ValidateResume(pipeline, paused); err != nil {
		return ExecutionRequest{}, err
	}
	return request, nil
}

// ContinueExecution retries an interrupted check or advances past an answered
// step without manufacturing another review attempt.
func ContinueExecution(pipeline Pipeline, attempt taskstate.ReviewAttempt) (ExecutionRequest, error) {
	if attempt.Status != taskstate.ReviewStatusRunning || len(attempt.Steps) == 0 {
		return ExecutionRequest{}, fmt.Errorf("%w: no recorded step to continue", ErrInvalidExecution)
	}
	last := attempt.Steps[len(attempt.Steps)-1]
	kind := executionContinue
	if last.Outcome == work.StepInterrupted {
		kind = executionRetryCheck
	}
	request := ExecutionRequest{owner: last.Address, kind: kind, attempt: attempt.Attempt, pipeline: attempt.Pipeline, step: last.Name}
	if err := request.ValidateResume(pipeline, attempt); err != nil {
		return ExecutionRequest{}, err
	}
	return request, nil
}

// Resumed reports whether the request continues a paused review.
func (r ExecutionRequest) Resumed() bool {
	return r.kind == executionResumeStep || r.kind == executionResumeDecision || r.kind == executionContinue || r.kind == executionRetryCheck || r.kind == executionLimit
}

// ResumesAutomatedDecision reports whether to present existing automated findings.
func (r ExecutionRequest) ResumesAutomatedDecision() bool {
	return r.kind == executionResumeDecision
}

// ValidateResume checks the current waiting state before workflow resumes it.
func (r ExecutionRequest) ValidateResume(pipeline Pipeline, paused taskstate.ReviewAttempt) error {
	if !r.Resumed() {
		return fmt.Errorf("%w: expected a resume request", ErrInvalidExecution)
	}
	want := taskstate.ReviewStatusWaitingForManual
	if r.kind == executionContinue || r.kind == executionRetryCheck {
		want = taskstate.ReviewStatusRunning
	}
	if r.ResumesAutomatedDecision() {
		want = taskstate.ReviewStatusWaitingForAutomatedDecision
	}
	if r.kind == executionLimit && savedAgentCapStop(paused) {
		want = taskstate.ReviewStatusBlocked
	}
	if paused.Status != want {
		return fmt.Errorf("%w: attempt %d is %q, expected %q", ErrInvalidExecution, paused.Attempt, paused.Status, want)
	}
	return r.validateTarget(pipeline, paused)
}

// ValidateRunning checks the request against an attempt after startup or resume.
func (r ExecutionRequest) ValidateRunning(pipeline Pipeline, attempt taskstate.ReviewAttempt) error {
	if r.Resumed() {
		return r.ValidateResume(pipeline, attempt)
	}
	if attempt.Status != taskstate.ReviewStatusRunning {
		return fmt.Errorf("%w: attempt %d is not executable at its recorded boundary", ErrInvalidExecution, attempt.Attempt)
	}
	return r.validateTarget(pipeline, attempt)
}

func (r ExecutionRequest) validateTarget(pipeline Pipeline, attempt taskstate.ReviewAttempt) error {
	if attempt.Address.RepositoryID == "" || attempt.Address.TaskID == "" || attempt.Address.Workflow < 0 || attempt.Address.Phase < 0 || attempt.Address.Step != nil || attempt.Address.BranchSync != nil {
		return fmt.Errorf("%w: review requires its explicit workflow-owned parent address", ErrInvalidExecution)
	}
	if attempt.Attempt <= 0 || strings.TrimSpace(pipeline.Name) == "" || attempt.Pipeline != pipeline.Name || len(pipeline.Steps) == 0 {
		return fmt.Errorf("%w: attempt %d does not identify pipeline %q", ErrInvalidExecution, attempt.Attempt, pipeline.Name)
	}
	switch r.kind {
	case executionFresh:
		if r.attempt != 0 || r.pipeline != "" || r.step != "" {
			return fmt.Errorf("%w: fresh execution cannot carry a resume target", ErrInvalidExecution)
		}
		if attempt.Step != pipeline.Steps[0].Name || len(attempt.Steps) != 0 || len(attempt.Findings) != 0 {
			return fmt.Errorf("%w: fresh execution requires a new attempt at step one", ErrInvalidExecution)
		}
		return nil
	case executionResumeStep, executionResumeDecision, executionContinue, executionRetryCheck, executionLimit:
		if len(attempt.Steps) == 0 || !r.owner.Equal(attempt.Steps[len(attempt.Steps)-1].Address) || r.owner.Step == nil || *r.owner.Step != len(attempt.Steps)-1 || r.owner.RepositoryID != attempt.Address.RepositoryID || r.owner.TaskID != attempt.Address.TaskID || r.owner.Workflow != attempt.Address.Workflow || r.owner.Phase != attempt.Address.Phase || r.owner.BranchSync != nil {
			return fmt.Errorf("%w: resumed ownership address changed", ErrInvalidExecution)
		}
		if r.attempt != attempt.Attempt || r.pipeline != attempt.Pipeline || r.step != attempt.Step || strings.TrimSpace(r.step) == "" {
			return fmt.Errorf("%w: resume target does not match attempt %d at step %q", ErrInvalidExecution, attempt.Attempt, attempt.Step)
		}
	default:
		return fmt.Errorf("%w: execution alternative is required", ErrInvalidExecution)
	}
	return r.validateStep(pipeline, attempt)
}

func (r ExecutionRequest) validateStep(pipeline Pipeline, attempt taskstate.ReviewAttempt) error {
	index, err := pipelineStartIndex(pipeline, r.step)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidExecution, err)
	}
	step := pipeline.Steps[index]
	last := attempt.Steps[len(attempt.Steps)-1]
	if last.Name != step.Name || last.Kind != step.Kind {
		return fmt.Errorf("%w: review pipeline %q no longer contains current step %q with type %q; restore that name and type in config.yaml", ErrInvalidExecution, pipeline.Name, last.Name, last.Kind)
	}
	if r.kind == executionLimit && !savedAgentCapStop(attempt) {
		return fmt.Errorf("%w: not at repair limit", ErrInvalidExecution)
	}
	if r.kind == executionContinue || r.kind == executionLimit {
		return validateCompletedStep(attempt, step)
	}
	if r.kind == executionResumeStep {
		if step.Kind != KindManual {
			return fmt.Errorf("%w: pending step %q is not manual", ErrInvalidExecution, step.Name)
		}
		return nil
	}
	if step.Kind != KindCheck {
		return fmt.Errorf("%w: pending step %q is not a check", ErrInvalidExecution, step.Name)
	}
	if r.kind == executionRetryCheck {
		if last.Outcome != work.StepInterrupted {
			return fmt.Errorf("%w: check %q is not interrupted", ErrInvalidExecution, step.Name)
		}
		return nil
	}
	if len(automatedBlockersForStep(attempt, step.Name)) == 0 {
		return fmt.Errorf("%w: pending step %q has no active blockers", ErrInvalidExecution, step.Name)
	}
	return nil
}

func validatePipelineExecution(opts PipelineRunOptions, current work.State) error {
	if err := opts.Execution.ValidateRunning(opts.Pipeline, opts.Attempt); err != nil {
		return err
	}
	projected, err := taskstate.Project(current)
	if err != nil {
		return fmt.Errorf("%w: project current review: %w", ErrInvalidExecution, err)
	}
	latest, ok := taskstate.LatestReview(projected)
	if !ok || latest.Attempt != opts.Attempt.Attempt || !latest.Address.Equal(opts.Attempt.Address) {
		return fmt.Errorf("%w: latest review no longer matches attempt %d", ErrInvalidExecution, opts.Attempt.Attempt)
	}
	return opts.Execution.ValidateRunning(opts.Pipeline, latest)
}

func validateCompletedStep(attempt taskstate.ReviewAttempt, step Step) error {
	last := attempt.Steps[len(attempt.Steps)-1]
	if last.Kind != step.Kind {
		return fmt.Errorf("%w: completed step kind changed", ErrInvalidExecution)
	}
	if last.Execution != nil && last.Execution.Status == taskstate.RunStatusRunning {
		return fmt.Errorf("%w: reviewer is still active", ErrInvalidExecution)
	}
	if last.Kind == KindCheck && last.ExitCode == nil {
		return fmt.Errorf("%w: check is still active", ErrInvalidExecution)
	}
	return nil
}
