package cli

import (
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/spf13/cobra"
)

func newTaskStartCommand(opts *rootOptions) *cobra.Command {
	var (
		delivery     deliveryFlags
		repoRoot     bool
		interactive  bool
		agentName    string
		pipelineName string
	)
	cmd := &cobra.Command{
		Use:   "start <id>",
		Short: "Start an eligible epic or configure a task workflow",
		Long: "Start an open epic or initialize an intent-only workflow for an open task.\n\n" +
			"For epics, task start confirms the parent epic and blocking dependencies permit activation and marks the epic in progress. Task-only flags (--repo-root, --agent, --interactive, --pipeline, --integration-flow, --pr-draft) are rejected for epics.\n\n" +
			"For tasks, task start validates eligibility and configured overrides, captures experiment selections, and persists an intent-only workflow without running Git commands or changing task-source status from open. Run `task run <task-id>` to prepare the checkout and advance work, or `task config <task-id>` to edit workflow configuration.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			var repoRootOverride *bool
			if command.Flags().Changed("repo-root") {
				repoRootOverride = &repoRoot
			}
			return runTaskStart(command, opts, args[0], taskStartFlags{
				repoRoot:     repoRootOverride,
				interactive:  interactive,
				agentName:    agentName,
				pipelineName: pipelineName,
				delivery:     delivery.overrides(command),
				hasTaskOption: command.Flags().Changed("repo-root") || command.Flags().Changed("agent") || command.Flags().Changed("interactive") ||
					command.Flags().Changed("pipeline") || command.Flags().Changed("integration-flow") || command.Flags().Changed("pr-draft"),
			})
		},
	}
	cmd.Flags().BoolVar(&repoRoot, "repo-root", false, "override default work directory: use the registered repository root (use --repo-root=false for a dedicated worktree)")
	cmd.Flags().BoolVar(&interactive, "interactive", false, "run implementation and repair agents interactively (default: non-interactive)")
	cmd.Flags().StringVar(&agentName, "agent", "", "agent profile name to use instead of agents.defaults.implementer")
	cmd.Flags().StringVar(&pipelineName, "pipeline", "", "review pipeline name or repo alias to use instead of repo/global defaults")
	delivery.bind(cmd)
	return cmd
}

type taskStartFlags struct {
	repoRoot      *bool
	interactive   bool
	agentName     string
	pipelineName  string
	hasTaskOption bool
	delivery      workflow.DeliveryOverrides
}

func newTaskCloseCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "close <epic-id>",
		Short: "Close a completed epic",
		Long:  "Close an in-progress epic only after confirming every direct child is closed or cancelled. Use `task run` for ordinary task workflow transitions.",
		Args:  cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			return withTaskMutation(command, opts, args[0], func(deps *invocationDependencies, target resolvedTaskRunContext) error {
				return runTaskEpicLifecycle(command, deps, target, false)
			})
		},
	}
	return cmd
}

func runTaskStart(command *cobra.Command, opts *rootOptions, id string, flags taskStartFlags) error {
	return withTaskMutation(command, opts, id, func(deps *invocationDependencies, resolvedCtx resolvedTaskRunContext) error {
		backend, err := deps.taskBackendFactory(resolvedCtx.Resolved.Source)
		if err != nil {
			return epicLifecycleCommandFailure{
				message: fmt.Sprintf("task start %s: cannot prepare task operations for repository %s", resolvedCtx.Resolved.TaskID, resolvedCtx.Resolved.Source.Repository.ID),
				cause:   err,
			}
		}
		item, err := backend.Get(command.Context(), resolvedCtx.Resolved.TaskID)
		if err != nil {
			message := fmt.Sprintf("task start %s: cannot inspect item %s", resolvedCtx.Resolved.TaskID, resolvedCtx.Resolved.TaskID)
			if errors.Is(err, task.ErrNotFound) {
				message = fmt.Sprintf("task start %s: item %s was not found", resolvedCtx.Resolved.TaskID, resolvedCtx.Resolved.TaskID)
			}
			return epicLifecycleCommandFailure{message: message, cause: err}
		}
		if item.IssueType == task.IssueTypeEpic {
			if flags.hasTaskOption {
				return fmt.Errorf("task start %s: --repo-root, --agent, --interactive, --pipeline, --integration-flow, and --pr-draft apply only to tasks, not epics", resolvedCtx.Resolved.TaskID)
			}
			return runTaskEpicLifecycle(command, deps, resolvedCtx, true)
		}

		taskCtx, err := loadTaskContextFromInvocation(deps)
		if err != nil {
			return err
		}
		controller := newTaskWorkflowController(command, opts, deps, taskCtx, newPromptInput(command.InOrStdin(), deps.terminal))
		result, err := controller.StartTask(command.Context(), workflow.StartTaskOptions{
			TaskID:       resolvedCtx.Resolved.TaskID,
			RepoRoot:     flags.repoRoot,
			Interactive:  flags.interactive,
			AgentName:    flags.agentName,
			PipelineName: flags.pipelineName,
			Delivery:     flags.delivery,
		})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(command.OutOrStdout(), "Task %s started (%s). Run `orpheus task run %s` to advance.\n", result.TaskID, formatWorkflowConfigSummary(result.Config), result.TaskID)
		return err
	})
}

