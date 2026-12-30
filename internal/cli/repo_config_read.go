package cli

import (
	"encoding/json"
	"io"
	"slices"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/taskbranch"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

type repoConfigSetting struct {
	Name        string `json:"-"`
	Description string `json:"description"`
	Stored      any    `json:"stored"`
	Effective   any    `json:"effective"`
	Origin      string `json:"origin"`
}

type repoSummaryGuidance struct {
	Style        string `json:"style"`
	Instructions string `json:"instructions"`
}

func repoConfigOrigin(repository, global bool) string {
	switch {
	case repository:
		return "repository"
	case global:
		return "global"
	default:
		return "built-in"
	}
}

func repoConfigString(name, description, stored, global string, effective any) repoConfigSetting {
	setting := repoConfigSetting{Name: name, Description: description, Effective: effective, Origin: repoConfigOrigin(stored != "", global != "")}
	if stored != "" {
		setting.Stored = stored
	}
	return setting
}

func repoConfigBool(name, description string, stored *bool, effective, globalConfigured bool) repoConfigSetting {
	setting := repoConfigSetting{Name: name, Description: description, Effective: effective, Origin: repoConfigOrigin(stored != nil, globalConfigured)}
	if stored != nil {
		setting.Stored = *stored
	}
	return setting
}

func repoConfigBaseSettings(repo registry.Repo, reviews review.Config, global publication.Config, branches taskbranch.Config) []repoConfigSetting {
	policy := repo.ResolvePublicationPolicy(global)
	style, guidance := policy.EffectiveSummaryGuidance()
	styleSetting := repoConfigString(repoConfigSummaryStyle,
		"Selects the built-in summary style (typed or capitalized). Custom summary guidance takes precedence.",
		repo.SummaryGuidanceStyle, global.SummaryGuidanceStyle, policy.SummaryGuidanceStyle)
	guidanceSetting := repoConfigString(repoConfigSummaryGuidance,
		"Instructs agents how to write the commit subject. Custom instructions replace the built-in style guidance.",
		repo.SummaryGuidance, global.SummaryGuidance, repoSummaryGuidance{Style: style, Instructions: guidance})
	if style != publication.SummaryGuidanceStyleCustom {
		guidanceSetting.Origin = styleSetting.Origin
	}
	title := policy.TitleTemplate
	if title == "" {
		title = publication.DefaultTitleTemplate
	}
	return []repoConfigSetting{
		guidanceSetting,
		styleSetting,
		repoConfigString(repoConfigTitleTemplate,
			"Formats the pull request title. Defaults to {{summary}} (the publication commit subject); also supports {{external_ref}}.",
			repo.TitleTemplate, global.TitleTemplate, title),
		repoConfigString(repoConfigBranchTemplate,
			"Names task branches. Supports {{task_id}}, {{task_title}}, and {{external_ref}}.",
			repo.BranchTemplate, branches.Template, taskbranch.ResolveTemplate(repo.BranchTemplate, branches.Template)),
		repoConfigString(repoConfigWorkDirectory,
			"Selects where new task workflows check out work by default: worktree or repo-root.",
			string(repo.WorkDirectory), string(branches.WorkDirectory), taskbranch.ResolveWorkDirectory("", repo.WorkDirectory, branches.WorkDirectory)),
		repoConfigString(repoConfigIntegrationFlow,
			"Selects how reviewed work is delivered by default: pull-request or direct-merge.",
			string(repo.IntegrationFlow), string(global.IntegrationFlow), publication.ResolveIntegrationFlow("", repo.IntegrationFlow, global.IntegrationFlow)),
		repoConfigBool(repoConfigPRDraft,
			"Controls whether new pull requests are created as drafts by default.",
			repo.PRDraft, publication.ResolvePRDraft(nil, repo.PRDraft, global.PRDraft), global.PRDraftConfigured()),
		repoConfigBool(repoConfigIncludePRReviewProcess,
			"Controls whether the generated review-process section is included in the pull request body.",
			repo.IncludePRReviewProcess, reviews.ResolveIncludePRReviewProcess(repo.IncludePRReviewProcess), reviews.IncludePRReviewProcessConfigured()),
	}
}

func resolveRepoConfig(repo registry.Repo, selected string, reviews review.Config, global publication.Config, branches taskbranch.Config) ([]repoConfigSetting, error) {
	settings := repoConfigBaseSettings(repo, reviews, global, branches)
	if selected != "" {
		for _, setting := range settings {
			if setting.Name == selected {
				return []repoConfigSetting{setting}, nil
			}
		}
		settings = nil
	}
	if selected == "" || selected == repoConfigReviewPipeline {
		pipeline, err := review.ResolvePipeline(reviews, "", repo.ReviewPipeline)
		if err != nil {
			return nil, err
		}
		settings = append(settings, repoConfigString(repoConfigReviewPipeline,
			"Selects the review pipeline used when no pipeline is explicitly requested.",
			repo.ReviewPipeline, reviews.DefaultPipeline, pipeline.Name))
	}
	aliases := make([]string, 0, len(repo.ReviewPipelineAliases))
	if alias, ok := repoConfigAliasName(selected); ok {
		aliases = append(aliases, alias)
	} else if selected == "" {
		for alias := range repo.ReviewPipelineAliases {
			aliases = append(aliases, alias)
		}
		slices.Sort(aliases)
	}
	for _, alias := range aliases {
		setting, err := resolveRepoConfigAlias(reviews, alias, repo.ReviewPipelineAliases[alias])
		if err != nil {
			return nil, err
		}
		settings = append(settings, setting)
	}
	return settings, nil
}

func resolveRepoConfigAlias(config review.Config, alias, target string) (repoConfigSetting, error) {
	setting := repoConfigSetting{
		Name:        repoConfigReviewPipelineAliasPrefix + alias,
		Description: "Maps a repository-local --pipeline alias to a named global review pipeline.",
		Origin:      "unset",
	}
	if target == "" {
		return setting, nil
	}
	if err := validateRepoReviewConfigValue(config, setting.Name, target); err != nil {
		return repoConfigSetting{}, err
	}
	setting.Stored, setting.Effective, setting.Origin = target, target, "repository"
	return setting, nil
}

func renderRepoConfigJSON(output io.Writer, name string, settings []repoConfigSetting) error {
	byName := make(map[string]repoConfigSetting, len(settings))
	for _, setting := range settings {
		byName[setting.Name] = setting
	}
	return json.NewEncoder(output).Encode(struct {
		RepositoryName string                       `json:"repository_name"`
		Settings       map[string]repoConfigSetting `json:"settings"`
	}{RepositoryName: name, Settings: byName})
}

const repoConfigNamesHelp = "Supported config names: " +
	repoConfigSummaryGuidance + ", " + repoConfigSummaryStyle + ", " + repoConfigTitleTemplate + ", " +
	repoConfigBranchTemplate + ", " + repoConfigWorkDirectory + ", " + repoConfigIntegrationFlow + ", " + repoConfigPRDraft + ", " +
	repoConfigIncludePRReviewProcess + ", " + repoConfigReviewPipeline + ", and " + repoConfigReviewPipelineAliasPrefix + "<alias>."
