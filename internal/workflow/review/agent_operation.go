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
)

type reviewerCommand struct {
	output        StepOutput
	harness       string
	usage         taskstate.RecordRunUsageOptions
	usageReported bool
}

func (c *reviewerCommand) finishOutput(disposition OutputDisposition, report func(string, taskstate.RecordRunUsageOptions)) {
	c.output.finish(disposition)
	if c.usageReported || report == nil || c.usage.UsageCapture.Status != taskstate.UsageCaptureAmbiguous {
		return
	}
	c.usageReported = true
	report(c.harness, c.usage)
}

func (c *reviewerCommand) operation(opts PipelineRunOptions, step Step, prepared agent.PreparedExecution, checkCandidate CandidateCheck) phaseexec.Operation {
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
			if err := announceStepStarted(opts, step, heading); err != nil {
				_, recordErr := opts.AgentResults.Commit(context.WithoutCancel(ctx), ProcessChange(opts.Attempt.Attempt, step.Name, ProcessObservation{Address: execution.Address, Process: &work.StartFailedProcess{At: time.Now().UTC(), Reason: err.Error()}}))
				return phaseexec.Result{Err: fmt.Errorf("task run %s: run agent_review step %q: %w", opts.TaskID, step.Name, errors.Join(err, recordErr))}
			}
			c.output = openStepOutput(opts)
			runOpts := opts
			runOpts.Context = ctx
			result := launchAgentReview(runOpts, step, prepared, execution, c.output)
			c.harness = execution.Harness
			c.usage = result.Usage
			// A failed PID checkpoint still leaves process and usage facts to
			// record, but must not trigger a checkout check.
			var mutationErr error
			if !phaseexec.IsSaveError(result.Err) {
				mutationErr = checkCandidate()
			}
			recordErr := finishAgentReviewExecution(runOpts, step, execution.Address, result, mutationErr)
			processErr := result.Err
			if result.Started && result.Exit != nil && result.Exit.Code > 0 && ctx.Err() == nil {
				var exitError interface{ ExitCode() int }
				if errors.As(processErr, &exitError) && exitError.ExitCode() == result.Exit.Code && !phaseexec.IsSaveError(processErr) {
					processErr = nil // The pipeline evaluates the retained verdict after verification.
				}
			}
			err := errors.Join(processErr, mutationErr, recordErr)
			if err != nil {
				err = fmt.Errorf("task run %s: run agent_review step %q: %w", opts.TaskID, step.Name, err)
			}
			return phaseexec.Result{Err: err}
		}}, nil
	}}
}
