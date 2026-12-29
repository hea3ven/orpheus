package review

import (
	"context"
	"errors"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// automatedStepCompletion owns post-launch rolling output finalization and
// terminal progress receipt eligibility for one automated Review Step (check
// or agent_review). It keeps automated check and Review-Agent Step observations
// distinct while enforcing three shared invariants:
//   - rolling output is finalized once before any terminal receipt or recovery
//     disclosure,
//   - output is cleared only after authoritative checkout verification succeeds
//     for a verified pass or approval, and
//   - each applicable terminal receipt is emitted once.
type automatedStepCompletion struct {
	taskID               string
	reporter             progress.Reporter
	reportAmbiguousUsage func(string, taskstate.RecordRunUsageOptions)
	verification         *checkoutVerification

	output          phaseexec.ProcessOutput
	outputFinished  bool
	receiptReported bool

	check    *checkCompletion
	reviewer *reviewerCompletion
}

type checkCompletion struct {
	elapsed     time.Duration
	hasDuration bool
	canceled    bool
	err         error
	exitErr     interface{ ExitCode() int }
	resultSaved bool
}

type reviewerCompletion struct {
	address     work.AttemptRef
	startedAt   time.Time
	harness     string
	result      agent.ExecutionResult
	canceled    bool
	processErr  error
	checkoutErr error
	record      reviewerExecutionRecord
}

func newAutomatedStepCompletion(opts pipelineRunOptions, verification *checkoutVerification) *automatedStepCompletion {
	return &automatedStepCompletion{
		taskID:               opts.TaskID,
		reporter:             progress.OrNop(opts.Reporter),
		reportAmbiguousUsage: opts.Presentation.ReportAmbiguousUsage,
		verification:         verification,
	}
}

func (c *automatedStepCompletion) launched() bool {
	return c.check != nil || c.reviewer != nil
}

func (c *automatedStepCompletion) beginLaunch(opts pipelineRunOptions) phaseexec.ProcessOutput {
	c.output = openStepOutput(opts)
	*c.verification = checkoutUnverified
	return c.output
}

func (c *automatedStepCompletion) launchCheck(opts pipelineRunOptions) phaseexec.ProcessOutput {
	c.check = &checkCompletion{}
	return c.beginLaunch(opts)
}

func (c *automatedStepCompletion) recordCheckObservation(
	elapsed time.Duration,
	hasDuration bool,
	canceled bool,
	err error,
	exitErr interface{ ExitCode() int },
) {
	c.check.elapsed = elapsed
	c.check.hasDuration = hasDuration
	c.check.canceled = canceled
	c.check.err = err
	c.check.exitErr = exitErr
}

func (c *automatedStepCompletion) markCheckResultSaved() {
	c.check.resultSaved = true
}

func (c *automatedStepCompletion) checkResult() (interface{ ExitCode() int }, error) {
	return c.check.exitErr, c.check.err
}

func (c *automatedStepCompletion) launchReviewer(
	opts pipelineRunOptions,
	address work.AttemptRef,
	startedAt time.Time,
	harness string,
) phaseexec.ProcessOutput {
	c.reviewer = &reviewerCompletion{
		address:   address,
		startedAt: startedAt,
		harness:   harness,
	}
	return c.beginLaunch(opts)
}

func (c *automatedStepCompletion) recordReviewerCheckoutVerification(err error) {
	if err == nil {
		*c.verification = checkoutVerified
	} else {
		*c.verification = checkoutVerificationFailed
	}
	c.reviewer.checkoutErr = err
}

func (c *automatedStepCompletion) recordReviewerExecution(
	result agent.ExecutionResult,
	canceled bool,
	processErr error,
	record reviewerExecutionRecord,
) {
	c.reviewer.result = result
	c.reviewer.canceled = canceled
	c.reviewer.processErr = processErr
	c.reviewer.record = record
}

func (c *automatedStepCompletion) finalized() bool {
	return c.outputFinished
}

func (c *automatedStepCompletion) finalizeOutput(disposition phaseexec.OutputDisposition) {
	if !c.launched() || c.outputFinished {
		return
	}
	if disposition == phaseexec.OutputClear && *c.verification != checkoutVerified {
		disposition = phaseexec.OutputExpanded
	}
	c.outputFinished = true
	c.output.Close(disposition)
	if c.reviewer != nil && c.reportAmbiguousUsage != nil && c.reviewer.result.Usage.UsageCapture.Status == taskstate.UsageCaptureAmbiguous {
		c.reportAmbiguousUsage(c.reviewer.harness, c.reviewer.result.Usage)
	}
}

func (c *automatedStepCompletion) emitOnce(outcome progress.Outcome) {
	if c.receiptReported {
		return
	}
	c.receiptReported = true
	c.reporter.Outcome(outcome)
}

func (c *automatedStepCompletion) emitReviewerOutcomes(current work.State, primary progress.Outcome) {
	if c.receiptReported {
		return
	}
	c.receiptReported = true
	c.reporter.Outcome(primary)
	state := current
	if c.reviewer.record.committed.RepositoryID != "" &&
		(state.RepositoryID == "" || c.reviewer.record.committed.Version >= state.Version) {
		state = c.reviewer.record.committed
	}
	if w := workflowAt(state, c.reviewer.address); w != nil {
		if outcome, ok := StepThreadActivity(w, c.reviewer.address).Outcome(); ok {
			c.reporter.Outcome(outcome)
		}
	}
	if outcome, ok := c.reviewer.record.usage.Outcome(); ok {
		c.reporter.Outcome(outcome)
	}
}

// completeCheck finalizes rolling output and emits the verified terminal
// outcome for an automated check after post-execution checkout verification.
func (c *automatedStepCompletion) completeCheck() {
	if c.check.err == nil && !c.check.canceled && c.check.resultSaved && *c.verification == checkoutVerified {
		c.finalizeOutput(phaseexec.OutputClear)
		c.emitOnce(checkPassOutcome(c.check))
		return
	}
	c.finalizeOutput(phaseexec.OutputExpanded)
	if c.check.err != nil {
		c.emitOnce(checkFailureOutcome(c.taskID, c.check))
	}
}

// completeReviewer finalizes rolling output and emits the verified verdict or
// missing-verdict outcome, thread activity, and confirmed usage for a
// Review-Agent Step after post-execution verification and persistence succeed.
func (c *automatedStepCompletion) completeReviewer(current work.State, status taskstate.ReviewStatus) {
	if status == taskstate.ReviewStatusFailed {
		c.finalizeOutput(phaseexec.OutputExpanded)
		if outcome, ok := reviewerMissingVerdictOutcome(c.taskID, c.reviewer); ok {
			c.emitReviewerOutcomes(current, outcome)
		}
		return
	}
	outcome, approved, ok := reviewerVerifiedOutcome(current, c.reviewer)
	switch {
	case ok && approved && *c.verification == checkoutVerified:
		c.finalizeOutput(phaseexec.OutputClear)
		c.emitReviewerOutcomes(current, outcome)
	case ok && !approved:
		c.finalizeOutput(phaseexec.OutputExpanded)
		c.emitReviewerOutcomes(current, outcome)
	default:
		c.finalizeOutput(phaseexec.OutputExpanded)
	}
}

// finishSaveError finalizes rolling output as expanded and reports the
// applicable persistence or failure outcome when a workflow state save fails.
// When an automated check's result save fails alongside a command error, both
// errors are joined for the caller.
func (c *automatedStepCompletion) finishSaveError(current work.State, contextCanceled bool, cause error) error {
	if !c.launched() {
		return cause
	}
	c.finishFailure(current, contextCanceled, cause)
	if c.check != nil && !c.check.resultSaved && c.check.err != nil {
		return errors.Join(cause, c.check.err)
	}
	return cause
}

// finishFailure finalizes rolling output as expanded and reports the
// applicable failure, cancellation, verification, or unsaved-result outcome
// once for a launched automated step.
func (c *automatedStepCompletion) finishFailure(current work.State, contextCanceled bool, cause error) {
	if !c.launched() {
		return
	}
	c.finalizeOutput(phaseexec.OutputExpanded)
	switch {
	case c.reviewer != nil:
		c.emitReviewerOutcomes(current, reviewerFailureOutcome(c.taskID, c.reviewer, contextCanceled, cause))
	case c.check != nil:
		if !c.check.resultSaved {
			c.emitOnce(checkResultUnsavedOutcome(c.taskID, c.check))
			return
		}
		if c.check.err != nil {
			c.emitOnce(checkFailureOutcome(c.taskID, c.check))
		}
	}
}

func withCheckDuration(outcome progress.Outcome, c *checkCompletion) progress.Outcome {
	if c.hasDuration {
		return outcome.WithDuration(c.elapsed)
	}
	return outcome
}

func checkPassOutcome(c *checkCompletion) progress.Outcome {
	return withCheckDuration(progress.Success("Passed"), c)
}

func checkFailureOutcome(taskID string, c *checkCompletion) progress.Outcome {
	if c.canceled {
		return withCheckDuration(progress.Warning("Check canceled").WithDetails(
			progress.Fieldf("Retry with", "orpheus task run %s", taskID),
		), c)
	}
	if c.exitErr != nil {
		code := c.exitErr.ExitCode()
		var outcome progress.Outcome
		if code < 0 {
			outcome = progress.Failure("Terminated by signal")
		} else {
			outcome = progress.Failure("Failed with exit code %d", code)
		}
		return withCheckDuration(outcome, c)
	}
	return progress.Failure("Failed to start").WithDetails(
		progress.Fieldf("Retry with", "orpheus task run %s", taskID),
	)
}

func checkResultUnsavedOutcome(taskID string, c *checkCompletion) progress.Outcome {
	return withCheckDuration(progress.Warning("Check result not saved; outcome unknown").WithDetails(
		progress.Fieldf("Next", "confirm the command has stopped, then retry `orpheus task run %s`", taskID),
	), c)
}

func workflowAt(current work.State, owner work.AttemptRef) *work.Workflow {
	if current.RepositoryID == "" || owner.RepositoryID != current.RepositoryID || owner.TaskID != current.TaskID ||
		owner.Workflow < 0 || owner.Workflow >= len(current.Workflows) {
		return nil
	}
	return &current.Workflows[owner.Workflow]
}

func reviewerVerifiedOutcome(current work.State, c *reviewerCompletion) (outcome progress.Outcome, approved bool, ok bool) {
	if c.address.Step == nil {
		return progress.Outcome{}, false, false
	}
	_, p, err := currentReview(&current, c.address)
	if err != nil {
		return progress.Outcome{}, false, false
	}
	stepIndex := *c.address.Step
	step, isAgent := p.Steps[stepIndex].(*work.AgentReviewStep)
	if !isAgent || step == nil || step.Verdict == nil {
		return progress.Outcome{}, false, false
	}
	stepOutcome := p.StepOutcome(stepIndex)
	switch {
	case stepOutcome == work.StepPassed && step.Verdict.Decision == work.VerdictApprove:
		outcome = progress.Success("Approved")
		approved = true
	case stepOutcome == work.StepChangesRequired && step.Verdict.Decision == work.VerdictSendBack:
		outcome = progress.SendBack("Sent back for changes")
	default:
		return progress.Outcome{}, false, false
	}
	return phaseexec.WithObservedProcessDuration(outcome, step.Execution.StartedAt, c.result.Exit), approved, true
}

func reviewerMissingVerdictOutcome(taskID string, c *reviewerCompletion) (progress.Outcome, bool) {
	if c.result.Exit == nil {
		return progress.Outcome{}, false
	}
	retry := progress.Fieldf("Retry with", "orpheus task run %s", taskID)
	outcome := progress.Failure("Reviewer submitted no usable verdict")
	if c.result.Exit.Code > 0 {
		outcome = progress.Failure("Reviewer exited with exit code %d without a usable verdict", c.result.Exit.Code)
	}
	return phaseexec.WithObservedProcessDuration(outcome, c.startedAt, c.result.Exit).WithDetails(retry), true
}

func reviewerFailureOutcome(taskID string, c *reviewerCompletion, contextCanceled bool, cause error) progress.Outcome {
	retry := progress.Fieldf("Retry with", "orpheus task run %s", taskID)
	inspectAndRetry := progress.Fieldf("Next", "confirm the reviewer has stopped, then inspect `orpheus task show review %s` before retrying `orpheus task run %s`", taskID, taskID)

	if !c.result.Started {
		return progress.Failure("Reviewer failed to start").WithDetails(retry)
	}
	if c.result.Exit == nil {
		return progress.Warning("Reviewer process outcome unknown").WithDetails(
			progress.Fieldf("Next", "inspect `orpheus task show review %s` before retrying `orpheus task run %s`", taskID, taskID),
		)
	}

	var outcome progress.Outcome
	switch {
	case c.record.terminalErr != nil:
		outcome = progress.Warning("Reviewer result not saved; outcome unknown").WithDetails(inspectAndRetry)
	case phaseexec.IsSaveError(c.processErr):
		outcome = progress.Warning("Reviewer process checkpoint not saved; outcome unknown").WithDetails(inspectAndRetry)
	case c.checkoutErr != nil:
		if classifyCheckoutFailure(c.checkoutErr) == work.CheckoutFailureInspection {
			outcome = progress.Warning("Checkout verification failed")
		} else {
			outcome = progress.Failure("Reviewer modified read-only checkout")
		}
	case c.canceled:
		outcome = progress.Warning("Reviewer canceled").WithDetails(retry)
	case c.result.Exit.Code < 0:
		outcome = progress.Failure("Reviewer terminated by signal").WithDetails(retry)
	case c.processErr != nil:
		outcome = reviewerProcessErrorOutcome(c, retry)
	case c.record.usageErr != nil:
		outcome = progress.Warning("Reviewer usage not saved; review stopped").WithDetails(retry)
	case errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || contextCanceled:
		outcome = progress.Warning("Reviewer canceled").WithDetails(retry)
	default:
		outcome = progress.Warning("Reviewer verification failed; outcome unknown").WithDetails(inspectAndRetry)
	}
	return phaseexec.WithObservedProcessDuration(outcome, c.startedAt, c.result.Exit)
}

func reviewerProcessErrorOutcome(c *reviewerCompletion, retry progress.Field) progress.Outcome {
	if c.result.Exit.Code == 0 {
		return progress.Failure("Reviewer execution failed").WithDetails(retry)
	}
	return progress.Failure("Reviewer exited with error").WithDetails(retry)
}
