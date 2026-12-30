// Package registry persists Orpheus' machine-local repository registry.
package registry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskbranch"
)

const (
	registryFile = "registry.yaml"

	// BeadsModeLocal means bd commands should run in the registered repo path.
	BeadsModeLocal = "local"

	// BeadsModeManaged means bd commands should run in Orpheus-managed state.
	BeadsModeManaged = "managed"

	// SummaryGuidanceStyleTyped guides agents to write conventional typed summaries.
	SummaryGuidanceStyleTyped = publication.SummaryGuidanceStyleTyped

	// SummaryGuidanceStyleCapitalized guides agents to write capitalized plain-English summaries.
	SummaryGuidanceStyleCapitalized = publication.SummaryGuidanceStyleCapitalized
)

// Repo is a repository record stored in the Orpheus registry.
type Repo struct {
	ID                     string                      `yaml:"id"`
	Name                   string                      `yaml:"name"`
	Path                   string                      `yaml:"path"`
	Remote                 string                      `yaml:"remote,omitempty"`
	DefaultBranch          string                      `yaml:"default_branch,omitempty"`
	TaskSource             string                      `yaml:"task_source,omitempty"`
	TaskMode               string                      `yaml:"task_mode,omitempty"`
	TaskPrefix             string                      `yaml:"task_prefix,omitempty"`
	BeadsMode              string                      `yaml:"beads_mode,omitempty"`
	BeadsPrefix            string                      `yaml:"beads_prefix,omitempty"`
	SummaryGuidance        string                      `yaml:"summary_guidance,omitempty"`
	SummaryGuidanceStyle   string                      `yaml:"summary_guidance_style,omitempty"`
	TitleTemplate          string                      `yaml:"title_template,omitempty"`
	BranchTemplate         string                      `yaml:"branch_template,omitempty"`
	WorkDirectory          taskbranch.WorkDirectory    `yaml:"work_directory,omitempty"`
	IntegrationFlow        publication.IntegrationFlow `yaml:"integration_flow,omitempty"`
	PRDraft                *bool                       `yaml:"pr_draft,omitempty"`
	IncludePRReviewProcess *bool                       `yaml:"include_pr_review_process,omitempty"`
	ReviewPipeline         string                      `yaml:"review_pipeline,omitempty"`
	ReviewPipelineAliases  map[string]string           `yaml:"review_pipeline_aliases,omitempty"`
}

// PublicationPolicy is the resolved publication configuration for a repository.
// Its values are safe for consumers to use without applying compatibility
// defaults for older registry entries themselves.
type PublicationPolicy = publication.Policy

// ResolvePublicationPolicy applies repository, global, and compatibility
// publication defaults. A custom guidance string overrides the named style when
// consumers instruct agents how to write completion summaries.
func (r Repo) ResolvePublicationPolicy(global publication.Config) PublicationPolicy {
	return publication.ResolvePolicy(publication.Policy{
		SummaryGuidance:      r.SummaryGuidance,
		SummaryGuidanceStyle: r.SummaryGuidanceStyle,
		TitleTemplate:        r.TitleTemplate,
	}, global.Policy())
}

// EffectivePublicationPolicy returns a repository's publication policy with
// compatibility defaults applied. It preserves the former repository-only API
// for callers that do not have a global publication configuration.
func (r Repo) EffectivePublicationPolicy() PublicationPolicy {
	return r.ResolvePublicationPolicy(publication.Config{})
}

// Registry is the human-editable YAML schema for registered repositories.
type Registry struct {
	Repos []Repo `yaml:"repos"`
}

// Store persists the registry under the Orpheus data root.
type Store struct {
	paths  state.Paths
	logger *slog.Logger
}

// NewStore returns a YAML-backed registry store using the supplied Orpheus paths.
func NewStore(paths state.Paths) Store {
	return NewStoreWithLogger(paths, nil)
}

// NewStoreWithLogger returns a YAML-backed registry store that emits diagnostics to logger.
func NewStoreWithLogger(paths state.Paths, logger *slog.Logger) Store {
	return Store{paths: paths, logger: logger}
}

// ManagedBeadsDir returns the deterministic Orpheus-managed Beads workspace for repoID.
func (s Store) ManagedBeadsDir(repoID string) (string, error) {
	return ManagedBeadsDir(s.paths, repoID)
}

// BeadsDir returns the directory where Beads commands should run for repo.
func (s Store) BeadsDir(repo Repo) (string, error) {
	return BeadsDir(s.paths, repo)
}

// ManagedBeadsDir returns the deterministic Orpheus-managed Beads workspace for repoID.
func ManagedBeadsDir(paths state.Paths, repoID string) (string, error) {
	return managedSourceDir(paths, repoID, "beads")
}

