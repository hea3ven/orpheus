package cli

import (
	"bufio"
	"fmt"
	"io"

	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

// promptInput owns the read-ahead for Orpheus prompts, not stdin for attached processes.
type promptInput struct {
	source   io.Reader
	buffered *bufio.Reader
	flush    func(io.Reader) (bool, error)
}

func newPromptInput(source io.Reader, terminal TerminalCapabilities) *promptInput {
	return &promptInput{source: source, buffered: bufio.NewReader(source), flush: terminal.withDefaults().FlushInput}
}

func (in *promptInput) showPrompt(output io.Writer, format string, args ...any) error {
	flushed, err := in.flush(in.source)
	if err != nil {
		return fmt.Errorf("clear terminal input before prompt: %w", err)
	}
	if flushed {
		// A read can fetch more than one line from the terminal.
		in.buffered.Reset(in.source)
	}
	_, err = fmt.Fprintf(output, format, args...)
	return err
}

func (in *promptInput) readLine() (string, error) {
	return in.buffered.ReadString('\n')
}

func requireOperatorInput(command *cobra.Command, terminal TerminalCapabilities, taskID string) error {
	if err := command.Context().Err(); err != nil {
		return operatorInteractionError(taskID, err)
	}
	if !terminal.withDefaults().InputIsTerminal(command.InOrStdin()) {
		return operatorInteractionError(taskID, nil)
	}
	return nil
}

func operatorInteractionError(taskID string, cause error) error {
	err := fmt.Errorf("%w for task %s; pending work is retained; rerun `orpheus task run %s` from an interactive terminal", review.ErrInteractionRequired, taskID, taskID)
	if cause != nil {
		return fmt.Errorf("%w: %w", err, cause)
	}
	return err
}
