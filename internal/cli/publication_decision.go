package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/spf13/cobra"
)

func presentPublicationRecovery(command *cobra.Command, controller workflow.Controller, reader *promptInput, view workflow.View, terminal TerminalCapabilities) (workflow.View, error) {
	if err := controller.Progress(workflow.Progress{View: view}); err != nil {
		return view, err
	}
	disclosure, err := controller.InspectPublicationRecovery(command.Context(), view.Pending.ID)
	if err != nil {
		return view, err
	}
	if _, err := fmt.Fprintf(command.ErrOrStderr(), "PUBLICATION RECOVERY\n%s\n", disclosure.Changes); err != nil {
		return view, err
	}
	if err := requireOperatorInput(command, terminal, view.TaskID); err != nil {
		return view, err
	}
	if err := reader.showPrompt(command.ErrOrStderr(), "Recovery [r=restore saved input, discard displayed changes and retry, m=leave untouched for manual repair, c=continue from repaired clean checkout, q=pause]: "); err != nil {
		return view, err
	}
	answer, err := reader.readLine()
	if errors.Is(err, io.EOF) {
		return view, nil
	}
	if err != nil {
		return view, err
	}
	if strings.TrimSpace(strings.ToLower(answer)) == "c" {
		return controller.Respond(command.Context(), view.Pending.ID, delivery.ManualRepairAnswer{})
	}
	if strings.TrimSpace(strings.ToLower(answer)) != "r" {
		return view, nil
	}
	return controller.Respond(command.Context(), view.Pending.ID, delivery.RestoreAnswer{Checkout: disclosure})
}
