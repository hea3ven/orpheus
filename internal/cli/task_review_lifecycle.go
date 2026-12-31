package cli

import (
	"context"
	"log/slog"
	"sync"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

type taskReviewPresentation struct {
	terminal    TerminalCapabilities
	noColor     bool
	command     *cobra.Command
	logger      *slog.Logger
	diagnostics *terminalDiagnostics
	reader      *promptInput
}

func (p taskReviewPresentation) presentation() review.Presentation {
	return review.Presentation{
		Stdout: p.command.OutOrStdout(),
		Stderr: p.command.ErrOrStderr(),
		OpenOutput: func() phaseexec.ProcessOutput {
			mode := workflowOutputMode(p.command, p.logger, p.terminal)
			return openProcessOutput(mode, p.diagnostics, true)
		},
		ReportAmbiguousUsage: func(harness string, usage taskstate.RecordRunUsageOptions) {
			reportAmbiguousUsageCapture(p.command.ErrOrStderr(), harness, usage)
		},
		PromptPriorFindings: func(taskID string, blockers []review.FreshReviewBlocker) ([]review.FreshReviewBlockerDisposition, error) {
			if err := requireOperatorInput(p.command, p.terminal, taskID); err != nil {
				return nil, err
			}
			return promptFreshReviewBlockerDispositions(p.command, p.reader, blockers)
		},
		PromptManualStep: func(prompt review.ManualStepPrompt) (review.ManualResult, error) {
			if err := requireOperatorInput(p.command, p.terminal, prompt.TaskID()); err != nil {
				return review.ManualResult{}, err
			}
			if p.terminal.AssessReview != nil {
				return p.terminal.AssessReview(p.reader.buffered, prompt)
			}
			return runThreadBrowser(p.command, p.reader, prompt, p.terminal, p.noColor)
		},
		PromptAutomatedBlockers: func(taskID string, blockers review.AutomatedBlockerReview) ([]review.AutomatedBlockerDecision, error) {
			if err := requireOperatorInput(p.command, p.terminal, taskID); err != nil {
				return nil, err
			}
			return promptAutomatedBlockerDecisions(p.command, p.reader, blockers)
		},
		PromptCheckoutRecovery: func(taskID string, failure review.CheckoutFailure) (bool, error) {
			if err := requireOperatorInput(p.command, p.terminal, taskID); err != nil {
				return false, err
			}
			return promptCheckoutRecovery(p.command.ErrOrStderr(), p.reader, failure)
		},
	}
}

type taskImplementationRunner struct {
	command     *cobra.Command
	deps        *invocationDependencies
	logger      *slog.Logger
	diagnostics *terminalDiagnostics
}

func (r taskImplementationRunner) RunImplementation(
	ctx context.Context,
	run implementation.ImplementationRun,
) implementation.ImplementationExecution {
	outputMode := workflowOutputMode(r.command, r.logger, r.deps.adapters.Terminal)
	output := openProcessOutput(outputMode, r.diagnostics, !run.Start.Attempt.Execution.Interactive)
	span := logging.Start(ctx, r.logger, "attached agent process", taskRunProcessAttrs(run.RepoID, run.TaskID, run.Start)...)
	runner := phaseexec.Runner{Store: r.deps.taskStateStore.Workflows, Paths: r.deps.paths, RepositoryID: run.RepoID, TaskID: run.TaskID, Logger: r.logger}
	attached := phaseexec.AttachedAgents{Launcher: r.deps.adapters.AgentLauncher, RecordPID: func(owner work.AttemptRef, pid int) error {
		return implementation.RecordChildPID(runner, owner, pid)
	}}
	result := attached.Run(ctx, run.Start.Attempt.Address, phaseexec.AgentRun{
		Prepared: run.Start.Prepared, Execution: run.Start.Attempt.Execution, Workdir: run.Start.ExecutionDir, Branch: run.Start.Setup.Branch,
		Environment: stateEnvironment(r.deps.paths),
		Stdin:       r.command.InOrStdin(), Stdout: output.Stdout, Stderr: output.Stderr,
		UsageEnvironment: r.deps.usageCaptureEnvironment(), CaptureUsage: r.deps.adapters.CaptureUsage,
		Logger: r.logger, Attempt: run.Start.Attempt.Attempt,
	})
	if result.Err == nil {
		span.Finish(ctx, logging.StatusSuccess, slog.String("lifecycle_outcome", "success"), slog.Int("exit_code", 0))
	} else {
		span.Finish(ctx, taskRunProcessStatus(ctx, result.Err), taskRunProcessOutcomeAttrs(ctx, result.Err)...)
	}
	var finishOnce sync.Once
	finish := func(disposition phaseexec.OutputDisposition) {
		finishOnce.Do(func() {
			output.Close(disposition)
			reportAmbiguousUsageCapture(r.command.ErrOrStderr(), run.Start.Attempt.Execution.Harness, result.Usage)
		})
	}
	return implementation.ImplementationExecution{Result: result, FinishOutput: finish}
}

func newTaskWorkflowController(
	command *cobra.Command,
	root *rootOptions,
	deps *invocationDependencies,
	taskCtx taskContext,
	reader *promptInput,
) workflow.Controller {
	logger := root.log()
	adapters := deps.adapters
	return workflow.Controller{
		Paths:          deps.paths,
		Sources:        taskCtx.Sources,
		BackendFactory: adapters.TaskBackendFactory,
		Store:          deps.taskStateStore,
		Reporter:       newProgressRenderer(command, adapters.Terminal, deps.noColor(), logger),
		Logger:         logger,
		ProcessProbe:   adapters.ProcessProbe,
		DispatchGit:    adapters.DispatchGit,
		OutputGit:      adapters.OutputGit,
		CandidateGit:   adapters.ReviewCandidateGit,
		ReviewEffects:  adapters.ReviewEffects,

		AgentRunner:          taskImplementationRunner{command: command, deps: deps, logger: logger, diagnostics: root.diagnostics},
		AgentLauncher:        adapters.AgentLauncher,
		Environment:          deps.environment,
		RandIntN:             adapters.RandIntN,
		UsageCaptureEnv:      deps.usageCaptureEnvironment(),
		InspectResumeSession: adapters.InspectResumeSession,
		ReviewPresentation: taskReviewPresentation{
			terminal:    adapters.Terminal,
			noColor:     deps.noColor(),
			command:     command,
			logger:      logger,
			diagnostics: root.diagnostics,
			reader:      reader,
		}.presentation(),
		PublicationGit:    adapters.FinalizationGit,
		DirectGit:         adapters.DirectPublicationGit,
		ExternalReviewGit: adapters.SyncGit,
		CleanupGit:        adapters.CleanupGit,
		ConflictResolver:  newSyncConflictAgentResolver(command, deps, logger, root.diagnostics),
		PRProvider:        adapters.PRProvider,
	}
}

func newSyncConflictAgentResolver(
	command *cobra.Command,
	deps *invocationDependencies,
	logger *slog.Logger,
	diagnostics *terminalDiagnostics,
) syncConflictAgentResolver {
	return syncConflictAgentResolver{
		paths:            deps.paths,
		command:          command,
		terminal:         deps.adapters.Terminal,
		diagnostics:      diagnostics,
		launcher:         deps.adapters.AgentLauncher,
		usageEnvironment: deps.usageCaptureEnvironment(),
		captureUsage:     deps.adapters.CaptureUsage,
		logger:           logger,
	}
}
