package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskbranch"
	"github.com/hea3ven/orpheus/internal/tasksource/beads"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/spf13/cobra"
)

const (
	repoAddLockOperation    = "repo add"
	repoConfigLockOperation = "repo config"

	summaryGuidanceStyleCustom = "custom"
	summaryGuidanceStylePrompt = "Summary guidance style (typed, capitalized, custom)"
)

func newRepoCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "repo",
		Short: "Manage registered repositories",
		Args:  cobra.NoArgs,
	}

	cmd.AddCommand(
		newRepoAddCommand(opts),
		newRepoConfigCommand(opts),
		newRepoListCommand(opts),
		newRepoRemoveCommand(opts),
		newRepoBeadsDirCommand(opts),
	)
	return cmd
}

func newRepoConfigCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Inspect or update repository configuration",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(newRepoConfigGetCommand(opts), newRepoConfigSetCommand(opts))
	return cmd
}

const (
	repoConfigSummaryGuidance        = "summary-guidance"
	repoConfigSummaryStyle           = "summary-style"
	repoConfigTitleTemplate          = "title-template"
	repoConfigBranchTemplate         = "branch-template"
	repoConfigIntegrationFlow        = "integration-flow"
	repoConfigPRDraft                = "pr-draft"
	repoConfigIncludePRReviewProcess = "include-pr-review-process"

	repoConfigReviewPipeline            = "review-pipeline"
	repoConfigReviewPipelineAliasPrefix = "review-pipeline-alias."
)

func newRepoConfigGetCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <repo-id-name-or-prefix> [config-name]",
		Short: "Show repository configuration",
		Long: "Show repository configuration.\n\n" +
			"Supported config names are summary-guidance, summary-style, title-template, branch-template, " +
			"include-pr-review-process, review-pipeline, and review-pipeline-alias.<alias>.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(command *cobra.Command, args []string) error {
			deps, err := opts.invocation(command)
			if err != nil {
				return err
			}
			paths := deps.paths
			registryCtx, err := loadRegistryContextFromInvocation(deps)
			if err != nil {
				return err
			}
			repo, err := registryCtx.Registry.Resolve(args[0])
			if err != nil {
				return err
			}
			configName := ""
			if len(args) == 2 {
				configName, err = normalizeRepoConfigName(args[1])
				if err != nil {
					return err
				}
			}
			reviewConfig, err := loadRepoConfigReviewConfig(paths, configName)
			if err != nil {
				return err
			}
			publicationConfig, branchConfig, err := loadRepoConfigPublicationAndBranchConfig(paths)
			if err != nil {
				return err
			}
			return renderRepoConfig(command, repo, configName, reviewConfig, publicationConfig, branchConfig)
		},
	}
}

func newRepoConfigSetCommand(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "set <repo-id-name-or-prefix> <config-name> <config-value>",
		Short: "Set or clear repository configuration",
		Long: "Set one repository configuration value. Pass an empty config value to clear it.\n\n" +
			"include-pr-review-process values must be true or false. " +
			"review-pipeline and review-pipeline-alias.<alias> values must name a configured " +
			"global reviews.pipelines entry. Setting an alias to an empty value deletes it.",
		Args: cobra.ExactArgs(3),
		RunE: func(command *cobra.Command, args []string) error {
			return runRepoConfigSet(command, opts, args[0], args[1], args[2])
		},
	}
}

func runRepoConfigSet(command *cobra.Command, opts *rootOptions, token string, configName string, value string) error {
	configName, err := normalizeRepoConfigName(configName)
	if err != nil {
		return err
	}
	value = strings.TrimSpace(value)
	if err := validateRepoConfigValue(configName, value); err != nil {
		return err
	}

	logger := opts.log().With(
		slog.String("component", "cli"),
		slog.String("operation", "repo_config_set"),
		slog.String("token", token),
		slog.String("config_name", configName),
	)

	deps, err := opts.invocation(command)
	if err != nil {
		return err
	}
	paths := deps.paths
	store := deps.registryStore
	return state.WithGlobalMutationLockLogger(command.Context(), paths, repoConfigLockOperation, deps.logger, func() error {
		registryCtx, err := loadRegistryContextFromStore(store)
		if err != nil {
			return err
		}
		var reviewConfig review.Config
		if usesReviewConfig(configName) {
			reviewConfig, err = review.LoadConfig(paths)
			if err != nil {
				return err
			}
		}
		if isReviewPipelineConfigName(configName) {
			if err := validateRepoReviewConfigValue(reviewConfig, configName, value); err != nil {
				return err
			}
		}
		publicationConfig, branchConfig, err := loadRepoConfigPublicationAndBranchConfig(paths)
		if err != nil {
			return err
		}
		repo, err := registryCtx.Registry.Resolve(token)
		if err != nil {
			return err
		}
		updatedRepo := setRepoConfigValue(repo, configName, value)
		if err := replaceRepo(&registryCtx.Registry, updatedRepo); err != nil {
			return err
		}
		if err := registryCtx.Store.Save(registryCtx.Registry); err != nil {
			return err
		}
		logger.DebugContext(command.Context(), "saved repository configuration", slog.String("repo_id", updatedRepo.ID))
		return renderRepoConfig(command, updatedRepo, configName, reviewConfig, publicationConfig, branchConfig)
	})
}