func runTaskEpicLifecycle(command *cobra.Command, deps *invocationDependencies, resolvedCtx resolvedTaskRunContext, start bool) error {
	operation := "task close"
	if start {
		operation = "task start"
	}
	backend, err := deps.taskBackendFactory(resolvedCtx.Resolved.Source)
	if err != nil {
		return epicLifecycleCommandFailure{
			message: fmt.Sprintf("%s %s: cannot prepare task operations for repository %s", operation, resolvedCtx.Resolved.TaskID, resolvedCtx.Resolved.Source.Repository.ID),
			cause:   err,
		}
	}
	lifecycleBackend, ok := backend.(workflow.EpicLifecycleBackend)
	if !ok {
		return fmt.Errorf("%s %s: task source for repository %s does not support epic lifecycle commands", operation, resolvedCtx.Resolved.TaskID, resolvedCtx.Resolved.Source.Repository.ID)
	}

	taskCtx, err := loadTaskContextFromInvocation(deps)
	if err != nil {
		return err
	}
	service := workflow.EpicLifecycleService{Relationships: &task.RelationshipReader{Sources: taskCtx.Sources, Factory: func(source task.RepositorySource) (task.Getter, error) { return deps.taskBackendFactory(source) }}, Dependencies: &task.DependencyReader{Sources: taskCtx.Sources, Factory: func(source task.RepositorySource) (task.Getter, error) { return deps.taskBackendFactory(source) }}}
	var result workflow.EpicLifecycleResult
	transition := service.Close
	if start {
		transition = service.Start
	}
	err = state.WithGlobalMutationLockLogger(command.Context(), deps.paths, operation, deps.logger, func() error {
		result, err = transition(command.Context(), lifecycleBackend, resolvedCtx.Resolved.TaskID)
		return err
	})
	if err != nil {
		return fmt.Errorf("%s %s: %w", operation, resolvedCtx.Resolved.TaskID, epicLifecycleGuidance(err, resolvedCtx.Resolved.TaskID))
	}
	return renderEpicLifecycleResult(command, resolvedCtx.Resolved.TaskID, start, result)
}

func epicLifecycleGuidance(err error, taskID string) error {
	if !isOrdinaryTaskLifecycleError(err) {
		return err
	}
	return fmt.Errorf("%w; use `orpheus task run %s` for the normal task workflow", err, taskID)
}

func isOrdinaryTaskLifecycleError(err error) bool {
	return errors.Is(err, workflow.ErrNotEpic)
}

// epicLifecycleCommandFailure retains backend details for diagnostics without
// exposing task-source implementation details in task-facing command errors.
type epicLifecycleCommandFailure struct {
	message string
	cause   error
}

func (e epicLifecycleCommandFailure) Error() string { return e.message }

func (e epicLifecycleCommandFailure) Unwrap() error { return e.cause }

func renderEpicLifecycleResult(command *cobra.Command, taskID string, start bool, result workflow.EpicLifecycleResult) error {
	if start {
		if result.Changed {
			_, err := fmt.Fprintf(command.OutOrStdout(), "Epic %s started.\n", taskID)
			return err
		}
		_, err := fmt.Fprintf(command.OutOrStdout(), "Epic %s is already in progress.\n", taskID)
		return err
	}
	if result.Changed {
		_, err := fmt.Fprintf(command.OutOrStdout(), "Epic %s closed.\n", taskID)
		return err
	}
	_, err := fmt.Fprintf(command.OutOrStdout(), "Epic %s is already closed.\n", taskID)
	return err
}

func formatWorkflowConfigSummary(cfg work.WorkflowConfig) string {
	implementer := "(default)"
	if cfg.Implementer != "" {
		implementer = cfg.Implementer
	}
	pipeline := "(default)"
	if cfg.ReviewPipeline != "" {
		pipeline = cfg.ReviewPipeline
	}
	flow, draft := deliveryLabels(cfg)
	return fmt.Sprintf("work directory: %s, implementer: %s, interactive: %t, review pipeline: %s, integration flow: %s, PR draft: %s", cfg.EffectiveWorkDirectory(), implementer, cfg.Interactive, pipeline, flow, draft)
}

func deliveryLabels(cfg work.WorkflowConfig) (string, string) {
	flow, draft := cfg.IntegrationFlow, "(inherited)"
	if flow == "" {
		flow = "(inherited)"
	}
	if cfg.PRDraft != nil {
		draft = fmt.Sprint(*cfg.PRDraft)
	}
	return flow, draft
}
