package cli

import (
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

type taskReviewPresentation struct {
	process  phaseexec.ProcessPresentation
	terminal TerminalCapabilities
	noColor  bool
	command  *cobra.Command
	reader   *promptInput
}

func (p taskReviewPresentation) presentation() review.Presentation {
	return review.Presentation{
		ProcessPresentation: p.process,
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

func newTaskWorkflowController(
	command *cobra.Command,
	root *rootOptions,
	deps *invocationDependencies,
	taskCtx taskContext,
	reader *promptInput,
) workflow.Controller {
	logger := root.log()
	adapters := deps.adapters
	processPresentation := taskProcessPresentation(command, adapters.Terminal, logger, root.diagnostics)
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

		AgentLauncher:        adapters.AgentLauncher,
		Environment:          deps.environment,
		RandIntN:             adapters.RandIntN,
		UsageCaptureEnv:      deps.usageCaptureEnvironment(),
		CaptureUsage:         adapters.CaptureUsage,
		InspectResumeSession: adapters.InspectResumeSession,
		ImplementationPresentation: implementation.Presentation{
			ProcessPresentation: processPresentation,
			Stdin:               command.InOrStdin(),
		},
		ReviewPresentation: taskReviewPresentation{
			process:  processPresentation,
			terminal: adapters.Terminal,
			noColor:  deps.noColor(),
			command:  command,
			reader:   reader,
		}.presentation(),
		BranchSyncPresentation: processPresentation,
		PublicationGit:         adapters.FinalizationGit,
		DirectGit:              adapters.DirectPublicationGit,
		ExternalReviewGit:      adapters.SyncGit,
		CleanupGit:             adapters.CleanupGit,
		PRProvider:             adapters.PRProvider,
	}
}