func loadRepoConfigPublicationAndBranchConfig(paths state.Paths) (publication.Config, taskbranch.Config, error) {
	publicationConfig, err := publication.LoadConfig(paths)
	if err != nil {
		return publication.Config{}, taskbranch.Config{}, err
	}
	branchConfig, err := taskbranch.LoadConfig(paths)
	if err != nil {
		return publication.Config{}, taskbranch.Config{}, err
	}
	return publicationConfig, branchConfig, nil
}

func normalizeRepoConfigName(value string) (string, error) {
	name := strings.TrimSpace(value)
	switch name {
	case repoConfigSummaryGuidance,
		repoConfigSummaryStyle,
		repoConfigTitleTemplate,
		repoConfigBranchTemplate,
		repoConfigIntegrationFlow,
		repoConfigPRDraft,
		repoConfigIncludePRReviewProcess,
		repoConfigReviewPipeline:
		return name, nil
	default:
		if alias, ok := repoConfigAliasName(name); ok {
			if alias == "" {
				return "", fmt.Errorf("unknown repo config %q; review pipeline alias name is required", value)
			}
			return repoConfigReviewPipelineAliasPrefix + alias, nil
		}
		return "", fmt.Errorf(
			"unknown repo config %q; expected %q, %q, %q, %q, %q, %q, %q, %q, or %q<alias>",
			value,
			repoConfigSummaryGuidance,
			repoConfigSummaryStyle,
			repoConfigTitleTemplate,
			repoConfigBranchTemplate,
			repoConfigIntegrationFlow,
			repoConfigPRDraft,
			repoConfigIncludePRReviewProcess,
			repoConfigReviewPipeline,
			repoConfigReviewPipelineAliasPrefix,
		)
	}
}

func validateRepoConfigValue(name string, value string) error {
	switch name {
	case repoConfigSummaryStyle:
		if value == "" {
			return nil
		}
		return registry.ValidateSummaryGuidanceStyle(value)
	case repoConfigTitleTemplate:
		return publication.ValidateTitleTemplate(value)
	case repoConfigBranchTemplate:
		return taskbranch.ValidateTemplate(value)
	case repoConfigIntegrationFlow:
		return publication.ValidateIntegrationFlow(publication.IntegrationFlow(value))
	case repoConfigIncludePRReviewProcess, repoConfigPRDraft:
		_, err := parseRepoBoolConfigValue(name, value)
		return err
	default:
		return nil
	}
}

func parseRepoBoolConfigValue(name string, value string) (bool, error) {
	if value == "" {
		return false, nil
	}
	if strings.EqualFold(value, "true") {
		return true, nil
	}
	if strings.EqualFold(value, "false") {
		return false, nil
	}
	return false, fmt.Errorf("repo config %s value %q is invalid; expected true or false", name, value)
}

func loadRepoConfigReviewConfig(paths state.Paths, name string) (review.Config, error) {
	if name != "" && !usesReviewConfig(name) {
		return review.Config{}, nil
	}
	return review.LoadConfig(paths)
}

func usesReviewConfig(name string) bool {
	return name == repoConfigIncludePRReviewProcess || isReviewPipelineConfigName(name)
}

func isReviewPipelineConfigName(name string) bool {
	if name == repoConfigReviewPipeline {
		return true
	}
	_, ok := repoConfigAliasName(name)
	return ok
}

func validateRepoReviewConfigValue(config review.Config, name string, value string) error {
	if !isReviewPipelineConfigName(name) {
		return nil
	}
	if value == "" {
		return nil
	}
	if config.HasPipeline(value) {
		return nil
	}
	return fmt.Errorf(
		"repo config %s target %q does not match a configured global review pipeline; configured pipelines: %s",
		name,
		value,
		strings.Join(config.PipelineNames(), ", "),
	)
}

func setRepoConfigValue(repo registry.Repo, name string, value string) registry.Repo {
	switch name {
	case repoConfigSummaryGuidance:
		repo.SummaryGuidance = value
	case repoConfigSummaryStyle:
		repo.SummaryGuidanceStyle = value
	case repoConfigTitleTemplate:
		repo.TitleTemplate = value
	case repoConfigBranchTemplate:
		repo.BranchTemplate = value
	case repoConfigIntegrationFlow:
		repo.IntegrationFlow = publication.IntegrationFlow(value)
	case repoConfigPRDraft:
		if value == "" {
			repo.PRDraft = nil
			return repo
		}
		parsed, _ := parseRepoBoolConfigValue(name, value)
		repo.PRDraft = &parsed
	case repoConfigIncludePRReviewProcess:
		if value == "" {
			repo.IncludePRReviewProcess = nil
			return repo
		}
		parsed, _ := parseRepoBoolConfigValue(name, value)
		repo.IncludePRReviewProcess = &parsed
	case repoConfigReviewPipeline:
		repo.ReviewPipeline = value
	default:
		if alias, ok := repoConfigAliasName(name); ok {
			repo.ReviewPipelineAliases = setReviewPipelineAlias(repo.ReviewPipelineAliases, alias, value)
		}
	}
	return repo
}

