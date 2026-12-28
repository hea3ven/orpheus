package review

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// Native error and output handles are invocation-local presentation data. The
// pending check and its actual result are committed by one ordinary operation.
type checkCommand struct {
	opts           PipelineRunOptions
	step           Step
	env            []string
	onLaunch       func()
	output         phaseexec.ProcessOutput
	ranCommand     bool
	outputFinished bool
	elapsed        time.Duration
	hasDuration    bool
	canceled       bool
	err            error
	exitErr        interface{ ExitCode() int }
	findings       []taskstate.ReviewFinding
}

func (c *checkCommand) finishOutput(mode phaseexec.OutputDisposition) {
	if c.outputFinished {
		return
	}
	c.outputFinished = true
	c.output.Close(mode)
}

func (c *checkCommand) operation() phaseexec.Operation {
	return phaseexec.Operation{Name: "run review check", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		changed, err := StepChange(c.opts.Attempt.Attempt, StepObservation{Address: c.opts.Attempt.Address, Kind: c.step.Kind, Name: c.step.Name, Command: commandLine(c.step)})(current)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		owner := c.opts.Attempt.Address
		index := len(current.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Steps) - 1
		owner.Step = &index
		heading, err := progressStep(*current, owner)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		return phaseexec.Prepared{Changed: changed, Run: func(ctx context.Context) phaseexec.Result {
			return c.run(ctx, owner, heading)
		}}, nil
	}}
}

func (c *checkCommand) run(ctx context.Context, owner work.AttemptRef, heading progress.Step) phaseexec.Result {
	if err := announceStep(c.opts, heading); err != nil {
		return phaseexec.Result{Update: checkResultChange(owner, nil, err, nil), Err: err}
	}
	c.output = openStepOutput(c.opts)
	c.ranCommand = true
	if c.onLaunch != nil {
		c.onLaunch()
	}
	opts := c.opts
	opts.Context = ctx
	startedAt := time.Now()
	exitCode, err := runStepCommandWithOutput(opts, c.step, c.env, c.output.Stdout, c.output.Stderr)
	exitedAt := time.Now()
	c.err = err
	c.canceled = ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	if exitCode != nil {
		c.elapsed, c.hasDuration = phaseexec.ObservedDuration(startedAt, exitedAt)
	}
	if errors.As(c.err, &c.exitErr) {
		c.findings = []taskstate.ReviewFinding{{Type: taskstate.FindingTypeBlocking, Title: fmt.Sprintf("Check %q failed", c.step.Name), Description: fmt.Sprintf("%s exited with status %d.", commandLine(c.step), c.exitErr.ExitCode()), Step: c.step.Name, SuggestedAction: "Inspect the check output, fix the issue, then rerun task run."}}
	}
	return phaseexec.Result{Update: checkResultChange(owner, exitCode, c.err, c.findings)}
}
