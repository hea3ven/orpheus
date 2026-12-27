package review

import (
	"errors"

	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func openStepOutput(opts PipelineRunOptions) phaseexec.ProcessOutput {
	if opts.OpenOutput != nil {
		return opts.OpenOutput()
	}
	return phaseexec.ProcessOutput{Stdout: opts.Stdout, Stderr: opts.Stderr}
}

// ErrPresentationUnavailable leaves unanswered decisions available for another frontend.
var ErrPresentationUnavailable = errors.New("workflow presentation unavailable")