func setReviewPipelineAlias(aliases map[string]string, alias string, value string) map[string]string {
	updated := make(map[string]string, len(aliases)+1)
	for name, target := range aliases {
		updated[name] = target
	}
	if value == "" {
		delete(updated, alias)
		if len(updated) == 0 {
			return nil
		}
		return updated
	}
	updated[alias] = value
	return updated
}

func repoConfigAliasName(name string) (string, bool) {
	if !strings.HasPrefix(name, repoConfigReviewPipelineAliasPrefix) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(name, repoConfigReviewPipelineAliasPrefix)), true
}

func replaceRepo(reg *registry.Registry, updated registry.Repo) error {
	for index, repo := range reg.Repos {
		if repo.ID == updated.ID {
			reg.Repos[index] = updated
			return reg.Validate()
		}
	}
	return fmt.Errorf("repo %q is not registered", updated.ID)
}

func renderRepoConfig(command *cobra.Command, repo registry.Repo, configName string, reviewConfig review.Config, publicationConfig publication.Config, branchConfig taskbranch.Config) error {
	policy := repo.ResolvePublicationPolicy(publicationConfig)
	rows := [][]string{
		{repoConfigSummaryGuidance, displayConfigValue(repo.SummaryGuidance), effectiveSummaryGuidance(policy)},
		{repoConfigSummaryStyle, displayConfigValue(repo.SummaryGuidanceStyle), effectiveSummaryGuidanceStyle(policy)},
		{repoConfigTitleTemplate, displayConfigValue(repo.TitleTemplate), effectiveTitleTemplate(policy.TitleTemplate)},
		{repoConfigBranchTemplate, displayConfigValue(repo.BranchTemplate), taskbranch.ResolveTemplate(repo.BranchTemplate, branchConfig.Template)},
		{repoConfigIntegrationFlow, displayConfigValue(string(repo.IntegrationFlow)), string(publication.ResolveIntegrationFlow("", repo.IntegrationFlow, publicationConfig.IntegrationFlow))},
		{repoConfigIncludePRReviewProcess, displayOptionalBool(repo.IncludePRReviewProcess), effectiveIncludePRReviewProcess(repo, reviewConfig)},
		{repoConfigReviewPipeline, displayConfigValue(repo.ReviewPipeline), effectiveReviewPipeline(repo, reviewConfig)},
		{repoConfigPRDraft, displayOptionalBool(repo.PRDraft), strconv.FormatBool(publication.ResolvePRDraft(repo.PRDraft, publicationConfig.PRDraft))},
	}
	rows = append(rows, reviewPipelineAliasRows(repo)...)
	switch configName {
	case repoConfigSummaryGuidance:
		rows = rows[:1]
	case repoConfigSummaryStyle:
		rows = rows[1:2]
	case repoConfigTitleTemplate:
		rows = rows[2:3]
	case repoConfigBranchTemplate:
		rows = rows[3:4]
	case repoConfigIntegrationFlow:
		rows = rows[4:5]
	case repoConfigIncludePRReviewProcess:
		rows = rows[5:6]
	case repoConfigReviewPipeline:
		rows = rows[6:7]
	case repoConfigPRDraft:
		rows = rows[7:8]
	default:
		if alias, ok := repoConfigAliasName(configName); ok {
			rows = [][]string{reviewPipelineAliasRow(alias, repo.ReviewPipelineAliases[alias])}
		}
	}
	return renderTable(command.OutOrStdout(), []string{"CONFIG", "STORED", "EFFECTIVE"}, rows)
}

func reviewPipelineAliasRows(repo registry.Repo) [][]string {
	aliases := make([]string, 0, len(repo.ReviewPipelineAliases))
	for alias := range repo.ReviewPipelineAliases {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)

	rows := make([][]string, 0, len(aliases))
	for _, alias := range aliases {
		rows = append(rows, reviewPipelineAliasRow(alias, repo.ReviewPipelineAliases[alias]))
	}
	return rows
}

func reviewPipelineAliasRow(alias string, target string) []string {
	return []string{repoConfigReviewPipelineAliasPrefix + alias, displayConfigValue(target), displayConfigValue(target)}
}

func displayConfigValue(value string) string {
	if strings.TrimSpace(value) == "" {
		return "(not set)"
	}
	return value
}

