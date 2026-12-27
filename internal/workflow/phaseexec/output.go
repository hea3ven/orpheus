package phaseexec

import "io"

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
