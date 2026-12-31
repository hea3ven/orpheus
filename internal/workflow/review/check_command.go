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

// checkOperation reserves one automated check step, executes its command while
// streaming into the step's completion owner, and records the observed result.
func checkOperation(
	opts pipelineRunOptions,
	step Step,
	env map[string]string,
	completion *automatedStepCompletion,
) phaseexec.Operation {
	return phaseexec.Operation{Name: "run review check", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		changed, err := StepChange(opts.Attempt.Attempt, StepObservation{Address: opts.Attempt.Address, Kind: step.Kind, Name: step.Name, Command: commandLine(step)})(current)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		owner := opts.Attempt.Address
		index := len(current.ActiveWorkflow().LastPhase().(*work.ReviewPhase).Steps) - 1
		owner.Step = &index
		heading, err := progressStep(*current, owner)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		return phaseexec.Prepared{Changed: changed, Run: func(ctx context.Context) phaseexec.Result {
			return runCheckStep(ctx, opts, step, env, owner, heading, completion)
		}}, nil
	}}
}

func runCheckStep(
	ctx context.Context,
	opts pipelineRunOptions,
	step Step,
	env map[string]string,
	owner work.AttemptRef,
	heading progress.Step,
	completion *automatedStepCompletion,
) phaseexec.Result {
	if err := announceStep(opts, heading); err != nil {
		return phaseexec.Result{Update: checkResultChange(owner, nil, err, nil), Err: err}
	}
	output := completion.launchCheck(opts)
	runOpts := opts
	runOpts.Context = ctx
	startedAt := time.Now()
	exitCode, err := runStepCommandWithOutput(runOpts, step, env, output.Stdout, output.Stderr)
	exitedAt := time.Now()
	canceled := ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	var elapsed time.Duration
	var hasDuration bool
	if exitCode != nil {
		elapsed, hasDuration = phaseexec.ObservedDuration(startedAt, exitedAt)
	}
	var exitErr interface{ ExitCode() int }
	var findings []taskstate.ReviewFinding
	if errors.As(err, &exitErr) {
		findings = []taskstate.ReviewFinding{{Type: taskstate.FindingTypeBlocking, Title: fmt.Sprintf("Check %q failed", step.Name), Description: fmt.Sprintf("%s exited with status %d.", commandLine(step), exitErr.ExitCode()), Step: step.Name, SuggestedAction: "Inspect the check output, fix the issue, then rerun task run."}}
	}
	completion.recordCheckObservation(elapsed, hasDuration, canceled, err, exitErr)
	return phaseexec.Result{Update: checkResultChange(owner, exitCode, err, findings)}
}
