package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/spf13/cobra"
)

func newTaskRunCommand(opts *rootOptions) *cobra.Command {
	var agentName string
	var pipelineName string
	var repoRootMode bool
	cmd := &cobra.Command{
		Use:   "run <task-id>",
		Short: "Advance or resume a task's workflow",
		Long: "Advance or resume a task's persisted implement-review-fix-publish-finalize workflow.\n\n" +
			"task run selects the next safe transition: implementation, review, a paused review resume, targeted repair, publication, external pull-request reconciliation, or finalization retry. It reports active runs without starting inappropriate work. " +
			"By default, implementation runs use a deterministic task branch and worktree. " +
			"Use --repo-root to run from the registered repository root. Both directory modes prepare a task-specific branch before implementation; the integration flow is independent of directory selection.\n\n" +
			"Review pipeline selection uses --pipeline, then the repo registry review_pipeline, reviews.default_pipeline, and finally the built-in manual local-review step. --pipeline accepts configured global pipeline names and repo-local aliases. Configured pipelines may include check, manual, and agent_review steps. A pipeline override cannot replace the pipeline stored on a paused attempt. Approval records a passed review attempt and prepares publication without granting delivery consent.\n\n" +
			"A reviewer must submit an explicit verdict. Send back starts a generic follow-up; at the autonomous limit, an agent send-back stops without another launch. A completed follow-up starts fresh review at step one, even if the commit is unchanged. Failed checks retain their separate decision path, including restart or pause. In manual review, Finish submits thread edits and the step decision together. Pausing discards draft edits and retains the unanswered assessment.\n\n" +
			"Operator decisions require interactive stdin; redirected stdout/stderr remain supported. Noninteractive input returns an actionable error and preserves pending work. Publication authorization continues delivery in this invocation.\n\n" +
			"Fix operational review failures, then rerun task run. Use `task show review` for outcomes and check results, and `task show thread` for conversations. Rerun `task run <task-id>` to retry interrupted publication. Direct delivery closes the task and attempts safe cleanup in the same run. PR delivery stops for external review; rerun `task run <task-id>` to poll the PR, incorporate the integration branch into an open PR branch, finalize a merged PR, or retry pending closure and worktree cleanup (including on already-closed tasks). Use `task sync` to batch-reconcile published tasks across all registered repositories.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			return runTaskRun(command, opts, args[0], agentName, pipelineName, repoRootMode)
		},
	}
	cmd.Flags().StringVar(&agentName, "agent", "", "agent profile name to use instead of agents.defaults.implementer")
	cmd.Flags().StringVar(&pipelineName, "pipeline", "", "review pipeline name to use after implementation instead of repo/global defaults")
	cmd.Flags().BoolVar(&repoRootMode, "repo-root", false, "run from the registered repository root")
	return cmd
}

func runTaskRun(
	command *cobra.Command,
	opts *rootOptions,
	taskID string,
	agentName string,
	pipelineName string,
	repoRootMode bool,
) error {
	execution, err := resolveTaskRunTaskAndBackend(command, opts, taskID)
	if err != nil {
		return err
	}
	if err := validateTaskRunInitialEligibility(command, execution); err != nil {
		return err
	}
	return executeTaskRun(command, opts, execution, workflow.AdvanceOptions{
		TaskID:       execution.resolved.TaskID,
		AgentName:    agentName,
		PipelineName: pipelineName,
		RepoRootMode: repoRootMode,
	})
}

