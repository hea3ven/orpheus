package cli

import (
	"context"
	"fmt"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"io"
	"log/slog"
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/experimentcatalog"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/registry"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

type taskReviewLifecycleFrontend struct {
	terminal    TerminalCapabilities
	noColor     bool
	command     *cobra.Command
	logger      *slog.Logger
	diagnostics *terminalDiagnostics
	reader      *promptInput
}

func (f *taskReviewLifecycleFrontend) PipelinePresentation(ctx workflow.ReviewAttemptContext) (workflow.ReviewPipelinePresentation, error) {
	return taskReviewPipelinePresentation(
		f.command,
		taskReviewStartFromWorkflow(ctx),
		f.reader,
		f.logger,
		taskReviewExecutionOptions{interactiveManual: true, terminal: f.terminal, noColor: f.noColor, diagnostics: f.diagnostics},
	), nil
}

func (f taskReviewLifecycleFrontend) ReportReviewSelection(notice review.RevisionSelectionNotice) error {
	var text strings.Builder
	label, history := "Implementation", "implementation history"
	if notice.AfterFailedCheck {
		label, history = "Previous review", "previous review history"
	}
	fmt.Fprintf(&text, "%s commit: %s\nSelected review commit: %s (%s)\n", label, notice.ComparedTo, notice.Selection.Revision.Commit, notice.Selection.Relationship)
	if len(notice.Selection.AddedCommits) > 0 {
		fmt.Fprintf(&text, "Commits not in the %s:\n", history)
		for _, commit := range notice.Selection.AddedCommits {
			fmt.Fprintf(&text, "  %s\n", commit)
		}
	}
	_, err := io.WriteString(f.command.ErrOrStderr(), text.String())
	return err
}

func (f taskReviewLifecycleFrontend) ReviewResumed(ctx workflow.ReviewAttemptContext) error {
	message := "Resuming review attempt %d after answered step %q.\n"
	if len(ctx.Review.Steps) == 0 {
		message = "Starting reserved review attempt %d at step %q.\n"
	} else if ctx.Review.Steps[len(ctx.Review.Steps)-1].Outcome == work.StepInterrupted {
		message = "Resuming review attempt %d: retrying interrupted check %q (outcome unknown).\n"
	}
	if ctx.Review.Status == taskstate.ReviewStatusBlocked {
		message = "Repair limit at review attempt %d, step %q.\n"
	}
	if ctx.Review.Status == taskstate.ReviewStatusWaitingForManual {
		message = "Resuming review attempt %d at manual step %q.\n"
		if steps := ctx.Review.Steps; len(steps) > 0 && steps[len(steps)-1].RepairAssessment {
			message += "Manual assessment is required before another autonomous repair.\n"
		}
	}
	if ctx.ResumesAutomatedBlockerDecision() {
		message = "Resuming review attempt %d at automated blocker decision for step %q.\n"
	}
	_, err := fmt.Fprintf(f.command.ErrOrStderr(), message, ctx.Review.Attempt, ctx.Review.Step)
	return err
}

func (f taskReviewLifecycleFrontend) AutonomousFollowUp(
	ctx workflow.ReviewAttemptContext,
	reviewAttempt int,
	findingIndexes []int,
) error {
	if len(findingIndexes) == 0 {
		_, err := fmt.Fprintf(f.command.ErrOrStderr(), "Review attempt %d sent %s back for follow-up.\n", reviewAttempt, ctx.TaskID())
		return err
	}
	_, err := fmt.Fprintf(
		f.command.ErrOrStderr(),
		"Autonomous review follow-up for %s targets review attempt %d finding(s) %s.\n",
		ctx.TaskID(),
		reviewAttempt,
		workflow.FormatReviewFindingIndexes(findingIndexes),
	)
	return err
}

func (f taskReviewLifecycleFrontend) FollowUpRunIncomplete(ctx workflow.ReviewAttemptContext, runAttempt int) error {
	_, err := fmt.Fprintf(
		f.command.ErrOrStderr(),
		"Autonomous follow-up run attempt %d exited without completion; run `orpheus agent done` or `orpheus task run %s` before reviewing again.\n",
		runAttempt,
		ctx.TaskID(),
	)
	return err
}

func (f taskReviewLifecycleFrontend) PromptFreshReviewBlockerDispositions(
	ctx workflow.ReviewContext,
	blockers []review.FreshReviewBlocker,
) ([]review.FreshReviewBlockerDisposition, error) {
	if err := requireOperatorInput(f.command, f.terminal, ctx.TaskID()); err != nil {
		return nil, err
	}
	return promptFreshReviewBlockerDispositions(f.command, f.reader, ctx.TaskID(), blockers)
}

type taskImplementationRunner struct {
	command *cobra.Command
	deps    *invocationDependencies
	logger  *slog.Logger
}

func (r taskImplementationRunner) RunImplementation(
	ctx context.Context,
	run implementation.ImplementationRun,
) agent.ExecutionResult {
	span := logging.Start(ctx, r.logger, "attached agent process", taskRunProcessAttrs(run.RepoID, run.TaskID, run.Start)...)
	runner := phaseexec.Runner{Store: r.deps.taskStateStore.Workflows, Paths: r.deps.paths, RepositoryID: run.RepoID, TaskID: run.TaskID, Logger: r.logger}
	attached := phaseexec.AttachedAgents{Launcher: r.deps.agentLauncher, RecordPID: func(owner work.AttemptRef, pid int) error {
		return implementation.RecordChildPID(runner, owner, pid)
	}}
	result := attached.Run(ctx, run.Start.Attempt.Address, phaseexec.AgentRun{
		Prepared: run.Start.Prepared, Execution: run.Start.Attempt.Execution, Workdir: run.Start.ExecutionDir, Branch: run.Start.Setup.Branch,
		Environment: stateEnvironmentEntries(r.deps.paths),
		Stdin:       r.command.InOrStdin(), Stdout: r.command.OutOrStdout(), Stderr: r.command.ErrOrStderr(),
		UsageEnvironment: r.deps.usageCaptureEnvironment(), CaptureUsage: r.deps.captureUsage,
		Logger: r.logger, Attempt: run.Start.Attempt.Attempt,
	})
	reportAmbiguousUsageCapture(r.command.ErrOrStderr(), run.Start.Attempt.Execution.Harness, result.Usage)
	if result.Err == nil {
		span.Finish(ctx, logging.StatusSuccess, slog.String("lifecycle_outcome", "success"), slog.Int("exit_code", 0))
	} else {
		span.Finish(ctx, taskRunProcessStatus(ctx, result.Err), taskRunProcessOutcomeAttrs(ctx, result.Err)...)
	}
	return result
}

func taskReviewStartFromWorkflow(ctx workflow.ReviewAttemptContext) taskReviewStart {
	return taskReviewStart{
		workdir:  ctx.Workdir,
		target:   ctx.Target,
		review:   ctx.Review,
		pipeline: ctx.Pipeline,
		resumed:  ctx.Resumed(),
		resolvedCtx: resolvedTaskContext{
			Resolved: taskmodel.ResolvedTaskSource{
				TaskID: ctx.TaskID(),
				Source: ctx.Source,
			},
			Task:           ctx.Task,
			RegisteredRepo: registry.Repo{ID: ctx.Source.Repository.ID},
		},
	}
}
func newTaskWorkflowController(
	command *cobra.Command,
	root *rootOptions,
	deps *invocationDependencies,
	taskCtx taskContext,
	reader *promptInput,
) workflow.Controller {
	logger := root.log()
	effects := deps.reviewEffects
	if effects.CaptureUsage == nil {
		effects.CaptureUsage = deps.captureUsage
	}
	return workflow.Controller{
		Paths:   deps.paths,
		Sources: taskCtx.Sources,
		BackendFactory: func(source taskmodel.RepositorySource) (workflow.ControllerBackend, error) {
			return invocationTaskBackend[workflow.ControllerBackend](deps, source)
		},
		ScanFactory:  deps.taskBackendFactory,
		RunStore:     deps.taskStateStore,
		WorkStore:    deps.taskStateStore.Workflows,
		Progress:     newWorkflowHeaders(command, deps.terminal, deps.noColor()).Render,
		Reporter:     newProgressRenderer(command, deps.terminal, deps.noColor(), logger),
		Logger:       logger,
		ProcessProbe: deps.processProbe,
		Parents: taskmodel.RelationshipReader{Sources: taskCtx.Sources, Factory: func(source taskmodel.RepositorySource) (taskmodel.Getter, error) {
			return deps.taskBackendFactory(source)
		}},
		CaptureExperiments: workflowExperimentCapture(deps, root.commandOptions.Dependencies),
		DispatchGit:        deps.dispatchGit,
		OutputGit:          deps.outputGit,
		CandidateGit:       deps.reviewCandidateGit,
		ReviewEffects:      effects,

		AgentRunner:          taskImplementationRunner{command: command, deps: deps, logger: logger},
		AgentLauncher:        deps.agentLauncher,
		Environment:          environmentEntries(deps.environment),
		UsageCaptureEnv:      deps.usageCaptureEnvironment(),
		InspectResumeSession: deps.inspectResumeSession,
		Frontend: &taskReviewLifecycleFrontend{
			terminal:    deps.terminal,
			noColor:     deps.noColor(),
			command:     command,
			logger:      logger,
			diagnostics: root.diagnostics,
			reader:      reader,
		},
		PublicationGit:    deps.finalizationGit,
		DirectGit:         deps.directPublicationGit,
		ExternalReviewGit: deps.syncGit,
		CleanupGit:        deps.cleanupGit,
		ConflictResolver:  newSyncConflictAgentResolver(command, deps, logger),
		PRProvider:        newInvocationGHProvider(deps, logger),
	}
}

func newSyncConflictAgentResolver(
	command *cobra.Command,
	deps *invocationDependencies,
	logger *slog.Logger,
) syncConflictAgentResolver {
	return syncConflictAgentResolver{
		paths:            deps.paths,
		stdout:           command.OutOrStdout(),
		stderr:           command.ErrOrStderr(),
		launcher:         deps.agentLauncher,
		usageEnvironment: deps.usageCaptureEnvironment(),
		captureUsage:     deps.captureUsage,
		logger:           logger,
	}
}

func workflowExperimentCapture(deps *invocationDependencies, overrides Dependencies) func() (map[string]string, error) {
	capture := overrides.CaptureExperiments
	if capture == nil {
		capture = experimentcatalog.Capture
	}
	return func() (map[string]string, error) {
		return capture(deps.environmentValue)
	}
}
