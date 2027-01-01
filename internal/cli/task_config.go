package cli

import (
	"fmt"

	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/spf13/cobra"
)

type deliveryFlags struct {
	flow, draft string
}

func (f *deliveryFlags) bind(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.flow, "integration-flow", "", "delivery after review: pull-request or direct-merge (empty restores inheritance)")
	cmd.Flags().StringVar(&f.draft, "pr-draft", "", "create new PRs as drafts: true or false (empty restores inheritance)")
}

func (f *deliveryFlags) overrides(cmd *cobra.Command) workflow.DeliveryOverrides {
	var opts workflow.DeliveryOverrides
	if cmd.Flags().Changed("integration-flow") {
		opts.IntegrationFlow = &f.flow
	}
	if cmd.Flags().Changed("pr-draft") {
		opts.PRDraft = &f.draft
	}
	return opts
}

func newTaskConfigCommand(opts *rootOptions) *cobra.Command {
	var (
		delivery     deliveryFlags
		repoRoot     bool
		interactive  bool
		agentName    string
		pipelineName string
	)
	cmd := &cobra.Command{
		Use:   "config <task-id>",
		Short: "Update configuration on an active task workflow",
		Long: "Update durable workflow configuration on an active task workflow.\n\n" +
			"Pass --agent or --pipeline to set an implementer profile or review pipeline override; pass an empty string (\"\") to clear an override back to repository/global defaults. " +
			"Delivery options override repository and global defaults for future publication; an interrupted publication keeps its selected target. Pass --repo-root or --repo-root=false to change work-directory mode; this is permitted only before Preparation establishes a checkout.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			req := workflow.ConfigureTaskOptions{TaskID: args[0], Delivery: delivery.overrides(command)}
			if command.Flags().Changed("repo-root") {
				req.RepoRoot = &repoRoot
			}
			if command.Flags().Changed("interactive") {
				req.Interactive = &interactive
			}
			if command.Flags().Changed("agent") {
				req.Implementer = &agentName
			}
			if command.Flags().Changed("pipeline") {
				req.ReviewPipeline = &pipelineName
			}
			return runTaskConfig(command, opts, req)
		},
	}
	cmd.Flags().BoolVar(&repoRoot, "repo-root", false, "run task work from the registered repository root (only before preparation)")
	cmd.Flags().BoolVar(&interactive, "interactive", false, "run subsequent implementation and repair agents interactively (use --interactive=false to disable)")
	cmd.Flags().StringVar(&agentName, "agent", "", "agent profile override (empty string restores default)")
	cmd.Flags().StringVar(&pipelineName, "pipeline", "", "review pipeline name or repo alias override (empty string restores default)")
	delivery.bind(cmd)
	return cmd
}

func runTaskConfig(command *cobra.Command, opts *rootOptions, req workflow.ConfigureTaskOptions) error {
	return withWorkflowController(command, opts, req.TaskID, func(_ *invocationDependencies, target resolvedTaskRunContext, controller workflow.Controller) error {
		req.TaskID = target.Resolved.TaskID
		result, err := controller.ConfigureTask(command.Context(), req)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(command.OutOrStdout(), "Updated workflow config for %s (%s).\n", result.TaskID, formatWorkflowConfigSummary(result.Config))
		return err
	})
}
