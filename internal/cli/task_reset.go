package cli

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/spf13/cobra"
)

func newTaskResetCommand(opts *rootOptions) *cobra.Command {
	var (
		delivery     deliveryFlags
		repoRoot     bool
		interactive  bool
		agentName    string
		pipelineName string
	)
	cmd := &cobra.Command{
		Use:   "reset <task-id>",
		Short: "Confirm a destructive restart for the next task run",
		Long: "Confirm a destructive restart for the next `task run`.\n\n" +
			"Omitted configuration flags preserve the previous workflow's settings. " +
			"Pass --repo-root or --repo-root=false to switch work-directory mode during the reset (migrating between a dedicated worktree and the registered repository root on the next `task run`). " +
			"Pass --agent or --pipeline to override implementer or review pipeline settings; pass an empty string (\"\") to clear an override back to repository/global defaults.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			return withWorkflowController(command, opts, args[0], func(deps *invocationDependencies, target resolvedTaskRunContext, controller workflow.Controller) error {
				req := workflow.ResetOptions{TaskID: target.Resolved.TaskID, Delivery: delivery.overrides(command)}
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
				scheduled, err := controller.Reset(command.Context(), req, func(d workflow.ResetDisclosure) (bool, error) {
					return confirmTaskReset(command, deps.adapters.Terminal, d)
				})
				if err != nil {
					return err
				}
				if !scheduled {
					_, err = fmt.Fprintln(command.OutOrStdout(), "Restart not scheduled.")
				} else {
					_, err = fmt.Fprintf(command.OutOrStdout(), "Restart scheduled. Run task run %s to begin Preparation.\n", target.Resolved.TaskID)
				}
				return err
			})
		},
	}
	cmd.Flags().BoolVar(&repoRoot, "repo-root", false, "run task work from the registered repository root instead of a dedicated worktree (use --repo-root=false for a dedicated worktree)")
	cmd.Flags().BoolVar(&interactive, "interactive", false, "run subsequent implementation and repair agents interactively (use --interactive=false to disable)")
	cmd.Flags().StringVar(&agentName, "agent", "", "agent profile override (empty string restores default)")
	cmd.Flags().StringVar(&pipelineName, "pipeline", "", "review pipeline name or repo alias override (empty string restores default)")
	delivery.bind(cmd)
	return cmd
}

func confirmTaskReset(command *cobra.Command, terminal TerminalCapabilities, d workflow.ResetDisclosure) (bool, error) {
	if _, err := fmt.Fprint(command.ErrOrStderr(), renderResetDisclosure(d)); err != nil {
		return false, err
	}
	if err := command.Context().Err(); err != nil {
		return false, err
	}
	if !terminal.withDefaults().InputIsTerminal(command.InOrStdin()) {
		return false, fmt.Errorf("task reset %s requires confirmation from an interactive terminal; no restart scheduled", d.TaskID)
	}
	input := newPromptInput(command.InOrStdin(), terminal)
	if err := input.showPrompt(command.ErrOrStderr(), "Schedule this restart? [y/N] "); err != nil {
		return false, err
	}
	answer, err := input.readLine()
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := command.Context().Err(); err != nil {
		return false, err
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

func renderResetDisclosure(d workflow.ResetDisclosure) string {
	var b strings.Builder
	migrating := d.TargetDirectory != "" && d.TargetDirectory != d.Directory
	fmt.Fprintf(&b, "Task: %s — %s\n", d.TaskID, d.Title)
	if migrating {
		fmt.Fprintf(&b, "Directory: %s -> %s\n", d.Directory, d.TargetDirectory)
		fmt.Fprintf(&b, "Work-directory mode: %s -> %s\n", d.PreviousConfig.EffectiveWorkDirectory(), d.NextConfig.EffectiveWorkDirectory())
	} else {
		fmt.Fprintf(&b, "Directory: %s\n", d.Directory)
	}
	fmt.Fprintf(&b, "Branch: %s\n", d.Branch)
	if migrating || !reflect.DeepEqual(d.NextConfig, d.PreviousConfig) {
		fmt.Fprintf(&b, "Workflow config: %s\n", formatWorkflowConfigSummary(d.NextConfig))
	}
	fmt.Fprintf(&b, "\nCurrent changes:\n%s\n", d.Changes)
	switch {
	case migrating && d.NextConfig.EffectiveWorkDirectory() == work.WorkDirectoryRepoRoot:
		b.WriteString("The next task run will discard tracked edits and non-ignored untracked files in\n" +
			"the existing worktree, including any edits made before that run, remove the\n" +
			"clean worktree (including ignored files inside it), and check out the reset\n" +
			"task branch in the repository root. Recorded workflow history will remain.\n" +
			"No backup of discarded changes will be made.\n")
	case migrating:
		b.WriteString("The next task run will discard tracked edits and non-ignored untracked files in\n" +
			"the repository root, including any edits made before that run, switch the\n" +
			"repository root back to the default branch, and create a dedicated worktree on\n" +
			"the reset task branch. Ignored files may be overwritten or removed when needed\n" +
			"to restore the baseline. Other ignored files and recorded workflow history will\n" +
			"remain. No backup of discarded changes will be made.\n")
	default:
		b.WriteString("The next task run will discard tracked edits and non-ignored untracked files,\n" +
			"including any edits made before that run. Ignored files may be overwritten or\n" +
			"removed when needed to restore the baseline. Other ignored files and recorded\n" +
			"workflow history will remain. No backup of discarded changes will be made.\n")
	}
	b.WriteString("Preparation will fetch and restart from the latest remote default branch.\n" +
		"Nothing in the checkout will change now. Remote branches and PRs will not change.\n\n")
	return b.String()
}
