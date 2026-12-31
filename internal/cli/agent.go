package cli

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/hea3ven/orpheus/internal/agent"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/spf13/cobra"
)

func newAgentCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Agent-facing Orpheus commands",
		Args:  cobra.NoArgs,
	}

	cmd.AddCommand(newAgentContextCommand(opts), newAgentDoneCommand(opts), newAgentReviewCommand(opts), newAgentThreadCommand(opts))
	return cmd
}

func newAgentContextCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "context",
		Short: "Render the active agent execution context",
		Long:  "Render the active agent execution context. Implementation, repair, and review use compact Markdown with focused reads.",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, args []string) error {
			return runAgentContext(command, opts)
		},
	}
	return cmd
}

func newAgentDoneCommand(opts *rootOptions) *cobra.Command {
	var commitSubject string
	var commitBody string
	var commitBodyFile string
	var publicationCommitSubject string
	var publicationCommitBody string
	var publicationCommitBodyFile string
	var prDescription string
	var prDescriptionFile string
	var technicalExplanation string
	var technicalExplanationFile string
	cmd := &cobra.Command{
		Use:   "done",
		Short: "Record local effort completion and optional cumulative publication updates",
		Long:  agent.AgentDoneHelp(),
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, args []string) error {
			return runAgentDone(command, opts, agentDoneOptions{
				commitSubject:             commitSubject,
				commitBody:                commitBody,
				commitBodyFile:            commitBodyFile,
				publicationCommitSubject:  publicationCommitSubject,
				publicationCommitBody:     publicationCommitBody,
				publicationCommitBodyFile: publicationCommitBodyFile,
				prDescription:             prDescription,
				prDescriptionFile:         prDescriptionFile,
				technicalExplanation:      technicalExplanation,
				technicalExplanationFile:  technicalExplanationFile,
			})
		},
	}
	cmd.Flags().StringVar(&commitSubject, "commit-subject", "", "subject of this effort's local commit")
	cmd.Flags().StringVar(&commitBody, "commit-body", "", "body of this effort's local commit")
	cmd.Flags().StringVar(&commitBodyFile, "commit-body-file", "", "path to local commit body")
	cmd.Flags().StringVar(&publicationCommitSubject, "publication-commit-subject", "", "replace cumulative publication commit subject before publication starts")
	cmd.Flags().StringVar(&publicationCommitBody, "publication-commit-body", "", "replace cumulative publication commit body before publication starts")
	cmd.Flags().StringVar(&publicationCommitBodyFile, "publication-commit-body-file", "", "path to cumulative publication commit body")
	cmd.Flags().StringVar(&prDescription, "pr-description", "", "cumulative PR description (required on first handoff)")
	cmd.Flags().StringVar(&prDescriptionFile, "pr-description-file", "", "path to cumulative PR description")
	cmd.Flags().StringVar(&technicalExplanation, "technical-explanation", "", "markdown technical explanation of code changes")
	cmd.Flags().StringVar(&technicalExplanationFile, "technical-explanation-file", "", "path to markdown technical explanation of code changes")
	_ = cmd.MarkFlagRequired("commit-subject")
	return cmd
}

func newAgentReviewCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "review",
		Short: "Agent-facing review commands",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(newAgentVerdictCommand(opts))
	return cmd
}

func runAgentContext(command *cobra.Command, opts *rootOptions) error {
	logger := opts.log().With(
		slog.String("component", "cli"),
		slog.String("operation", "agent_context"),
	)
	logger.DebugContext(command.Context(), "resolving active agent context")

	deps, err := opts.invocation(command)
	if err != nil {
		return err
	}
	taskCtx, err := loadTaskContextFromInvocation(deps)
	if err != nil {
		return err
	}
	resolver := activeAgentContextResolver(deps, taskCtx, deps.taskStateStore)
	switch strings.TrimSpace(deps.environmentValue("ORPHEUS_AGENT_PURPOSE")) {
	case "", "implementation":
	case "review":
		reviewContext, err := resolver.ResolveReview(command.Context())
		if err != nil {
			return fmt.Errorf("agent context: %w", err)
		}
		_, err = fmt.Fprint(command.OutOrStdout(), agent.RenderReviewContext(reviewContext))
		return err
	case "conflict_resolution":
		conflictContext, err := resolver.ResolveConflictResolution(command.Context())
		if err != nil {
			return fmt.Errorf("agent context: %w", err)
		}
		_, err = fmt.Fprint(command.OutOrStdout(), agent.RenderConflictResolutionContext(conflictContext))
		return err
	default:
		return fmt.Errorf("agent context: unsupported ORPHEUS_AGENT_PURPOSE %q", deps.environmentValue("ORPHEUS_AGENT_PURPOSE"))
	}
	activeContext, err := resolver.Resolve(command.Context())
	if err != nil {
		return fmt.Errorf("agent context: %w", err)
	}
	_, err = fmt.Fprint(command.OutOrStdout(), agent.RenderActiveContext(activeContext))
	return err
}

