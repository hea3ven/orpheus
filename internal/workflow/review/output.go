package review

import (
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func openStepOutput(opts PipelineRunOptions) phaseexec.ProcessOutput {
	if opts.OpenOutput != nil {
		return opts.OpenOutput()
	}
	return phaseexec.ProcessOutput{Stdout: opts.Stdout, Stderr: opts.Stderr}
}

func notifyStepStarted(opts PipelineRunOptions, step Step) error {
	if opts.StepStarted != nil {
		if err := opts.StepStarted(step); err != nil {
			return fmt.Errorf("%w: %w", ErrPresentationUnavailable, err)
		}
	}
	return nil
}

// ErrPresentationUnavailable leaves unanswered decisions available for another frontend.
var ErrPresentationUnavailable = errors.New("workflow presentation unavailable")
