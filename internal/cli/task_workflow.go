package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/spf13/cobra"
)

func newTaskShowWorkflowCommand(opts *rootOptions) *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{Use: "workflow <task-id>", Short: "Inspect workflow context, next action, and pending typed decisions", Args: cobra.ExactArgs(1), RunE: func(command *cobra.Command, args []string) error {
		deps, err := opts.invocation(command)
		if err != nil {
			return err
		}
		const operation = "task show workflow"
		resolved, err := resolveTaskContextWithScope(command, deps, operation, args[0], false)
		if err != nil {
			return err
		}
		repo := resolved.Resolved.Source.Repository
		taskID := resolved.Resolved.TaskID
		if resolved.Task.ID != taskID {
			return fmt.Errorf("task show workflow %s: task source returned a different task identity", taskID)
		}
		state, err := loadTaskShowState(command.Context(), deps, operation, repo.ID, resolved.Task)
		if err != nil {
			return err
		}
		view, err := workflow.InspectTaskWithProcessProbe(resolved.Task, state, deps.processProbe)
		if err != nil {
			return fmt.Errorf("task show workflow %s: %w", taskID, err)
		}
		if jsonOutput {
			read, err := newWorkflowRead(repo.Name, view, state.Reviews)
			if err != nil {
				return err
			}
			return json.NewEncoder(command.OutOrStdout()).Encode(read)
		}
		headers := newWorkflowHeaders(command, deps.terminal, deps.noColor())
		headers.output = command.OutOrStdout()
		if err := headers.Render(workflow.Progress{View: view}); err != nil {
			return err
		}
		if err := renderWorkflowConfig(command.OutOrStdout(), view.Config); err != nil {
			return err
		}
		if err := renderWorkflowExperiments(command.OutOrStdout(), view.Experiments); err != nil {
			return err
		}
		if view.PublicationContent != nil {
			if _, err := fmt.Fprintln(command.OutOrStdout(), renderPublicationContent(view.PublicationContent)); err != nil {
				return err
			}
		}
		return renderWorkflowNext(command.OutOrStdout(), view)
	}}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "write semantic workflow facts and interaction identity as JSON")
	return cmd
}

func renderWorkflowConfig(output io.Writer, config *work.WorkflowConfig) error {
	if config == nil {
		return nil
	}
	implementer := "(default)"
	if config.Implementer != "" {
		implementer = config.Implementer
	}
	pipeline := "(default)"
	if config.ReviewPipeline != "" {
		pipeline = config.ReviewPipeline
	}
	flow, draft := deliveryLabels(*config)
	_, err := fmt.Fprintf(output, "Work directory: %s\nImplementer: %s\nInteractive: %t\nReview pipeline: %s\nIntegration flow: %s\nPR draft: %s\n", config.EffectiveWorkDirectory(), implementer, config.Interactive, pipeline, flow, draft)
	return err
}

func renderWorkflowExperiments(output io.Writer, selections map[string]string) error {
	if len(selections) == 0 {
		_, err := fmt.Fprintln(output, "Experiments: (none recorded)")
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(selections)) {
		if _, err := fmt.Fprintf(output, "Experiment: %s=%s\n", name, selections[name]); err != nil {
			return err
		}
	}
	return nil
}

func withWorkflowController(command *cobra.Command, opts *rootOptions, id string, mutate func(workflow.Controller) error) error {
	return withTaskMutation(command, opts, id, func(deps *invocationDependencies, _ resolvedTaskRunContext) error {
		taskCtx, err := loadTaskContextFromInvocation(deps)
		if err != nil {
			return err
		}
		return mutate(newTaskWorkflowController(command, opts, deps, taskCtx, newPromptInput(command.InOrStdin(), deps.terminal)))
	})
}

func renderWorkflowNext(output io.Writer, view workflow.View) error {
	if view.ResetPending {
		if err := renderWorkflowRestartPending(output); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(output, "Workflow next action: %s\n", view.Next.Action); err != nil {
		return err
	}
	if view.Next.Advice != "" {
		if _, err := fmt.Fprintln(output, view.Next.Advice); err != nil {
			return err
		}
	}
	if view.Pending == nil {
		return nil
	}
	if _, err := fmt.Fprintf(output, "Pending decision: %s\nLegal responses: %v\n", view.Pending.ID.Kind, view.Pending.Actions); err != nil {
		return err
	}
	return nil
}

func renderWorkflowRestartPending(output io.Writer) error {
	_, err := fmt.Fprintln(output, "Restart pending: the next task run will discard checkout changes during Preparation.")
	return err
}

func renderPublicationContent(c *work.PublicationContent) string {
	if c == nil {
		return "Publication content not initialized"
	}
	return "PUBLICATION COMMIT\n" + c.CommitMessage() + "\n\nPR DESCRIPTION\n" + c.PRDescription
}