func resolveText(label, inline, filePath string, readFile func(string) ([]byte, error)) (string, error) {
	hasInline := strings.TrimSpace(inline) != ""
	filePath = strings.TrimSpace(filePath)
	hasFile := filePath != ""
	switch {
	case hasInline && hasFile:
		return "", fmt.Errorf("use exactly one of --%s or --%s-file", flagLabel(label), flagLabel(label))
	case !hasInline && !hasFile:
		return "", fmt.Errorf("%s is required", label)
	case hasInline:
		return inline, nil
	}

	return readNonblankTextFile(label, filePath, readFile)
}

func readNonblankTextFile(label, path string, readFile func(string) ([]byte, error)) (string, error) {
	data, err := readFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s file: %w", label, err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("%s is required; file is empty", label)
	}
	return string(data), nil
}

func flagLabel(label string) string {
	return strings.ReplaceAll(label, " ", "-")
}

type agentDoneOptions struct {
	commitBodyFile            string
	publicationCommitSubject  string
	publicationCommitBody     string
	publicationCommitBodyFile string
	commitSubject             string
	commitBody                string
	prDescription             string
	prDescriptionFile         string
	technicalExplanation      string
	technicalExplanationFile  string
}

func runAgentDone(
	command *cobra.Command,
	opts *rootOptions,
	doneOpts agentDoneOptions,
) error {
	logger := opts.log().With(
		slog.String("component", "cli"),
		slog.String("operation", "agent_done"),
	)
	logger.DebugContext(command.Context(), "resolving active agent completion context")

	deps, err := opts.invocation(command)
	if err != nil {
		return err
	}
	completion, err := doneOpts.resolve(command, deps.adapters.ReadAgentInputFile)
	if err != nil {
		return err
	}

	taskCtx, err := loadTaskContextFromInvocation(deps)
	if err != nil {
		return err
	}

	var completed agent.CompleteResult
	err = deps.withAgentMutation(command, func(owned *invocationDependencies) error {
		service := newAgentCompletionService(owned, taskCtx)
		var err error
		completed, err = service.Complete(command.Context(), completion)
		return err
	})
	if err != nil {
		return fmt.Errorf("agent done: %w", err)
	}

	logger.DebugContext(
		command.Context(),
		"recorded agent completion",
		slog.String("repo_id", completed.Context.Repository.ID),
		slog.String("task_id", completed.Context.Task.ID),
		slog.Int("attempt", completed.Run.Attempt),
	)
	return renderAgentDoneResult(command, completed)
}

func (o agentDoneOptions) resolve(command *cobra.Command, readFile func(string) ([]byte, error)) (agent.CompleteOptions, error) {
	commitBody, err := resolveDoneField(command, "commit-body", o.commitBody, o.commitBodyFile, readFile)
	if err != nil {
		return agent.CompleteOptions{}, fmt.Errorf("agent done: %w", err)
	}
	publicationBody, err := resolveOptionalDoneText(command, "publication-commit-body", o.publicationCommitBody, o.publicationCommitBodyFile, readFile)
	if err != nil {
		return agent.CompleteOptions{}, fmt.Errorf("agent done: %w", err)
	}
	prDescription, err := resolveOptionalDoneText(command, "pr-description", o.prDescription, o.prDescriptionFile, readFile)
	if err != nil {
		return agent.CompleteOptions{}, fmt.Errorf("agent done: %w", err)
	}
	if command.Flags().Changed("publication-commit-subject") && strings.TrimSpace(o.publicationCommitSubject) == "" {
		return agent.CompleteOptions{}, errors.New("publication commit subject is required when supplied")
	}
	technicalExplanation, err := resolveDoneField(command, "technical-explanation", o.technicalExplanation, o.technicalExplanationFile, readFile)
	if err != nil {
		return agent.CompleteOptions{}, fmt.Errorf("agent done: %w", err)
	}

	return agent.CompleteOptions{
		CommitSubject:            o.commitSubject,
		CommitBody:               commitBody,
		PublicationCommitSubject: o.publicationCommitSubject,
		PublicationCommitBody:    publicationBody,
		PRDescription:            prDescription,
		TechnicalExplanation:     technicalExplanation,
	}, nil
}

