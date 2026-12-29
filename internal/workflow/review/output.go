package review

import (
	"errors"
	"io"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// Presentation supplies frontend-owned output routing and operator decision
// prompts for Task Review without exposing execution, pipeline, or continuation
// state.
type Presentation struct {
	Stdout io.Writer
	Stderr io.Writer

	OpenOutput           func() phaseexec.ProcessOutput
	ReportAmbiguousUsage func(string, taskstate.RecordRunUsageOptions)

	PromptPriorFindings     func(taskID string, blockers []FreshReviewBlocker) ([]FreshReviewBlockerDisposition, error)
	PromptManualStep        func(ManualStepPrompt) (ManualResult, error)
	PromptAutomatedBlockers func(taskID string, review AutomatedBlockerReview) ([]AutomatedBlockerDecision, error)
	PromptCheckoutRecovery  func(taskID string, failure CheckoutFailure) (bool, error)
}

func openStepOutput(opts pipelineRunOptions) phaseexec.ProcessOutput {
	if opts.Presentation.OpenOutput != nil {
		return opts.Presentation.OpenOutput()
	}
	return phaseexec.ProcessOutput{Stdout: opts.Presentation.Stdout, Stderr: opts.Presentation.Stderr}
}

// ErrPresentationUnavailable leaves unanswered decisions available for another frontend.
var ErrPresentationUnavailable = errors.New("workflow presentation unavailable")
