package cli

import (
	"log/slog"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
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

func taskImplementationPresentation(
	command *cobra.Command,
	terminal TerminalCapabilities,
	logger *slog.Logger,
	diagnostics *terminalDiagnostics,
) implementation.Presentation {
	return implementation.Presentation{
		Stdin:  command.InOrStdin(),
		Stdout: command.OutOrStdout(),
		Stderr: command.ErrOrStderr(),
		OpenOutput: func(interactive bool) phaseexec.ProcessOutput {
			mode := workflowOutputMode(command, logger, terminal)
			return openProcessOutput(mode, diagnostics, !interactive)
		},
		ReportAmbiguousUsage: func(harness string, usage taskstate.RecordRunUsageOptions) {
			reportAmbiguousUsageCapture(command.ErrOrStderr(), harness, usage)
		},
	}
}

func taskBranchSyncPresentation(
	command *cobra.Command,
	terminal TerminalCapabilities,
	logger *slog.Logger,
	diagnostics *terminalDiagnostics,
) branchsync.Presentation {
	return branchsync.Presentation{
		Stdout: command.OutOrStdout(),
		Stderr: command.ErrOrStderr(),
		OpenOutput: func() phaseexec.ProcessOutput {
			mode := workflowOutputMode(command, logger, terminal)
			return openProcessOutput(mode, diagnostics, true)
		},
		ReportAmbiguousUsage: func(harness string, usage taskstate.RecordRunUsageOptions) {
			reportAmbiguousUsageCapture(command.ErrOrStderr(), harness, usage)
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

		AgentLauncher:              adapters.AgentLauncher,
		Environment:                deps.environment,
		RandIntN:                   adapters.RandIntN,
		UsageCaptureEnv:            deps.usageCaptureEnvironment(),
		CaptureUsage:               adapters.CaptureUsage,
		InspectResumeSession:       adapters.InspectResumeSession,
		ImplementationPresentation: taskImplementationPresentation(command, adapters.Terminal, logger, root.diagnostics),
		ReviewPresentation: taskReviewPresentation{
			terminal:    adapters.Terminal,
			noColor:     deps.noColor(),
			command:     command,
			logger:      logger,
			diagnostics: root.diagnostics,
			reader:      reader,
		}.presentation(),
		BranchSyncPresentation: taskBranchSyncPresentation(command, adapters.Terminal, logger, root.diagnostics),
		PublicationGit:         adapters.FinalizationGit,
		DirectGit:              adapters.DirectPublicationGit,
		ExternalReviewGit:      adapters.SyncGit,
		CleanupGit:             adapters.CleanupGit,
		PRProvider:             adapters.PRProvider,
	}
}
