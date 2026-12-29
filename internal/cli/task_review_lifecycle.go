package cli

import (
	"context"
	"log/slog"
	"sync"

	"github.com/hea3ven/orpheus/internal/experimentcatalog"
	"github.com/hea3ven/orpheus/internal/logging"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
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
			return runThreadBrowser(p.command, p.reader, prompt, p.terminal.withDefaults(), p.noColor)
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
	outputMode := workflowOutputMode(r.command, r.logger, r.deps.terminal)
	output := openProcessOutput(outputMode, r.diagnostics, !run.Start.Attempt.Execution.Interactive)
	span := logging.Start(ctx, r.logger, "attached agent process", taskRunProcessAttrs(run.RepoID, run.TaskID, run.Start)...)
	runner := phaseexec.Runner{Store: r.deps.taskStateStore.Workflows, Paths: r.deps.paths, RepositoryID: run.RepoID, TaskID: run.TaskID, Logger: r.logger}
	attached := phaseexec.AttachedAgents{Launcher: r.deps.agentLauncher, RecordPID: func(owner work.AttemptRef, pid int) error {
		return implementation.RecordChildPID(runner, owner, pid)
	}}
	result := attached.Run(ctx, run.Start.Attempt.Address, phaseexec.AgentRun{
		Prepared: run.Start.Prepared, Execution: run.Start.Attempt.Execution, Workdir: run.Start.ExecutionDir, Branch: run.Start.Setup.Branch,
		Environment: stateEnvironmentEntries(r.deps.paths),
		Stdin:       r.command.InOrStdin(), Stdout: output.Stdout, Stderr: output.Stderr,
		UsageEnvironment: r.deps.usageCaptureEnvironment(), CaptureUsage: r.deps.captureUsage,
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

		AgentRunner:          taskImplementationRunner{command: command, deps: deps, logger: logger, diagnostics: root.diagnostics},
		AgentLauncher:        deps.agentLauncher,
		Environment:          environmentEntries(deps.environment),
		UsageCaptureEnv:      deps.usageCaptureEnvironment(),
		InspectResumeSession: deps.inspectResumeSession,
		ReviewPresentation: taskReviewPresentation{
			terminal:    deps.terminal,
			noColor:     deps.noColor(),
			command:     command,
			logger:      logger,
			diagnostics: root.diagnostics,
			reader:      reader,
		}.presentation(),
		PublicationGit:    deps.finalizationGit,
		DirectGit:         deps.directPublicationGit,
		ExternalReviewGit: deps.syncGit,
		CleanupGit:        deps.cleanupGit,
		ConflictResolver:  newSyncConflictAgentResolver(command, deps, logger, root.diagnostics),
		PRProvider:        newInvocationGHProvider(deps, logger),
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
		terminal:         deps.terminal,
		diagnostics:      diagnostics,
		launcher:         deps.agentLauncher,
		usageEnvironment: deps.usageCaptureEnvironment(),
		captureUsage:     deps.captureUsage,
		logger:           logger,
	}
}

func workflowExperimentCapture(deps *invocationDependencies, overrides Dependencies) func() (map[string]string, error) {
	capture := overrides.CaptureExperiments
	if capture == nil {
		capture = func(lookup func(string) string) (map[string]string, error) {
			return experimentcatalog.Capture(lookup, overrides.RandIntN)
		}
	}
	return func() (map[string]string, error) {
		return capture(deps.environmentValue)
	}
}