func managedSourceDir(paths state.Paths, repoID, source string) (string, error) {
	repoID = strings.TrimSpace(repoID)
	if repoID == "" {
		return "", errors.New("repo id is required")
	}
	if repoID == "." || repoID == ".." || strings.ContainsAny(repoID, `/\\`) || filepath.VolumeName(repoID) != "" {
		return "", fmt.Errorf("repo id %q cannot be used in managed task source path", repoID)
	}
	return paths.DataPath(filepath.Join("repos", repoID, source))
}

// BeadsDir returns the directory where Beads commands should run for repo.
func BeadsDir(paths state.Paths, repo Repo) (string, error) {
	normalizedRepo, err := normalizeRepo(repo)
	if err != nil {
		return "", err
	}

	if normalizedRepo.Source() != "beads" {
		return "", fmt.Errorf("repo %q uses %s; beads-dir applies only to Beads repositories", normalizedRepo.ID, normalizedRepo.Source())
	}
	switch normalizedRepo.BeadsMode {
	case BeadsModeLocal:
		return normalizedRepo.Path, nil
	case BeadsModeManaged:
		return ManagedBeadsDir(paths, normalizedRepo.ID)
	case "":
		return "", fmt.Errorf("repo %q has no beads_mode; register it again or edit %s", normalizedRepo.ID, registryFile)
	default:
		return "", fmt.Errorf("repo %q has unsupported beads_mode %q", normalizedRepo.ID, normalizedRepo.BeadsMode)
	}
}

// NewRepoFromRoot derives the repository identity from an already canonical Git worktree root.
func NewRepoFromRoot(root string) (Repo, error) {
	path := filepath.Clean(root)
	if !filepath.IsAbs(path) || filepath.Dir(path) == path {
		return Repo{}, fmt.Errorf("derive repo identity from %q: path must name an absolute repository directory", root)
	}
	name := filepath.Base(path)
	return Repo{ID: name, Name: name, Path: path}, nil
}

// ValidateSummaryGuidanceStyle checks whether style is one of the supported named styles.
// An empty style preserves compatibility with registry entries created before named styles.
func ValidateSummaryGuidanceStyle(style string) error {
	if err := publication.ValidateSummaryGuidanceStyle(style); err != nil {
		return fmt.Errorf("repo %w", err)
	}
	return nil
}

// Load reads and validates the registry. Missing or empty registry state loads as empty.
func (s Store) Load() (Registry, error) {
	path, pathErr := s.paths.DataPath(registryFile)
	span := logging.Start(context.Background(), s.logger, "repo registry load",
		slog.String("component", "registry"),
		slog.String("operation", "load"),
		slog.String("path", path),
	)
	if pathErr != nil {
		err := fmt.Errorf("load repo registry: %w", pathErr)
		span.FinishError(context.Background(), err)
		return Registry{}, err
	}

	var registry Registry
	if err := s.paths.ReadDataYAML(registryFile, &registry); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			span.Finish(context.Background(), logging.StatusExpectedAbsence, slog.Int("repo_count", 0))
			s.logRead(path, false, 0)
			return Registry{}, nil
		}
		err = fmt.Errorf("load repo registry: %w", err)
		span.FinishError(context.Background(), err)
		return Registry{}, err
	}

	normalizedRegistry, err := registry.normalized()
	if err != nil {
		err = fmt.Errorf("load repo registry: %w", err)
		span.FinishError(context.Background(), err)
		return Registry{}, err
	}
	span.Finish(context.Background(), logging.StatusSuccess, slog.Int("repo_count", len(normalizedRegistry.Repos)))
	s.logRead(path, true, len(normalizedRegistry.Repos))
	return normalizedRegistry, nil
}

func (s Store) logRead(path string, found bool, repoCount int) {
	if s.logger == nil {
		return
	}
	s.logger.Info("Repository registry consulted",
		slog.String("component", "registry"),
		slog.String("operation", "load"),
		slog.String("path", path),
		slog.Bool("found", found),
		slog.Int("repo_count", repoCount),
	)
}

// Save validates and writes the registry.
func (s Store) Save(registry Registry) error {
	path, _ := s.paths.DataPath(registryFile)
	span := logging.Start(context.Background(), s.logger, "repo registry save",
		slog.String("component", "registry"),
		slog.String("operation", "save"),
		slog.String("path", path),
	)
	normalizedRegistry, err := registry.normalized()
	if err != nil {
		err = fmt.Errorf("save repo registry: %w", err)
		span.FinishError(context.Background(), err)
		return err
	}
	if normalizedRegistry.Repos == nil {
		normalizedRegistry.Repos = []Repo{}
	}
	if err := s.paths.WriteDataYAML(registryFile, normalizedRegistry); err != nil {
		err = fmt.Errorf("save repo registry: %w", err)
		span.FinishError(context.Background(), err)
		return err
	}
	span.Finish(context.Background(), logging.StatusSuccess, slog.Int("repo_count", len(normalizedRegistry.Repos)))
	return nil
}

