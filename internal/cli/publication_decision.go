package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/spf13/cobra"
)

// Publication prompting records decisions through the typed boundary. The caller
// advances only after a successful answer, never on pause or unavailable input.
func presentPublicationDecision(command *cobra.Command, controller workflow.Controller, reader *promptInput, view workflow.View, terminal TerminalCapabilities) (workflow.View, error) {
	for view.Pending != nil && (view.Pending.ID.Kind == workflow.InteractionPublication || view.Pending.ID.Kind == workflow.InteractionPublicationRecovery) {
		if err := controller.Progress(workflow.Progress{View: view}); err != nil {
			return view, err
		}
		if view.Pending.ID.Kind == workflow.InteractionPublicationRecovery {
			next, err := presentPublicationRecovery(command, controller, reader, view, terminal)
			return next, err
		}
		if _, err := fmt.Fprintln(command.ErrOrStderr(), renderPublicationContent(view.PublicationContent)); err != nil {
			return view, err
		}
		if view.Publication.Input.Provenance != work.InputReviewed {
			if _, err := fmt.Fprintf(command.ErrOrStderr(), "NOTICE: publication input differs from reviewed output; it has not passed that review.\nReviewed commit: %s\nActual input: %s (tree %s)\nRelationship: %s\nChanges from review:\n%s\nChoose p to publish despite this review gap, or q to pause.\n", view.Revision.Code.Commit, view.Publication.Input.Code.Commit, view.Publication.Input.Code.Tree, view.Publication.Comparison.Relationship, view.Publication.Comparison.Changes); err != nil {
				return view, err
			}
		}
		if err := requireOperatorInput(command, terminal, view.TaskID); err != nil {
			return view, err
		}
		response, err := promptPublicationResponse(command, reader, view)
		if err != nil {
			return view, err
		}
		if _, paused := response.(delivery.PauseAnswer); paused {
			return view, nil
		}
		view, err = controller.Respond(command.Context(), view.Pending.ID, response)
		if err != nil {
			return view, err
		}
	}
	return view, nil
}

func promptPublicationResponse(command *cobra.Command, reader *promptInput, view workflow.View) (delivery.Answer, error) {
	reviewed := view.Publication.Input.Provenance == work.InputReviewed
	pullRequest := view.Publication.Flow == string(publication.IntegrationFlowPullRequest)
	choices := "p=publish"
	if reviewed {
		choices += " (Enter)"
	}
	choices += ", i=flow, q=pause"
	if pullRequest {
		choices += ", d=change draft/ready"
	}
	for {
		if err := reader.showPrompt(command.ErrOrStderr(), "Publication decision [%s]: ", choices); err != nil {
			return nil, err
		}
		line, err := reader.readLine()
		if errors.Is(err, io.EOF) {
			return delivery.PauseAnswer{}, nil
		}
		if err != nil {
			return nil, err
		}
		action := strings.ToLower(strings.TrimSpace(line))
		if action == "" && reviewed {
			action = "p"
		}
		switch action {
		case "p", "publish":
			return delivery.ConsentAnswer{Evidence: "Operator authorized the displayed publication input, content and delivery choices, including PR mode and any disclosed review gap"}, nil
		case "", "q", "pause":
			return delivery.PauseAnswer{}, nil
		case "i", "flow":
			return promptPublicationFlowChange(command, reader)
		case "d", "draft":
			if pullRequest {
				draft := !view.Publication.PRDraft
				return delivery.FlowAnswer{Flow: publication.IntegrationFlowPullRequest, PRDraft: &draft}, nil
			}
		}
	}
}

func promptPublicationFlowChange(command *cobra.Command, reader *promptInput) (delivery.Answer, error) {
	if err := reader.showPrompt(command.ErrOrStderr(), "Flow [pull-request/direct-merge]: "); err != nil {
		return nil, err
	}
	value, err := reader.readLine()
	if errors.Is(err, io.EOF) {
		return delivery.PauseAnswer{}, nil
	}
	if err != nil {
		return nil, err
	}
	return delivery.FlowAnswer{Flow: publication.IntegrationFlow(strings.TrimSpace(value))}, nil
}

func presentPublicationRecovery(command *cobra.Command, controller workflow.Controller, reader *promptInput, view workflow.View, terminal TerminalCapabilities) (workflow.View, error) {
	disclosure, err := controller.InspectPublicationRecovery(command.Context(), view.Pending.ID)
	if err != nil {
		return view, err
	}
	if _, err := fmt.Fprintf(command.ErrOrStderr(), "PUBLICATION RECOVERY\nSaved input: %s (tree %s)\n%s\n", view.Publication.Input.Code.Commit, view.Publication.Input.Code.Tree, disclosure.Changes); err != nil {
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
