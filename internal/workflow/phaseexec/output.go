package phaseexec

import (
	"io"

	"github.com/hea3ven/orpheus/internal/taskstate"
)

// OutputDisposition reports the semantic reason to retain or clear captured
// process output. Terminal panels and rolling tails belong to the frontend.
type OutputDisposition string

const (
	OutputClear    OutputDisposition = "clear"
	OutputTail     OutputDisposition = "tail"
	OutputExpanded OutputDisposition = "expanded"
)

// ProcessOutput keeps raw child streams separate from decisions and progress.
// Finish is called once before permanent receipts or operator interaction,
// including failure and cancellation paths.
type ProcessOutput struct {
	Stdout io.Writer
	Stderr io.Writer
	Finish func(OutputDisposition)
}

// Close finishes the captured output with the chosen disposition.
func (o ProcessOutput) Close(disposition OutputDisposition) {
	if o.Finish != nil {
		o.Finish(disposition)
	}
}

// ProcessPresentation supplies reusable frontend-owned stream configuration,
// process output opening, and ambiguous-usage reporting shared across workflow
// phases. Each Open call creates independent output state and teardown for one
// child process.
type ProcessPresentation struct {
	Stdout io.Writer
	Stderr io.Writer

	OpenOutput           func(interactive bool) ProcessOutput
	ReportAmbiguousUsage func(string, taskstate.RecordRunUsageOptions)
}

// Open allocates independent output streams and teardown for one child process,
// falling back to Stdout and Stderr when OpenOutput is unset.
func (p ProcessPresentation) Open(interactive bool) ProcessOutput {
	if p.OpenOutput != nil {
		return p.OpenOutput(interactive)
	}
	return ProcessOutput{Stdout: p.Stdout, Stderr: p.Stderr}
}

// WarnAmbiguousUsage reports an ambiguous usage capture when a reporter is
// configured and the observation status is ambiguous.
func (p ProcessPresentation) WarnAmbiguousUsage(harness string, usage taskstate.RecordRunUsageOptions) {
	if p.ReportAmbiguousUsage != nil && usage.UsageCapture.Status == taskstate.UsageCaptureAmbiguous {
		p.ReportAmbiguousUsage(harness, usage)
	}
}