func resolveTaskRunTaskAndBackend(
	command *cobra.Command,
	opts *rootOptions,
	taskID string,
) (taskRunExecution, error) {
	deps, err := opts.invocation(command)
	if err != nil {
		return taskRunExecution{}, err
	}
	resolvedCtx, err := resolveTaskRunContextFromInvocation(deps, taskID)
	if err != nil {
		return taskRunExecution{}, err
	}
	resolved := resolvedCtx.Resolved
	backend, err := deps.taskBackendFactory(resolved.Source)
	if err != nil {
		return taskRunExecution{}, fmt.Errorf("task run %s: create backend for repo %s (%s; prefix %s): %w",
			resolved.TaskID,
			resolved.Source.Repository.ID,
			resolved.Source.Repository.Name,
			resolved.Source.Repository.TaskIDPrefix,
			err,
		)
	}
	taskItem, err := queryTaskFromBackend(command.Context(), "task run", resolved, backend)
	if err != nil {
		return taskRunExecution{}, err
	}
	if taskItem.Status == taskmodel.StatusCancelled {
		return taskRunExecution{}, fmt.Errorf("task run %s: task is %s", resolved.TaskID, taskItem.Status)
	}
	return taskRunExecution{
		deps:     deps,
		resolved: resolved,
		repo:     resolvedCtx.RegisteredRepo,
		backend:  backend,
		task:     taskItem,
	}, nil
}

type taskRunExecution struct {
	deps     *invocationDependencies
	resolved taskmodel.ResolvedTaskSource
	repo     registry.Repo
	backend  taskmodel.ReadBackend
	task     taskmodel.Task
}

func executeTaskRun(command *cobra.Command, root *rootOptions, execution taskRunExecution, opts workflow.AdvanceOptions) error {
	taskCtx, err := loadTaskContextFromInvocation(execution.deps)
	if err != nil {
		return err
	}
	reader := newPromptInput(command.InOrStdin(), execution.deps.terminal)
	controller := newTaskWorkflowController(command, root, execution.deps, taskCtx, reader)
	for {
		result, advanceErr := controller.Advance(command.Context(), opts)
		if result.Inspection.Condition == phaseexec.AttachedExecutionRecoverable {
			if _, err := fmt.Fprintf(command.ErrOrStderr(), "Task %s: reconciled interrupted implementation attempt (%s).\n", opts.TaskID, result.Inspection.Reason); err != nil {
				return errors.Join(advanceErr, err)
			}
		}
		if advanceErr != nil {
			if result.Delivery != nil || result.Finalization != nil || result.ExternalReview != nil {
				return errors.Join(advanceErr, renderTaskRunAdvanceResult(command, opts.TaskID, result))
			}
			return advanceErr
		}
		if result.View.Pending == nil || (result.View.Pending.ID.Kind != workflow.InteractionPublication && result.View.Pending.ID.Kind != workflow.InteractionPublicationRecovery) {
			return renderTaskRunAdvanceResult(command, opts.TaskID, result)
		}
		if result.Review != nil {
			if err := renderTaskReviewLifecycleOutcome(command, *result.Review); err != nil {
				return err
			}
		}
		view, err := presentPublicationDecision(command, controller, reader, result.View, execution.deps.terminal)
		if err != nil {
			return err
		}
		if view.Pending != nil {
			return nil
		}
		// Consent continues delivery of the selected publication input.
		// Initial CLI overrides must not be reapplied to these continuations.
		opts = workflow.AdvanceOptions{TaskID: opts.TaskID}
	}
}

func renderTaskRunAdvanceResult(command *cobra.Command, taskID string, result workflow.AdvanceResult) error {
	output := command.OutOrStdout()
	if result.Delivery != nil {
		if err := renderPublicationResult(output, *result.Delivery); err != nil {
			return err
		}
	}
	if result.Finalization != nil {
		if result.Finalization.PRURL != "" && result.Delivery == nil {
			_, err := fmt.Fprintf(output, "Finalized %s: PR %s is merged. Backend task was closed.%s\n", result.Finalization.Task.ID, result.Finalization.PRURL, formatWorktreeCleanup(result.Finalization.Cleanup))
			return err
		}
		_, err := fmt.Fprintf(output, "Finalized %s: backend task was closed.%s\n", result.Finalization.Task.ID, formatWorktreeCleanup(result.Finalization.Cleanup))
		return err
	}
	if result.Delivery != nil {
		return nil
	}
	if result.ExternalReview != nil {
		return renderExternalReviewResult(output, *result.ExternalReview)
	}
	if result.Review != nil {
		return renderTaskReviewLifecycleOutcome(command, *result.Review)
	}
	if result.Implementation != nil {
		return nil
	}
	return renderTaskRunRoute(output, taskID, result.Route)
}

