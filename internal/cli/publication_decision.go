package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/spf13/cobra"
)

func publicationRecoveryPrompt(command *cobra.Command, reader *promptInput, terminal TerminalCapabilities) delivery.RecoveryPrompt {
	return func(taskID string, disclosure delivery.PublicationRecovery) (delivery.Answer, error) {
		output := command.ErrOrStderr()
		if _, err := fmt.Fprintf(output, "PUBLICATION RECOVERY\n%s\n", disclosure.Changes); err != nil {
			return nil, err
		}
		if err := requireOperatorInput(command, terminal, taskID); err != nil {
			return nil, err
		}
		if err := reader.showPrompt(output, "Recovery [r=restore saved input, discard displayed changes and retry, m=leave untouched for manual repair, c=continue from repaired clean checkout, q=pause]: "); err != nil {
			return nil, err
		}
		if err := command.Context().Err(); err != nil {
			return nil, operatorInteractionError(taskID, err)
		}
		answer, err := reader.readLine()
		if errors.Is(err, io.EOF) {
			return delivery.PauseAnswer{}, nil
		}
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "c":
			return delivery.ManualRepairAnswer{}, nil
		case "m":
			return delivery.LeaveUntouchedAnswer{}, nil
		case "r":
			return delivery.RestoreAnswer{}, nil
		default:
			return delivery.PauseAnswer{}, nil
		}
	}
}
