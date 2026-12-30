package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/spf13/cobra"
)

func newTaskRunCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run <task-id>",
		Short: "Advance or resume a task's workflow",
		Long: "Advance or resume a task's persisted implement-review-fix-publish-finalize workflow.\n\n" +
			"task run operates on tasks only and rejects epics; use `task start <epic-id>` to activate an epic and `task run <child-task-id>` to run a child task. " +
			"task run selects the next safe transition: preparation, implementation, review, a paused review resume, targeted repair, publication, external pull-request reconciliation, or finalization retry. It reports active runs without starting inappropriate work. " +
			"Unstarted eligible tasks auto-start with default workflow settings (a deterministic task branch, the repository/global work-directory default (worktree by default), non-interactive execution with the default implementer profile, and repository/global review pipeline). Use `task start <task-id>` before running to configure `--repo-root`, `--agent`, `--interactive`, `--pipeline`, `--integration-flow`, or `--pr-draft`, or `task config <task-id>` to update an active workflow's configuration.\n\n" +
			"Review pipeline selection uses the workflow's recorded review pipeline override, then the repo registry review_pipeline, reviews.default_pipeline, and finally the built-in manual local-review step. Configured pipelines may include check, manual, and agent_review steps. A paused review attempt continues on its recorded pipeline. task run authorizes automatic delivery of all committed output after review passes, including later operator, sync, conflict resolution and hook changes. These changes are not separately reviewed.\n\n" +
			"A reviewer must submit an explicit verdict. Send back starts a generic follow-up; at the autonomous limit, choose repair, override only the sender when another automated step follows, or go directly to manual review with named skips. No route approves work. A completed follow-up starts fresh review at step one, even if the commit is unchanged. Failed checks retain their separate decision path, including restart or pause. In manual review, Finish submits thread edits and the step decision together. Pausing discards draft edits and retains the unanswered assessment.\n\n" +
			"Agent reviews and sync conflict resolution always run non-interactively. Operator decisions require interactive stdin. Full-screen review requires terminal stderr; stdout may be redirected. Noninteractive input returns an actionable error and preserves pending work. Publication needs no terminal unless recovery requires a decision.\n\n" +
			"Fix operational review failures, then rerun task run. Use `task show review` for outcomes and check results, and `task show thread` for conversations. Rerun `task run <task-id>` to retry interrupted publication. Direct delivery closes the task and attempts safe cleanup in the same run. PR delivery stops for external review; rerun `task run <task-id>` to poll the PR, incorporate the integration branch into an open PR branch, finalize a merged PR, or retry pending closure and worktree cleanup (including on already-closed tasks). Use `task sync` to batch-reconcile published tasks across all registered repositories.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			return runTaskRun(command, opts, args[0])
		},
	}
	return cmd
}

func runTaskRun(
	command *cobra.Command,
	opts *rootOptions,
	taskID string,
) error {
	return withTaskMutation(command, opts, taskID, func(deps *invocationDependencies, target resolvedTaskRunContext) error {
		taskCtx, err := loadTaskContextFromInvocation(deps)
		if err != nil {
			return err
		}
		reader := newPromptInput(command.InOrStdin(), deps.terminal)
		controller := newTaskWorkflowController(command, opts, deps, taskCtx, reader)
		controller.PublicationPrompt = publicationRecoveryPrompt(command, reader, deps.terminal)
		_, err = controller.Advance(command.Context(), workflow.AdvanceOptions{TaskID: target.Resolved.TaskID})
		return err
	})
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
	command          *cobra.Command
	terminal         TerminalCapabilities
	diagnostics      *terminalDiagnostics
	launcher         agentexec.Launcher
	usageEnvironment map[string]string
	captureUsage     func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions
	logger           *slog.Logger
}

func (r syncConflictAgentResolver) PrepareSyncConflictResolution(
	_ context.Context,
	opts branchsync.ConflictResolutionOptions,
) (branchsync.PreparedConflictResolution, error) {
	agentConfig, err := agent.LoadConfig(r.paths)
	if err != nil {
		return branchsync.PreparedConflictResolution{}, err
	}
	prepared, err := agent.PrepareConflictResolution(agentConfig, agent.ConflictResolutionPreparation{
		Paths:  r.paths,
		RepoID: opts.Repository.ID,
		TaskID: opts.Task.ID,
		Files:  opts.ConflictFiles,
	})
	if err != nil {
		return branchsync.PreparedConflictResolution{}, err
	}

	return branchsync.PreparedConflictResolution{
		Execution: prepared.Execution(),
		Execute: func(ctx context.Context, execution taskstate.AgentExecution) branchsync.ConflictResolutionExecution {
			outputMode := workflowOutputMode(r.command, r.logger, r.terminal)
			output := openProcessOutput(outputMode, r.diagnostics, true)
			attached := phaseexec.AttachedAgents{Launcher: r.launcher, RecordPID: func(_ work.AttemptRef, pid int) error {
				if opts.RecordChildPID == nil {
					return errors.New("conflict resolver child PID recorder is required")
				}
				return opts.RecordChildPID(pid)
			}}
			result := attached.Run(ctx, execution.Address, phaseexec.AgentRun{
				Prepared: prepared, Execution: execution, Workdir: opts.Worktree, Branch: opts.Branch,
				Environment: stateEnvironmentEntries(r.paths), Stdout: output.Stdout, Stderr: output.Stderr,
				UsageEnvironment: r.usageEnvironment, CaptureUsage: r.captureUsage,
				Logger: r.logger,
			})
			var finishOnce sync.Once
			finish := func(disposition phaseexec.OutputDisposition) {
				finishOnce.Do(func() {
					output.Close(disposition)
					reportAmbiguousUsageCapture(r.command.ErrOrStderr(), execution.Harness, result.Usage)
				})
			}
			return branchsync.ConflictResolutionExecution{Result: result, FinishOutput: finish}
		},
	}, nil
}