func renderExternalReviewResult(output io.Writer, result workflow.ExternalReviewResult) error {
	if result.Reconciled {
		_, err := fmt.Fprintf(output, "Reconciled %s: branch sync recovery completed for closed task.\n", result.TaskID)
		return err
	}
	if result.Updated {
		_, err := fmt.Fprintf(output, "Synced %s: PR %s is still open for review. %s.\n", result.TaskID, result.PRURL, result.Reason)
		return err
	}
	_, err := fmt.Fprintf(output, "Synced %s: PR %s is still open for review. %s. No backend changes were made.\n", result.TaskID, result.PRURL, result.Reason)
	return err
}

func renderTaskRunRoute(output io.Writer, taskID string, route workflow.TaskRunRoute) error {
	if route.Advice != "" {
		_, err := fmt.Fprintln(output, route.Advice)
		return err
	}
	var message string
	switch route.Action {
	case workflow.TaskRunActionStartImplementation:
		message = fmt.Sprintf("Task %s: launching implementation work.\n", taskID)
	case workflow.TaskRunActionTargetedRepair:
		message = fmt.Sprintf("Task %s: launching targeted repair for review attempt %d.\n", taskID, route.Attempt)
	case workflow.TaskRunActionReviewFollowUp:
		message = fmt.Sprintf("Task %s: launching follow-up for review attempt %d.\n", taskID, route.Attempt)
	case workflow.TaskRunActionFinishImplementation:
		message = fmt.Sprintf("Task %s: recording completed implementation output.\n", taskID)
	case workflow.TaskRunActionStartReview:
		message = fmt.Sprintf("Task %s: starting a fresh review.\n", taskID)
	case workflow.TaskRunActionResumeReview:
		message = fmt.Sprintf("Task %s: resuming review attempt %d at step %q.\n", taskID, route.Attempt, route.Step)
	case workflow.TaskRunActionPreparePublication:
		message = fmt.Sprintf("Task %s: preparing the publication decision.\n", taskID)
	case workflow.TaskRunActionNeedsAttention:
		message = fmt.Sprintf("Task %s: %s\n", taskID, route.Advice)
	case workflow.TaskRunActionAwaitDecision:
		message = fmt.Sprintf("Task %s: publication awaits explicit authorization; inspect the pending publication decision.\n", taskID)
	case workflow.TaskRunActionPublish:
		message = fmt.Sprintf("Task %s: continuing publication.\n", taskID)
	case workflow.TaskRunActionRetryFinalization:
		message = fmt.Sprintf("Task %s: delivery verified; run `orpheus task run %s` for source closure and cleanup.\n", taskID, taskID)
	case workflow.TaskRunActionImplementationActive:
		message = fmt.Sprintf("Task %s: implementation attempt %d is active; wait for it to finish.\n", taskID, route.Attempt)
	case workflow.TaskRunActionReviewActive:
		message = fmt.Sprintf("Task %s: review attempt %d is active; inspect `orpheus task show review %s`.\n", taskID, route.Attempt, taskID)
	case workflow.TaskRunActionOpenPR:
		message = fmt.Sprintf("Task %s: pull request %s is open; run `orpheus task run %s` to reconcile it.\n", taskID, route.PRURL, taskID)
	case workflow.TaskRunActionCompleted:
		message = fmt.Sprintf("Task %s is already finalized.\n", taskID)
	default:
		return fmt.Errorf("unsupported task run workflow action %q", route.Action)
	}
	_, err := fmt.Fprint(output, message)
	return err
}

