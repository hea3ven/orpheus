package review

import (
	"errors"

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

// ExecutionRequest selects exactly one execution alternative.
type ExecutionRequest struct {
	owner work.AttemptRef
	kind  executionKind
	step  string
}

// FreshExecution starts a new attempt at the first pipeline step.
func FreshExecution() ExecutionRequest {
	return ExecutionRequest{kind: executionFresh}
}

// ResumeExecution derives the continuation from a persisted waiting attempt.
// Waiting is derived from the actual owned step; resumption never persists a
// second running flag or cursor.
func ResumeExecution(paused taskstate.ReviewAttempt) ExecutionRequest {
	owner := paused.Steps[len(paused.Steps)-1].Address
	if owner.Step != nil {
		index := *owner.Step
		owner.Step = &index
	}
	request := ExecutionRequest{owner: owner, step: paused.Step}
	switch paused.Status {
	case taskstate.ReviewStatusBlocked:
		request.kind = executionLimit
	case taskstate.ReviewStatusWaitingForManual:
		request.kind = executionResumeStep
	case taskstate.ReviewStatusWaitingForAutomatedDecision:
		request.kind = executionResumeDecision
	}
	return request
}

// ContinueExecution retries an interrupted check or advances past an answered
// step without manufacturing another review attempt.
func ContinueExecution(attempt taskstate.ReviewAttempt) ExecutionRequest {
	last := attempt.Steps[len(attempt.Steps)-1]
	kind := executionContinue
	if last.Outcome == work.StepInterrupted {
		kind = executionRetryCheck
	}
	return ExecutionRequest{kind: kind, step: last.Name}
}

// Resumed reports whether the request continues a paused review.
func (r ExecutionRequest) Resumed() bool {
	return r.kind == executionResumeStep || r.kind == executionResumeDecision || r.kind == executionContinue || r.kind == executionRetryCheck || r.kind == executionLimit
}

// ResumesAutomatedDecision reports whether to present existing automated findings.
func (r ExecutionRequest) ResumesAutomatedDecision() bool {
	return r.kind == executionResumeDecision
}