// Resolve returns the repository matching token by id, display name, or task prefix.
func (r Registry) Resolve(token string) (Repo, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return Repo{}, errors.New("repo id, name, or task prefix is required")
	}

	normalizedRegistry, err := r.normalized()
	if err != nil {
		return Repo{}, err
	}

	for _, repo := range normalizedRegistry.Repos {
		if repo.ID == token || repo.Name == token || repo.Prefix() == token {
			return repo, nil
		}
	}

	return Repo{}, fmt.Errorf("repo %q is not registered by id, name, or task prefix; run `orpheus repo list` to see registered repositories", token)
}

// Add validates and appends a repository record to the registry.
func (r *Registry) Add(repo Repo) error {
	normalizedRepo, err := normalizeRepo(repo)
	if err != nil {
		return err
	}

	repos := make([]Repo, 0, len(r.Repos)+1)
	repos = append(repos, r.Repos...)
	repos = append(repos, normalizedRepo)

	candidate := Registry{Repos: repos}
	normalizedRegistry, err := candidate.normalized()
	if err != nil {
		return err
	}

	r.Repos = normalizedRegistry.Repos
	return nil
}

// Validate checks required fields and registry-wide uniqueness constraints.
func (r Registry) Validate() error {
	ids := map[string]struct{}{}
	names := map[string]struct{}{}
	paths := map[string]struct{}{}
	prefixes := map[string]struct{}{}
	identifiers := map[string]identifierOwner{}

	for index, repo := range r.Repos {
		normalizedRepo, err := normalizeRepo(repo)
		if err != nil {
			return fmt.Errorf("repo[%d]: %w", index, err)
		}

		if _, ok := paths[normalizedRepo.Path]; ok {
			return fmt.Errorf("duplicate repo path %q: repository is already registered", normalizedRepo.Path)
		}
		paths[normalizedRepo.Path] = struct{}{}

		if _, ok := ids[normalizedRepo.ID]; ok {
			return fmt.Errorf("duplicate repo id %q: choose a different repository directory name or edit %s", normalizedRepo.ID, registryFile)
		}
		ids[normalizedRepo.ID] = struct{}{}

		if _, ok := names[normalizedRepo.Name]; ok {
			return fmt.Errorf("duplicate repo name %q: choose a different repository directory name or edit %s", normalizedRepo.Name, registryFile)
		}
		names[normalizedRepo.Name] = struct{}{}

		if normalizedRepo.Prefix() != "" {
			if _, ok := prefixes[normalizedRepo.Prefix()]; ok {
				return fmt.Errorf("duplicate task prefix %q: task prefixes must be unique across registered repositories", normalizedRepo.Prefix())
			}
			prefixes[normalizedRepo.Prefix()] = struct{}{}
		}

		if err := addIdentifier(identifiers, normalizedRepo.ID, "id", index); err != nil {
			return err
		}
		if err := addIdentifier(identifiers, normalizedRepo.Name, "name", index); err != nil {
			return err
		}
		if normalizedRepo.Prefix() != "" {
			if err := addIdentifier(identifiers, normalizedRepo.Prefix(), "task prefix", index); err != nil {
				return err
			}
		}
	}

	return nil
}

type identifierOwner struct {
	index int
	field string
}

func addIdentifier(identifiers map[string]identifierOwner, value string, field string, index int) error {
	owner, ok := identifiers[value]
	if ok {
		if owner.index == index {
			return nil
		}
		return fmt.Errorf(
			"repo %s %q collides with repo[%d] %s: repo ids, names, and task prefixes must be unique to avoid ambiguous references",
			field,
			value,
			owner.index,
			owner.field,
		)
	}
	identifiers[value] = identifierOwner{index: index, field: field}
	return nil
}

func (r Registry) normalized() (Registry, error) {
	normalizedRepos := make([]Repo, 0, len(r.Repos))
	for index, repo := range r.Repos {
		normalizedRepo, err := normalizeRepo(repo)
		if err != nil {
			return Registry{}, fmt.Errorf("repo[%d]: %w", index, err)
		}
		normalizedRepos = append(normalizedRepos, normalizedRepo)
	}

	normalizedRegistry := Registry{Repos: normalizedRepos}
	if err := normalizedRegistry.Validate(); err != nil {
		return Registry{}, err
	}
	return normalizedRegistry, nil
}