func displayOptionalBool(value *bool) string {
	if value == nil {
		return "(not set)"
	}
	return strconv.FormatBool(*value)
}

func effectiveTitleTemplate(template string) string {
	if strings.TrimSpace(template) == "" {
		return "completion summary"
	}
	return template
}

func effectiveIncludePRReviewProcess(repo registry.Repo, config review.Config) string {
	include := config.IncludePRReviewProcess
	if repo.IncludePRReviewProcess != nil {
		include = *repo.IncludePRReviewProcess
	}
	return strconv.FormatBool(include)
}

func effectiveSummaryGuidance(policy registry.PublicationPolicy) string {
	if policy.SummaryGuidance != "" {
		return policy.SummaryGuidance
	}
	return policy.SummaryGuidanceStyle + " style"
}

func effectiveSummaryGuidanceStyle(policy registry.PublicationPolicy) string {
	if policy.SummaryGuidance != "" {
		return "overridden by custom guidance"
	}
	return policy.SummaryGuidanceStyle
}

func effectiveReviewPipeline(repo registry.Repo, config review.Config) string {
	pipeline, err := review.ResolvePipeline(config, "", repo.ReviewPipeline)
	if err != nil {
		return "invalid: " + err.Error()
	}
	return pipeline.Name
}

func newRepoAddCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "add <path>",
		Short: "Register a repository path",
		Long: "Register a repository path with a fixed task source and prefix.\n\n" +
			"For new managed Gig or Beads storage, --prefix selects the task prefix without prompting. " +
			"Otherwise interactive registration prompts with the repository ID as the default; " +
			"noninteractive registration uses that default. Existing repo-local Beads storage " +
			"keeps its stored prefix; --prefix must match it. Prefixes cannot be changed after registration.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			return runRepoAdd(command, opts, args[0])
		},
	}
	cmd.Flags().String("task-source", "gig", "Task source: gig or beads")
	cmd.Flags().String("prefix", "", "Task prefix for new managed storage (default: repository ID); must match existing local Beads")
	_ = cmd.RegisterFlagCompletionFunc("task-source", fixedCompletion("gig", "beads"))
	return cmd
}

func runRepoAdd(command *cobra.Command, opts *rootOptions, inputPath string) error {
	logger := opts.log().With(
		slog.String("component", "cli"),
		slog.String("operation", "repo_add"),
	)
	logger.DebugContext(command.Context(), "starting repo registration", slog.String("input_path", inputPath))

	deps, err := opts.invocation(command)
	if err != nil {
		return err
	}
	store := deps.registryStore
	paths := deps.paths
	logger.DebugContext(command.Context(), "resolved registry store")

	gitInspection, err := deps.inspectGit(command.Context(), inputPath)
	if err != nil {
		return err
	}
	logger.DebugContext(
		command.Context(),
		"inspected git repository",
		slog.String("repo_root", gitInspection.Root),
		slog.Bool("remote_detected", gitInspection.RemoteCandidate != ""),
		slog.String("remote_candidate_name", gitInspection.RemoteCandidateName),
		slog.String("default_branch_candidate", gitInspection.DefaultBranchCandidate),
		slog.String("default_branch_source", string(gitInspection.DefaultBranchSource)),
	)

	repo, err := registry.NewRepoFromRoot(gitInspection.Root)
	if err != nil {
		return err
	}
	logger.DebugContext(command.Context(), "derived repo identity", slog.String("repo_id", repo.ID), slog.String("repo_name", repo.Name))

	wizard := repoAddWizard{
		reader:      newPromptInput(command.InOrStdin()),
		output:      command.ErrOrStderr(),
		interactive: deps.terminal.withDefaults().InputIsTerminal(command.InOrStdin()),
	}
	if err := configureRepoGitValues(command.Context(), wizard, &repo, gitInspection, logger); err != nil {
		return err
	}
	managed, err := configureRepoTaskSource(command, deps, &repo, gitInspection.Root, wizard, logger)
	if err != nil {
		return err
	}
	if err := configureRepoSummaryGuidance(command.Context(), wizard, &repo, logger); err != nil {
		return err
	}
	if err := configureRepoTitleTemplate(command.Context(), wizard, &repo, logger); err != nil {
		return err
	}

	if err := registerInspectedRepo(command, deps, paths, store, repo, managed, logger); err != nil {
		return err
	}
	return renderRepoAdded(command, repo)
}

func registerInspectedRepo(
	command *cobra.Command,
	deps *invocationDependencies,
	paths state.Paths,
	store registry.Store,
	repo registry.Repo,
	managed bool,
	logger *slog.Logger,
) error {
	return state.WithGlobalMutationLockLogger(command.Context(), paths, repoAddLockOperation, deps.logger, func() error {
		return registerInspectedRepoLocked(command, deps, store, repo, managed, logger)
	})
}