func newAgentCompletionService(deps *invocationDependencies, taskCtx taskContext) agent.CompletionService {
	store := deps.taskStateStore
	return agent.CompletionService{
		Resolver: activeAgentContextResolver(deps, taskCtx, store),
		RunStore: implementation.CompletionRecorder{Paths: deps.paths, Store: store.Workflows},
		Git:      deps.adapters.AgentGit,
		Logger:   deps.logger,
	}
}

func renderAgentDoneResult(command *cobra.Command, completed agent.CompleteResult) error {
	if completed.Repeated {
		_, err := fmt.Fprintf(
			command.OutOrStdout(),
			"Completion for %s was already recorded for this Orpheus run; no action taken. "+
				"Do not run `orpheus agent done` again after it succeeds. "+
				"The first completion remains authoritative, and post-done edits are not captured by this no-op. "+
				"A local diagnostic was recorded.\n",
			completed.Context.Task.ID,
		)
		return err
	}
	if completed.CommitError != nil {
		_, err := fmt.Fprintf(
			command.OutOrStdout(),
			"Recorded completion for %s, but commit creation failed: %v\n",
			completed.Context.Task.ID,
			completed.CommitError,
		)
		return err
	}
	if completed.Context.Target.Kind != agent.ExecutionTargetMain {
		_, err := fmt.Fprintf(
			command.OutOrStdout(),
			"Recorded completion for %s; advance the workflow with `orpheus task run %s`.\n",
			completed.Context.Task.ID,
			completed.Context.Task.ID,
		)
		return err
	}
	_, err := fmt.Fprintf(command.OutOrStdout(), "Recorded completion for %s; ready for local review.\n", completed.Context.Task.ID)
	return err
}

func resolveOptionalDoneText(command *cobra.Command, flag, inline, filePath string, readFile func(string) ([]byte, error)) (string, error) {
	if !command.Flags().Changed(flag) && !command.Flags().Changed(flag+"-file") {
		return "", nil
	}
	return resolveDoneField(command, flag, inline, filePath, readFile)
}

func resolveDoneField(command *cobra.Command, flag, inline, filePath string, readFile func(string) ([]byte, error)) (string, error) {
	if command.Flags().Changed(flag) && command.Flags().Changed(flag+"-file") {
		return "", fmt.Errorf("use exactly one of --%s or --%s-file", flag, flag)
	}
	label := strings.ReplaceAll(flag, "-", " ")
	if flag == "pr-description" {
		label = "PR description"
	}
	return resolveText(label, inline, filePath, readFile)
}

func activeAgentContextResolver(
	deps *invocationDependencies,
	taskCtx taskContext,
	runStore agent.ContextStateLoader,
) agent.ActiveContextResolver {
	return agent.ActiveContextResolver{
		Paths:    deps.paths,
		Registry: taskCtx.Registry,
		Sources:  taskCtx.Sources,
		BackendFactory: func(source taskmodel.RepositorySource) (agent.ContextBackend, error) {
			backend, err := deps.adapters.TaskBackendFactory(source)
			if err != nil {
				return nil, err
			}
			contextBackend, ok := backend.(agent.ContextBackend)
			if !ok {
				return nil, fmt.Errorf("backend for repo %s does not support agent context", source.Repository.ID)
			}
			return contextBackend, nil
		},
		RunStore: runStore,
		Env:      deps.environment,
		CWD:      deps.agentCWD,
	}
}
