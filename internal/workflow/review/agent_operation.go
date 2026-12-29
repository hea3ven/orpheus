package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

func reviewerOperation(
	opts pipelineRunOptions,
	step Step,
	prepared agent.PreparedExecution,
	checkCandidate CandidateCheck,
	completion *automatedStepCompletion,
) phaseexec.Operation {
	return phaseexec.Operation{Name: "run review agent", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		execution := prepared.Execution()
		execution.StartedAt, execution.SupervisorPID = time.Now().UTC(), os.Getpid()
		changed, err := StepChange(opts.Attempt.Attempt, StepObservation{Address: opts.Attempt.Address, Kind: step.Kind, Name: step.Name, Execution: &execution, RequiresVerdict: true})(current)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		index := len(current.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Steps) - 1
		execution.Address = opts.Attempt.Address
		execution.Address.Step = &index
		heading, err := progressStep(*current, execution.Address)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		return phaseexec.Prepared{Changed: changed, ReloadAfterEffect: true, Run: func(ctx context.Context) phaseexec.Result {
			return runReviewerStep(ctx, opts, step, prepared, execution, heading, checkCandidate, completion)
		}}, nil
	}}
}

func runReviewerStep(
	ctx context.Context,
	opts pipelineRunOptions,
	step Step,
	prepared agent.PreparedExecution,
	execution taskstate.AgentExecution,
	heading progress.Step,
	checkCandidate CandidateCheck,
	completion *automatedStepCompletion,
) phaseexec.Result {
	if err := announceStep(opts, heading); err != nil {
		_, recordErr := opts.AgentResults.Commit(context.WithoutCancel(ctx), ProcessChange(ProcessObservation{Address: execution.Address, Process: &work.StartFailedProcess{At: time.Now().UTC(), Reason: err.Error()}}))
		return phaseexec.Result{Err: fmt.Errorf("task run %s: run agent_review step %q: %w", opts.TaskID, step.Name, errors.Join(err, recordErr))}
	}
	output := completion.launchReviewer(opts, execution.Address, execution.StartedAt, execution.Harness)
	runOpts := opts
	runOpts.Context = ctx
	result := launchAgentReview(runOpts, step, prepared, execution, output)
	canceled := ctx.Err() != nil || errors.Is(result.Err, context.Canceled) || errors.Is(result.Err, context.DeadlineExceeded)
	// A failed PID checkpoint still leaves process and usage facts to
	// record, but must not trigger a checkout check.
	var checkoutErr error
	if !phaseexec.IsSaveError(result.Err) {
		checkoutErr = checkCandidate()
		completion.recordReviewerCheckoutVerification(checkoutErr)
	}
	rec := recordAgentReviewExecution(runOpts, step, execution.Address, result, checkoutErr)
	var update phaseexec.Change
	if result.Started && result.Exit == nil && checkoutErr != nil {
		update = ReadOnlyFailureChange(execution.Address, checkoutErr)
	}
	processErr := result.Err
	if result.Started && result.Exit != nil && result.Exit.Code > 0 && ctx.Err() == nil {
		var exitError interface{ ExitCode() int }
		if errors.As(processErr, &exitError) && exitError.ExitCode() == result.Exit.Code && !phaseexec.IsSaveError(processErr) {
			processErr = nil // The pipeline evaluates the retained verdict after verification.
		}
	}
	completion.recordReviewerExecution(result, canceled, processErr, rec)
	err := errors.Join(processErr, checkoutErr, rec.err)
	if err != nil {
		err = fmt.Errorf("task run %s: run agent_review step %q: %w", opts.TaskID, step.Name, err)
	}
	return phaseexec.Result{Update: update, Err: err}
}