func normalizeRepo(repo Repo) (Repo, error) {
	if err := normalizeTaskSource(&repo); err != nil {
		return Repo{}, err
	}
	repo.ID = strings.TrimSpace(repo.ID)
	repo.Name = strings.TrimSpace(repo.Name)
	repo.Remote = strings.TrimSpace(repo.Remote)
	repo.DefaultBranch = strings.TrimSpace(repo.DefaultBranch)
	repo.BeadsMode = strings.TrimSpace(repo.BeadsMode)
	repo.BeadsPrefix = strings.TrimSpace(repo.BeadsPrefix)
	if err := normalizeRepoConfiguration(&repo); err != nil {
		return Repo{}, err
	}
	if repo.ID == "" {
		return Repo{}, errors.New("repo id is required")
	}
	if repo.Name == "" {
		return Repo{}, errors.New("repo name is required")
	}
	if strings.TrimSpace(repo.Path) == "" {
		return Repo{}, errors.New("repo path is required")
	}
	if !filepath.IsAbs(repo.Path) {
		return Repo{}, fmt.Errorf("repo path %q must be absolute", repo.Path)
	}
	switch repo.BeadsMode {
	case "", BeadsModeLocal, BeadsModeManaged:
	default:
		return Repo{}, fmt.Errorf("repo beads_mode %q is invalid; expected %q or %q", repo.BeadsMode, BeadsModeLocal, BeadsModeManaged)
	}
	if repo.BeadsMode != "" && repo.BeadsPrefix == "" {
		return Repo{}, fmt.Errorf("repo beads_prefix is required when beads_mode is %q", repo.BeadsMode)
	}
	if repo.BeadsMode == "" && repo.BeadsPrefix != "" {
		return Repo{}, errors.New("repo beads_mode is required when beads_prefix is set")
	}
	repo.Path = filepath.Clean(repo.Path)
	return repo, nil
}

func normalizeRepoConfiguration(repo *Repo) error {
	repo.SummaryGuidance = strings.TrimSpace(repo.SummaryGuidance)
	repo.SummaryGuidanceStyle = strings.TrimSpace(repo.SummaryGuidanceStyle)
	if err := ValidateSummaryGuidanceStyle(repo.SummaryGuidanceStyle); err != nil {
		return err
	}
	titleTemplate, err := normalizeTitleTemplate(repo.TitleTemplate)
	if err != nil {
		return err
	}
	repo.TitleTemplate = titleTemplate
	branchTemplate, err := normalizeBranchTemplate(repo.BranchTemplate)
	if err != nil {
		return err
	}
	repo.BranchTemplate = branchTemplate
	repo.WorkDirectory = taskbranch.WorkDirectory(strings.TrimSpace(string(repo.WorkDirectory)))
	if err := taskbranch.ValidateWorkDirectory(repo.WorkDirectory); err != nil {
		return fmt.Errorf("repo work_directory is invalid: %w", err)
	}
	repo.IntegrationFlow = publication.IntegrationFlow(strings.TrimSpace(string(repo.IntegrationFlow)))
	if err := publication.ValidateIntegrationFlow(repo.IntegrationFlow); err != nil {
		return fmt.Errorf("repo integration_flow is invalid: %w", err)
	}
	repo.ReviewPipeline = strings.TrimSpace(repo.ReviewPipeline)
	aliases, err := normalizeReviewPipelineAliases(repo.ReviewPipelineAliases)
	if err != nil {
		return err
	}
	repo.ReviewPipelineAliases = aliases
	return nil
}

func normalizeTitleTemplate(template string) (string, error) {
	template = strings.TrimSpace(template)
	if err := publication.ValidateTitleTemplate(template); err != nil {
		return "", fmt.Errorf("repo title_template is invalid: %w", err)
	}
	return template, nil
}

func normalizeBranchTemplate(template string) (string, error) {
	template = strings.TrimSpace(template)
	if err := taskbranch.ValidateTemplate(template); err != nil {
		return "", fmt.Errorf("repo branch_template is invalid: %w", err)
	}
	return template, nil
}

func normalizeReviewPipelineAliases(raw map[string]string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	aliases := make(map[string]string, len(raw))
	for rawAlias, rawTarget := range raw {
		alias := strings.TrimSpace(rawAlias)
		if alias == "" {
			return nil, errors.New("repo review_pipeline_aliases name is required")
		}
		if _, exists := aliases[alias]; exists {
			return nil, fmt.Errorf("repo review_pipeline_aliases.%s is duplicated after trimming whitespace", alias)
		}
		target := strings.TrimSpace(rawTarget)
		if target == "" {
			return nil, fmt.Errorf("repo review_pipeline_aliases.%s target is required", alias)
		}
		aliases[alias] = target
	}
	return aliases, nil
}
