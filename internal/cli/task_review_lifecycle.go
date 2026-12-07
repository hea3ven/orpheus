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
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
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

func (f taskReviewLifecycleFrontend) SelectSeparateTaskCandidates(
	ctx workflow.ReviewAttemptContext,
	candidates []review.SeparateTaskCandidate,
) ([]review.SeparateTaskCandidate, error) {
	if err := requireOperatorInput(f.command, f.terminal, ctx.TaskID()); err != nil {
		return nil, err
	}
	output := f.command.ErrOrStderr()
	if _, err := fmt.Fprintln(output, "\nSeparate-task review findings can be created as standalone tasks:"); err != nil {
		return nil, err
	}
	for displayIndex, candidate := range candidates {
		if _, err := fmt.Fprintf(
			output,
			"%d. %s (review finding %d)\n",
			displayIndex+1,
			candidate.Finding.TaskProposal.Title,
			candidate.Index+1,
		); err != nil {
			return nil, err
		}
	}
	if err := f.reader.showPrompt(output, "Create follow-up tasks [numbers, a=all, n=none]: "); err != nil {
		return nil, err
	}
	line, err := f.reader.readLine()
	if err != nil {
		return nil, operatorInteractionError(ctx.TaskID(), err)
	}
	if answer := strings.ToLower(strings.TrimSpace(line)); answer == "q" || answer == "pause" {
		return nil, operatorInteractionError(ctx.TaskID(), nil)
	}
	return review.SelectSeparateTaskCandidates(candidates, line)
}

func (f taskReviewLifecycleFrontend) SeparateTaskCreated(
	_ workflow.ReviewAttemptContext,
	candidate review.SeparateTaskCandidate,
	created taskmodel.Task,
) error {
	_, err := fmt.Fprintf(
		f.command.ErrOrStderr(),
		"Created follow-up task %s for review finding %d.\n",
		created.ID,
		candidate.Index+1,
	)
	return err
}

func (f taskReviewLifecycleFrontend) ContinueAfterFollowUpCreationFailure(
	ctx workflow.ReviewAttemptContext,
	candidate review.SeparateTaskCandidate,
	cause error,
) (bool, error) {
	if err := requireOperatorInput(f.command, f.terminal, ctx.TaskID()); err != nil {
		return false, err
	}
	output := f.command.ErrOrStderr()
	if _, err := fmt.Fprintf(
		output,
		"Failed to create follow-up task for review finding %d (%s): %v\n",
		candidate.Index+1,
		candidate.Finding.TaskProposal.Title,
		cause,
	); err != nil {
		return false, err
	}
	if err := f.reader.showPrompt(output, "Continue publication without creating this follow-up task? [y/N]: "); err != nil {
		return false, err
	}
	line, err := f.reader.readLine()
	if err != nil {
		return false, operatorInteractionError(ctx.TaskID(), err)
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer == "q" || answer == "pause" {
		return false, operatorInteractionError(ctx.TaskID(), nil)
	}
	return answer == "y" || answer == "yes", nil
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
	runner := phaseexec.Runner{Store: r.deps.workStore, Paths: r.deps.paths, RepositoryID: run.RepoID, TaskID: run.TaskID, Logger: r.logger}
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
	service := workflow.ReviewLifecycleService{
		Progress:      newWorkflowHeaders(command, deps.terminal, deps.noColor()).Render,
		ReviewEffects: effects,
		ReviewStatus:  deps.reviewStatus,
		Paths:         deps.paths,
		Sources:       taskCtx.Sources,
		RunStore:      deps.taskStateStore,
		WorkStore:     deps.workStore,
		BackendFactory: func(source taskmodel.RepositorySource) (workflow.ReviewLifecycleBackend, error) {
			return invocationTaskBackend[workflow.ReviewLifecycleBackend](deps, source)
		},
		CandidateGit:         deps.reviewCandidateGit,
		DispatchGit:          deps.dispatchGit,
		OutputGit:            deps.outputGit,
		AgentLauncher:        deps.agentLauncher,
		Environment:          environmentEntries(deps.environment),
		UsageCaptureEnv:      deps.usageCaptureEnvironment(),
		InspectResumeSession: deps.inspectResumeSession,
		Logger:               logger,
		ProcessProbe:         deps.processProbe,
		Parents: taskmodel.RelationshipReader{Sources: taskCtx.Sources, Factory: func(source taskmodel.RepositorySource) (taskmodel.Getter, error) {
			return deps.taskBackendFactory(source)
		}},
		Frontend: &taskReviewLifecycleFrontend{
			terminal:    deps.terminal,
			noColor:     deps.noColor(),
			command:     command,
			logger:      logger,
			diagnostics: root.diagnostics,
			reader:      reader,
		},
	}
	service.AgentRunner = taskImplementationRunner{command: command, deps: deps, logger: logger}
	return workflow.Controller{
		ReviewLifecycleService: service,
		Delivery:               newTaskDeliveryService(command, deps, logger, service.Progress),
		FinalizationBackendFactory: func(source taskmodel.RepositorySource) (finalization.Backend, error) {
			return invocationTaskBackend[finalization.Backend](deps, source)
		},
		CleanupGit:         deps.cleanupGit,
		CaptureExperiments: workflowExperimentCapture(deps, root.commandOptions.Dependencies),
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