func registerInspectedRepoLocked(
	command *cobra.Command,
	deps *invocationDependencies,
	store registry.Store,
	repo registry.Repo,
	managed bool,
	logger *slog.Logger,
) error {
	registryCtx, err := loadRegistryContextFromStore(store)
	if err != nil {
		return err
	}
	reg := registryCtx.Registry
	if err := reg.Add(repo); err != nil {
		return err
	}
	logger.DebugContext(command.Context(), "validated registry update", slog.Int("repo_count", len(reg.Repos)))

	managedDir, err := initializeManagedRepoSource(command, deps, registryCtx, repo, managed, logger)
	if err != nil {
		return err
	}
	if err := saveRepoRegistration(registryCtx, reg, managed, managedDir); err != nil {
		return err
	}
	logger.DebugContext(
		command.Context(),
		"saved repo registration",
		slog.String("repo_id", repo.ID),
		slog.String("beads_mode", repo.BeadsMode),
		slog.String("beads_prefix", repo.BeadsPrefix),
	)
	return nil
}

func renderRepoAdded(command *cobra.Command, repo registry.Repo) error {
	_, err := fmt.Fprintf(
		command.OutOrStdout(),
		"Added repo %s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
		repo.ID,
		repo.Name,
		repo.Path,
		repo.Remote,
		repo.DefaultBranch,
		repo.Source(),
		repo.StorageMode(),
		repo.Prefix(),
	)
	return err
}

func configureRepoGitValues(
	ctx context.Context,
	wizard repoAddWizard,
	repo *registry.Repo,
	inspection gitmeta.Inspection,
	logger *slog.Logger,
) error {
	remote, defaultBranch, err := confirmGitValues(wizard, inspection)
	if err != nil {
		return err
	}
	repo.Remote = remote
	repo.DefaultBranch = defaultBranch
	logger.DebugContext(
		ctx,
		"confirmed git values",
		slog.Bool("remote_set", repo.Remote != ""),
		slog.String("default_branch", repo.DefaultBranch),
	)
	return nil
}

func configureRepoTaskSource(command *cobra.Command, deps *invocationDependencies, repo *registry.Repo, root string, wizard repoAddWizard, logger *slog.Logger) (bool, error) {
	source, err := command.Flags().GetString("task-source")
	if err != nil {
		return false, err
	}
	prefix, err := command.Flags().GetString("prefix")
	if err != nil {
		return false, err
	}
	prefix = strings.TrimSpace(prefix)
	explicitPrefix := command.Flags().Changed("prefix")
	if explicitPrefix && prefix == "" {
		return false, errors.New("--prefix must not be empty")
	}

	repo.TaskSource = source
	managed := true
	switch source {
	case "gig":
		repo.TaskMode = "managed"
	case "beads":
		managed, err = configureRepoBeads(command, deps, repo, root, logger)
		if err != nil {
			return false, err
		}
	default:
		return false, fmt.Errorf("unsupported task source %q; expected gig or beads", source)
	}
	if !managed {
		if explicitPrefix && prefix != repo.Prefix() {
			return false, fmt.Errorf("--prefix %q conflicts with existing repo-local Beads prefix %q; omit --prefix or use the stored prefix; registration does not rename existing task IDs", prefix, repo.Prefix())
		}
		return false, nil
	}
	if !explicitPrefix {
		prefix, err = wizard.managedTaskPrefix(repo.ID)
		if err != nil {
			return false, err
		}
	}
	if err := validateManagedTaskPrefix(source, prefix); err != nil {
		return false, err
	}
	if source == "gig" {
		repo.TaskPrefix = prefix
	} else {
		repo.BeadsPrefix = prefix
	}
	return true, nil
}

var managedBeadsPrefixPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_-]*$`)

func validateManagedTaskPrefix(source, prefix string) error {
	if prefix == "" || strings.HasPrefix(prefix, "-") || strings.ContainsAny(prefix, "/\\") ||
		strings.ContainsFunc(prefix, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("invalid %s task prefix %q: must be nonempty, not start with '-', and contain no whitespace, control characters, or path separators", source, prefix)
	}
	// Beads derives a SQL database name from the prefix and silently rewrites
	// dots, numeric starts, and trailing hyphens. Require an unchanged prefix so
	// storage and registry identity cannot diverge.
	if source == "beads" && (len(prefix) > 64 || !managedBeadsPrefixPattern.MatchString(prefix) || strings.HasSuffix(prefix, "-")) {
		return fmt.Errorf("invalid Beads task prefix %q: use at most 64 ASCII letters, digits, underscores, or hyphens; start with a letter or underscore and do not end with a hyphen", prefix)
	}
	return nil
}

func configureRepoBeads(
	command *cobra.Command,
	deps *invocationDependencies,
	repo *registry.Repo,
	repoRoot string,
	logger *slog.Logger,
) (bool, error) {
	span := logging.Start(command.Context(), deps.logger, "local Beads inspection",
		slog.String("component", "beads"),
		slog.String("operation", "inspect_local"),
		slog.String("path", repoRoot),
		slog.String("repo_id", repo.ID),
	)
	beadsInspection, err := deps.inspectLocalBeads(repoRoot, slog.String("repo_id", repo.ID))
	if err == nil {
		span.Finish(command.Context(), logging.StatusSuccess,
			slog.String("beads_dir", beadsInspection.BeadsDir),
		)
		repo.BeadsMode = registry.BeadsModeLocal
		repo.BeadsPrefix = beadsInspection.Prefix
		logger.DebugContext(
			command.Context(),
			"detected repo-local Beads mode",
			slog.String("beads_dir", beadsInspection.BeadsDir),
			slog.String("beads_prefix", repo.BeadsPrefix),
		)
		return false, nil
	}
	if !errors.Is(err, beads.ErrNoLocal) {
		span.FinishError(command.Context(), err)
		return false, err
	}
	span.Finish(command.Context(), logging.StatusExpectedAbsence)

	repo.BeadsMode = registry.BeadsModeManaged
	return true, nil
}

func configureRepoSummaryGuidance(ctx context.Context, wizard repoAddWizard, repo *registry.Repo, logger *slog.Logger) error {
	if !wizard.interactive {
		return nil
	}

	style, err := wizard.promptOverrideValue(summaryGuidanceStylePrompt, registry.SummaryGuidanceStyleTyped)
	if err != nil {
		return err
	}
	if style == "" {
		return nil
	}
	if style == summaryGuidanceStyleCustom {
		guidance, err := wizard.promptValue("Custom summary guidance", "", true)
		if err != nil {
			return err
		}
		repo.SummaryGuidance = strings.TrimSpace(guidance)
		logger.DebugContext(
			ctx,
			"configured custom summary guidance",
			slog.String("summary_guidance_style", repo.SummaryGuidanceStyle),
		)
		return nil
	}
	if err := registry.ValidateSummaryGuidanceStyle(style); err != nil {
		return err
	}
	repo.SummaryGuidanceStyle = style
	logger.DebugContext(
		ctx,
		"configured summary guidance",
		slog.String("summary_guidance_style", repo.SummaryGuidanceStyle),
	)
	return nil
}

func configureRepoTitleTemplate(ctx context.Context, wizard repoAddWizard, repo *registry.Repo, logger *slog.Logger) error {
	if !wizard.interactive {
		return nil
	}

	template, err := wizard.promptValue("Publication title template", "", false)
	if err != nil {
		return err
	}
	template = strings.TrimSpace(template)
	if err := publication.ValidateTitleTemplate(template); err != nil {
		return err
	}
	repo.TitleTemplate = template
	logger.DebugContext(
		ctx,
		"configured publication title template",
		slog.Bool("title_template_set", repo.TitleTemplate != ""),
	)
	return nil
}

func initializeManagedRepoSource(
	command *cobra.Command,
	deps *invocationDependencies,
	registryCtx registryContext,
	repo registry.Repo,
	managed bool,
	logger *slog.Logger,
) (string, error) {
	if !managed {
		return "", nil
	}

	if repo.Source() == "gig" {
		dir, err := registryCtx.Store.ManagedGigDir(repo.ID)
		if err != nil {
			return "", err
		}
		if err := deps.initializeGig(dir, repo.Prefix()); err != nil {
			return "", err
		}
		return dir, nil
	}
	managedDir, err := registryCtx.Store.ManagedBeadsDir(repo.ID)
	if err != nil {
		return "", err
	}
	logger.DebugContext(command.Context(), "initializing managed Beads", slog.String("beads_dir", managedDir))
	if err := deps.initializeBeads(managedDir, repo.BeadsPrefix, slog.String("repo_id", repo.ID)); err != nil {
		return "", err
	}
	return managedDir, nil
}

func saveRepoRegistration(registryCtx registryContext, reg registry.Registry, managed bool, managedDir string) error {
	if err := registryCtx.Store.Save(reg); err != nil {
		if managed {
			return fmt.Errorf("managed task source was initialized at %q, but saving the repo registry failed; remove that directory before retrying if you do not want to keep it: %w", managedDir, err)
		}
		return err
	}
	return nil
}

func newRepoListCommand(opts *rootOptions) *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List registered repositories",
		Long:  "List registered repositories in a human-readable table by default, or use --json for agents and tooling.",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, args []string) error {
			logger := opts.log().With(
				slog.String("component", "cli"),
				slog.String("operation", "repo_list"),
			)
			logger.DebugContext(command.Context(), "loading registered repos")

			deps, err := opts.invocation(command)
			if err != nil {
				return err
			}
			registryCtx, err := loadRegistryContextFromInvocation(deps)
			if err != nil {
				return err
			}
			reg := registryCtx.Registry
			logger.DebugContext(command.Context(), "loaded registered repos", slog.Int("repo_count", len(reg.Repos)))
			if jsonOutput {
				return renderRepoListJSON(command.OutOrStdout(), reg.Repos)
			}

			rows := make([][]string, 0, len(reg.Repos))
			for _, repo := range reg.Repos {
				rows = append(rows, []string{
					repo.ID,
					repo.Name,
					repo.Path,
					repo.Remote,
					repo.DefaultBranch,
					repo.Source(),
					repo.StorageMode(),
					repo.Prefix(),
				})
			}
			return renderTable(
				command.OutOrStdout(),
				[]string{"ID", "NAME", "PATH", "REMOTE", "DEFAULT_BRANCH", "TASK_SOURCE", "MODE", "PREFIX"},
				rows,
			)
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "write repository registrations as JSON")
	return cmd
}

type repoListJSONEntry struct {
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	Path          string                 `json:"path"`
	Remote        string                 `json:"remote"`
	DefaultBranch string                 `json:"default_branch"`
	TaskSource    repoListJSONTaskSource `json:"task_source"`
}

type repoListJSONTaskSource struct {
	Kind   string `json:"kind"`
	Mode   string `json:"mode"`
	Prefix string `json:"prefix"`
}

func renderRepoListJSON(output io.Writer, repos []registry.Repo) error {
	entries := make([]repoListJSONEntry, 0, len(repos))
	for _, repo := range repos {
		entries = append(entries, repoListJSONEntry{
			ID:            repo.ID,
			Name:          repo.Name,
			Path:          repo.Path,
			Remote:        repo.Remote,
			DefaultBranch: repo.DefaultBranch,
			TaskSource:    repoListJSONTaskSource{Kind: repo.Source(), Mode: repo.StorageMode(), Prefix: repo.Prefix()},
		})
	}
	return json.NewEncoder(output).Encode(entries)
}

func newRepoBeadsDirCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "beads-dir <repo-id-name-or-prefix>",
		Short: "Print the Beads directory for a registered repository",
		Args:  cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			logger := opts.log().With(
				slog.String("component", "cli"),
				slog.String("operation", "repo_beads_dir"),
				slog.String("token", args[0]),
			)
			logger.DebugContext(command.Context(), "resolving repo Beads directory")

			deps, err := opts.invocation(command)
			if err != nil {
				return err
			}
			registryCtx, err := loadRegistryContextFromInvocation(deps)
			if err != nil {
				return err
			}

			repo, err := registryCtx.Registry.Resolve(args[0])
			if err != nil {
				return err
			}

			beadsDir, err := registryCtx.Store.BeadsDir(repo)
			if err != nil {
				return err
			}
			logger.DebugContext(
				command.Context(),
				"resolved repo Beads directory",
				slog.String("repo_id", repo.ID),
				slog.String("beads_mode", repo.BeadsMode),
				slog.String("beads_prefix", repo.BeadsPrefix),
				slog.String("beads_dir", beadsDir),
			)

			_, err = fmt.Fprintln(command.OutOrStdout(), beadsDir)
			return err
		},
	}
	return cmd
}

func confirmGitValues(wizard repoAddWizard, inspection gitmeta.Inspection) (string, string, error) {
	if !wizard.interactive {
		remote, defaultBranch, err := confirmedGitValuesFromInspection(inspection)
		if err != nil {
			return "", "", err
		}
		emitGitInspectionWarnings(wizard.output, inspection)
		return remote, defaultBranch, nil
	}

	if err := wizard.presentInspection(inspection); err != nil {
		return "", "", err
	}

	remote, err := wizard.promptValue("Git remote", inspection.RemoteCandidate, false)
	if err != nil {
		return "", "", err
	}
	defaultBranch, err := wizard.promptValue("Default branch", inspection.DefaultBranchCandidate, true)
	if err != nil {
		return "", "", err
	}

	return strings.TrimSpace(remote), strings.TrimSpace(defaultBranch), nil
}

func (w repoAddWizard) managedTaskPrefix(defaultPrefix string) (string, error) {
	if !w.interactive {
		return defaultPrefix, nil
	}
	return w.promptValue("Task prefix", defaultPrefix, true)
}

func confirmedGitValuesFromInspection(inspection gitmeta.Inspection) (string, string, error) {
	if inspection.RemoteErr != nil && !errors.Is(inspection.RemoteErr, gitmeta.ErrNoRemote) {
		return "", "", fmt.Errorf("detect git remote: %w", inspection.RemoteErr)
	}

	defaultBranch := strings.TrimSpace(inspection.DefaultBranchCandidate)
	if defaultBranch == "" {
		if inspection.DefaultBranchErr != nil {
			return "", "", fmt.Errorf("detect git default branch: %w", inspection.DefaultBranchErr)
		}
		return "", "", errors.New("detect git default branch: no default branch candidate found")
	}

	return strings.TrimSpace(inspection.RemoteCandidate), defaultBranch, nil
}

func emitGitInspectionWarnings(output io.Writer, inspection gitmeta.Inspection) {
	if inspection.RemoteErr != nil {
		if errors.Is(inspection.RemoteErr, gitmeta.ErrNoRemote) {
			_, _ = fmt.Fprintln(output, "No Git remote detected; storing repo without a remote URL.")
		} else {
			_, _ = fmt.Fprintf(output, "Could not detect Git remote; storing repo without a remote URL: %v\n", inspection.RemoteErr)
		}
	}

	if inspection.DefaultBranchSource == gitmeta.DefaultBranchSourceCurrentBranch {
		_, _ = fmt.Fprintf(
			output,
			"Git origin/HEAD not configured; using current branch %q as the default branch.\n",
			inspection.DefaultBranchCandidate,
		)
	}
}

type repoAddWizard struct {
	reader      *promptInput
	output      io.Writer
	interactive bool
}

func (w repoAddWizard) presentInspection(inspection gitmeta.Inspection) error {
	if _, err := fmt.Fprintln(w.output, "Detected Git repository values. Press Enter to accept a value, or type a replacement."); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w.output, "  repository path: %s\n", inspection.Root); err != nil {
		return err
	}
	if err := w.presentRemoteInspection(inspection); err != nil {
		return err
	}

	if inspection.DefaultBranchErr != nil {
		_, err := fmt.Fprintf(w.output, "  default branch: not detected (%v)\n", inspection.DefaultBranchErr)
		return err
	}

	_, err := fmt.Fprintf(
		w.output,
		"  default branch: %s (from %s)\n",
		inspection.DefaultBranchCandidate,
		inspection.DefaultBranchSource,
	)
	return err
}

func (w repoAddWizard) presentRemoteInspection(inspection gitmeta.Inspection) error {
	if inspection.RemoteErr == nil {
		_, err := fmt.Fprintf(w.output, "  git remote: %s (%s)\n", inspection.RemoteCandidate, inspection.RemoteCandidateName)
		return err
	}
	if errors.Is(inspection.RemoteErr, gitmeta.ErrNoRemote) {
		_, err := fmt.Fprintln(w.output, "  git remote: not detected")
		return err
	}
	_, err := fmt.Fprintf(w.output, "  git remote: not detected (%v)\n", inspection.RemoteErr)
	return err
}

// promptOverrideValue reads an optional value while displaying the compatibility
// default as guidance. An omitted value remains unset so it can inherit a
// machine-wide setting.
func (w repoAddWizard) promptOverrideValue(label string, defaultValue string) (string, error) {
	defaultValue = strings.TrimSpace(defaultValue)
	if err := w.promptLabel(label, defaultValue, false); err != nil {
		return "", err
	}

	line, err := w.reader.readLine()
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", fmt.Errorf("read %s prompt: %w", strings.ToLower(label), err)
	}
	return strings.TrimSpace(line), nil
}

func (w repoAddWizard) promptValue(label string, defaultValue string, required bool) (string, error) {
	defaultValue = strings.TrimSpace(defaultValue)
	if err := w.promptLabel(label, defaultValue, required); err != nil {
		return "", err
	}

	line, err := w.reader.readLine()
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", fmt.Errorf("read %s prompt: %w", strings.ToLower(label), err)
	}

	value := strings.TrimSpace(line)
	if value == "" {
		value = defaultValue
	}
	if required && value == "" {
		return "", fmt.Errorf("%s is required", strings.ToLower(label))
	}
	return value, nil
}

func (w repoAddWizard) promptLabel(label string, defaultValue string, required bool) error {
	if defaultValue != "" {
		return w.reader.showPrompt(w.output, "%s [%s]: ", label, defaultValue)
	}
	if required {
		return w.reader.showPrompt(w.output, "%s: ", label)
	}
	return w.reader.showPrompt(w.output, "%s (optional): ", label)
}

func readerIsTerminal(reader io.Reader) bool {
	file, ok := reader.(*os.File)
	if !ok {
		return false
	}

	return fileDescriptorIsTerminal(file.Fd())
}

func writerIsTerminal(writer io.Writer) bool {
	return inspectWriterTerminal(writer).interactive
}

type writerTerminalInspection struct {
	interactive bool
	writerType  string
	isFile      bool
	fd          uintptr
	name        string
	statMode    string
	statError   string
}

func inspectWriterTerminal(writer io.Writer) writerTerminalInspection {
	inspection := writerTerminalInspection{writerType: fmt.Sprintf("%T", writer)}
	file, ok := writer.(*os.File)
	if !ok {
		return inspection
	}
	inspection.isFile = true
	inspection.fd = file.Fd()
	inspection.name = file.Name()

	stat, err := file.Stat()
	if err != nil {
		inspection.statError = err.Error()
	} else {
		inspection.statMode = stat.Mode().String()
	}
	inspection.interactive = fileDescriptorIsTerminal(inspection.fd)
	return inspection
}