func renderPublicationResult(output io.Writer, published workflow.PublicationResult) error {
	if published.PRURL != "" {
		_, err := fmt.Fprintf(output, "Published %s: delivered authorized input %s, pushed %s, and observed PR %s. Backend task remains open for PR review.\n", published.TaskID, published.InputCommit, published.Branch, published.PRURL)
		return err
	}
	_, err := fmt.Fprintf(output, "Published %s: delivered authorized input %s and pushed %s.\n", published.TaskID, published.InputCommit, published.Branch)
	return err
}

func formatWorktreeCleanup(cleanup *finalization.WorktreeCleanupResult) string {
	if cleanup == nil {
		return ""
	}
	worktree := formatTaskStatsField(cleanup.Worktree)
	switch cleanup.Outcome {
	case finalization.WorktreeCleanupRemoved, finalization.WorktreeCleanupAlreadyAbsent:
		status := "removed"
		if cleanup.Outcome == finalization.WorktreeCleanupAlreadyAbsent {
			status = "already absent"
		}
		if reason := strings.TrimSpace(cleanup.Reason); reason != "" {
			return fmt.Sprintf(" Worktree %s was %s. Cleanup issue: %s.", worktree, status, reason)
		}
		return fmt.Sprintf(" Worktree %s was %s.", worktree, status)
	case finalization.WorktreeCleanupUnsafe, finalization.WorktreeCleanupFailed:
		reason := formatTaskStatsField(cleanup.Reason)
		return fmt.Sprintf(" Worktree %s was retained; cleanup needs attention: %s.", worktree, reason)
	default:
		return ""
	}
}

func newInvocationGHProvider(deps *invocationDependencies, logger *slog.Logger) pullrequest.Provider {
	if deps.prProvider != nil {
		return deps.prProvider
	}
	return pullrequest.GHProvider{
		Logger:      logger,
		Binary:      deps.executable("gh"),
		Environment: environmentEntries(deps.environment),
	}
}

func invocationTaskBackend[T any](deps *invocationDependencies, source taskmodel.RepositorySource) (T, error) {
	var zero T
	backend, err := deps.taskBackendFactory(source)
	if err != nil {
		return zero, err
	}
	taskBackend, ok := backend.(T)
	if !ok {
		return zero, fmt.Errorf("backend for repository %s does not support required task operations", source.Repository.ID)
	}
	return taskBackend, nil
}

type syncConflictAgentResolver struct {
	paths            state.Paths
	stdout           io.Writer
	stderr           io.Writer
	launcher         agentexec.Launcher
	usageEnvironment map[string]string
	captureUsage     func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions
	logger           *slog.Logger
}

func (r syncConflictAgentResolver) PrepareSyncConflictResolution(
	_ context.Context,
	opts phaseexec.ConflictResolutionOptions,
) (phaseexec.PreparedConflictResolution, error) {
	agentConfig, err := agent.LoadConfig(r.paths)
	if err != nil {
		return phaseexec.PreparedConflictResolution{}, err
	}
	prepared, err := agent.PrepareConflictResolution(agentConfig, opts.Task.ID, opts.ConflictFiles)
	if err != nil {
		return phaseexec.PreparedConflictResolution{}, err
	}

	return phaseexec.PreparedConflictResolution{
		Execution: prepared.Execution(),
		Execute: func(ctx context.Context, execution taskstate.AgentExecution) agent.ExecutionResult {
			attached := phaseexec.AttachedAgents{Launcher: r.launcher, RecordPID: func(_ work.AttemptRef, pid int) error {
				if opts.RecordChildPID == nil {
					return errors.New("conflict resolver child PID recorder is required")
				}
				return opts.RecordChildPID(pid)
			}}
			result := attached.Run(ctx, execution.Address, phaseexec.AgentRun{
				Prepared: prepared, Execution: execution, Workdir: opts.Worktree, Branch: opts.Branch,
				Environment: stateEnvironmentEntries(r.paths), Stdout: r.stdout, Stderr: r.stderr,
				UsageEnvironment: r.usageEnvironment, CaptureUsage: r.captureUsage,
				Logger: r.logger,
			})
			reportAmbiguousUsageCapture(r.stderr, execution.Harness, result.Usage)
			return result
		},
	}, nil
}
