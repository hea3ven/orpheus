//go:build workflow

package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowRepoConfigExplainsPublicationPolicyPrecedence(t *testing.T) {
	fixture := newCommandWorkflow(t)
	fixture.withRegisteredGigRepos("/fixture/repos/alpha")
	const typed = "Use one commit-style summary line, 80 characters or fewer, formatted as \"<type(fix,feat,test,chore,conf,etc)>: <description>\"; do not include the task/bead ID; do not mention tests even if included."
	const capitalized = "Use one capitalized plain-English summary line, 80 characters or fewer, with no task type prefix, for example \"Replaced the config for abc\"; do not include the task/bead ID; do not mention tests even if included."
	const custom = "Write a concise global release note.\n\nExplain the operator-visible outcome."

	settings := fixture.readRepoConfigJSON()
	require.Len(t, settings, 9)
	assertRepoConfigSetting(t, settings, "summary-guidance", nil, summaryInstructions("typed", typed), "built-in")
	assertRepoConfigSetting(t, settings, "summary-style", nil, "typed", "built-in")
	assertRepoConfigSetting(t, settings, "title-template", nil, "{{summary}}", "built-in")
	assertRepoConfigSetting(t, settings, "branch-template", nil, "orpheus/{{task_id}}", "built-in")
	assertRepoConfigSetting(t, settings, "work-directory", nil, "worktree", "built-in")
	assertRepoConfigSetting(t, settings, "integration-flow", nil, "pull-request", "built-in")
	assertRepoConfigSetting(t, settings, "pr-draft", nil, false, "built-in")
	assertRepoConfigSetting(t, settings, "include-pr-review-process", nil, true, "built-in")
	assertRepoConfigSetting(t, settings, "review-pipeline", nil, "default", "built-in")
	stdout, stderr := fixture.mustExecute("repo", "config", "get", "alpha")
	assert.Empty(t, stderr)
	assert.Contains(t, stdout, "CONFIG")
	assert.Contains(t, stdout, "Names task branches.")

	fixture.setConfig("publication", map[string]any{"summary_guidance_style": "capitalized"})
	settings = fixture.readRepoConfigJSON("summary-guidance")
	assertRepoConfigSetting(t, settings, "summary-guidance", nil, summaryInstructions("capitalized", capitalized), "global")

	fixture.setConfig("publication", map[string]any{
		"summary_guidance": custom, "summary_guidance_style": "capitalized",
		"title_template": "[GLOBAL] {{summary}}", "integration_flow": "direct-merge",
	})
	settings = fixture.readRepoConfigJSON()
	assertRepoConfigSetting(t, settings, "summary-guidance", nil, summaryInstructions("custom", custom), "global")
	assertRepoConfigSetting(t, settings, "summary-style", nil, "capitalized", "global")
	assertRepoConfigSetting(t, settings, "title-template", nil, "[GLOBAL] {{summary}}", "global")
	assertRepoConfigSetting(t, settings, "integration-flow", nil, "direct-merge", "global")

	const repoGuidance = "Write a repository release note.\nKeep the title short."
	const repoTitle = "[{{external_ref}}] {{summary}}"
	for _, setting := range [][2]string{{"summary-guidance", repoGuidance}, {"summary-style", "typed"}, {"title-template", repoTitle}} {
		fixture.mustExecute("repo", "config", "set", "alpha", setting[0], setting[1])
	}
	before := fixture.loadFinalRegistry()
	settings = fixture.readRepoConfigJSON()
	assertRepoConfigSetting(t, settings, "summary-guidance", repoGuidance, summaryInstructions("custom", repoGuidance), "repository")
	assertRepoConfigSetting(t, settings, "summary-style", "typed", "typed", "repository")
	assertRepoConfigSetting(t, settings, "title-template", repoTitle, repoTitle, "repository")
	assert.Equal(t, settings["title-template"], fixture.readRepoConfigJSON("title-template")["title-template"])
	stdout, stderr = fixture.mustExecute("repo", "config", "get", "alpha", "title-template")
	assert.Empty(t, stderr)
	assert.Contains(t, stdout, "Formats the pull request title.")
	assert.Contains(t, stdout, repoTitle)
	assert.NotContains(t, stdout, "summary-style")
	assert.Equal(t, before, fixture.loadFinalRegistry(), "reads must not change stored overrides")

	for _, key := range []string{"summary-guidance", "summary-style", "title-template"} {
		fixture.mustExecute("repo", "config", "set", "alpha", key, "")
	}
	settings = fixture.readRepoConfigJSON()
	assertRepoConfigSetting(t, settings, "summary-guidance", nil, summaryInstructions("custom", custom), "global")
	assertRepoConfigSetting(t, settings, "summary-style", nil, "capitalized", "global")
	assertRepoConfigSetting(t, settings, "title-template", nil, "[GLOBAL] {{summary}}", "global")
	reg := fixture.loadFinalRegistry()
	require.Len(t, reg.Repos, 1)
	assert.Empty(t, reg.Repos[0].SummaryGuidance)
	assert.Empty(t, reg.Repos[0].SummaryGuidanceStyle)
	assert.Empty(t, reg.Repos[0].TitleTemplate)
}

func summaryInstructions(style, instructions string) map[string]any {
	return map[string]any{"style": style, "instructions": instructions}
}

func (f *workflowFixture) readRepoConfigJSON(keys ...string) map[string]map[string]any {
	f.t.Helper()
	args := append([]string{"repo", "config", "get", "alpha", "--json"}, keys...)
	stdout, stderr := f.mustExecute(args...)
	require.Empty(f.t, stderr)
	var read struct {
		RepositoryName string                    `json:"repository_name"`
		Settings       map[string]map[string]any `json:"settings"`
	}
	require.NoError(f.t, json.Unmarshal([]byte(stdout), &read), "output: %s", stdout)
	require.Equal(f.t, "alpha", read.RepositoryName)
	if len(keys) == 1 {
		require.Len(f.t, read.Settings, 1)
		require.Contains(f.t, read.Settings, keys[0])
	}
	return read.Settings
}

func assertRepoConfigSetting(t *testing.T, settings map[string]map[string]any, name string, stored, effective any, origin string) {
	t.Helper()
	setting, exists := settings[name]
	require.True(t, exists, "missing setting %q", name)
	assert.NotEmpty(t, setting["description"], name)
	assert.Contains(t, setting, "stored", name)
	assert.Equal(t, stored, setting["stored"], name)
	assert.Contains(t, setting, "effective", name)
	assert.Equal(t, effective, setting["effective"], name)
	assert.Equal(t, origin, setting["origin"], name)
}

func TestIntegrationWorkflowRepoConfigSetsAndClearsBranchTemplateWithGlobalFallback(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t)
	fixture.withRegisteredGigRepos("/fixture/repos/alpha")
	must := require.New(t)

	fixture.setConfig("tasks", map[string]any{"branch_template": "global/{{task_title}}"})

	stdout, stderr, err := fixture.execute("repo", "config", "get", "alpha", "branch-template")
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "branch-template")
	is.Contains(stdout, "(not set)")
	is.Contains(stdout, "global/{{task_title}}")
	assertRepoConfigSetting(t, fixture.readRepoConfigJSON("branch-template"), "branch-template", nil, "global/{{task_title}}", "global")

	stdout, stderr, err = fixture.execute("repo", "config", "set", "alpha", "branch-template", "repo/{{external_ref}}/{{task_id}}")
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "repo/{{external_ref}}/{{task_id}}")

	reg := fixture.loadFinalRegistry()
	must.Len(reg.Repos, 1)
	is.Equal("repo/{{external_ref}}/{{task_id}}", reg.Repos[0].BranchTemplate)
	assertRepoConfigSetting(t, fixture.readRepoConfigJSON("branch-template"), "branch-template", "repo/{{external_ref}}/{{task_id}}", "repo/{{external_ref}}/{{task_id}}", "repository")

	stdout, stderr, err = fixture.execute("repo", "config", "set", "alpha", "branch-template", "")
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "global/{{task_title}}")
	reg = fixture.loadFinalRegistry()
	is.Empty(reg.Repos[0].BranchTemplate)
}

func TestIntegrationWorkflowRepoConfigWorkDirectoryPrecedenceClearingAndValidation(t *testing.T) {
	f := newCommandWorkflow(t)
	f.withRegisteredGigRepos("/fixture/repos/alpha")

	stdout, stderr := f.mustExecute("repo", "config", "get", "alpha", "work-directory")
	assert.Empty(t, stderr)
	assertRepoConfigDetailText(t, stdout, "work-directory", "(not set)", "worktree", "built-in")
	allText, stderr := f.mustExecute("repo", "config", "get", "alpha")
	assert.Empty(t, stderr)
	assertRepoConfigTableRow(t, allText, "work-directory", "(not set)", "worktree", "built-in")
	assertRepoConfigSetting(t, f.readRepoConfigJSON("work-directory"), "work-directory", nil, "worktree", "built-in")
	assertRepoConfigSetting(t, f.readRepoConfigJSON(), "work-directory", nil, "worktree", "built-in")

	f.setConfig("tasks", map[string]any{"work_directory": "repo-root"})
	stdout, stderr = f.mustExecute("repo", "config", "get", "alpha", "work-directory")
	assert.Empty(t, stderr)
	assertRepoConfigDetailText(t, stdout, "work-directory", "(not set)", "repo-root", "global")
	allText, stderr = f.mustExecute("repo", "config", "get", "alpha")
	assert.Empty(t, stderr)
	assertRepoConfigTableRow(t, allText, "work-directory", "(not set)", "repo-root", "global")
	assertRepoConfigSetting(t, f.readRepoConfigJSON("work-directory"), "work-directory", nil, "repo-root", "global")
	assertRepoConfigSetting(t, f.readRepoConfigJSON(), "work-directory", nil, "repo-root", "global")

	for _, choice := range []struct {
		value     string
		stored    any
		effective string
		origin    string
	}{
		{"worktree", "worktree", "worktree", "repository"},
		{"repo-root", "repo-root", "repo-root", "repository"},
	} {
		stdout, stderr = f.mustExecute("repo", "config", "set", "alpha", "work-directory", choice.value)
		assert.Empty(t, stderr)
		assertRepoConfigDetailText(t, stdout, "work-directory", choice.value, choice.effective, choice.origin)
		assertRepoConfigSetting(t, f.readRepoConfigJSON("work-directory"), "work-directory", choice.stored, choice.effective, choice.origin)
		assertRepoConfigSetting(t, f.readRepoConfigJSON(), "work-directory", choice.stored, choice.effective, choice.origin)
		reg := f.loadFinalRegistry()
		require.Len(t, reg.Repos, 1)
		assert.Equal(t, choice.value, string(reg.Repos[0].WorkDirectory))
	}

	// Reject invalid values without replacing the existing valid setting.
	before := f.loadFinalRegistry()
	for _, invalid := range []string{"repo_root", "invalid"} {
		stdout, _, err := f.execute("repo", "config", "set", "alpha", "work-directory", invalid)
		require.ErrorContains(t, err, "work_directory")
		assert.Empty(t, stdout)
		assert.Equal(t, before, f.loadFinalRegistry())
	}
	assertRepoConfigSetting(t, f.readRepoConfigJSON("work-directory"), "work-directory", "repo-root", "repo-root", "repository")

	// Clearing restores global inheritance.
	stdout, stderr = f.mustExecute("repo", "config", "set", "alpha", "work-directory", "")
	assert.Empty(t, stderr)
	assertRepoConfigDetailText(t, stdout, "work-directory", "(not set)", "repo-root", "global")
	assert.Empty(t, f.loadFinalRegistry().Repos[0].WorkDirectory)
	assertRepoConfigSetting(t, f.readRepoConfigJSON("work-directory"), "work-directory", nil, "repo-root", "global")

	// Invalid global tasks.work_directory blocks reads and writes without mutating the registry.
	beforeInvalidGlobal := f.loadFinalRegistry()
	f.setConfig("tasks", map[string]any{"work_directory": "repo_root"})
	stdout, _, err := f.execute("repo", "config", "set", "alpha", "work-directory", "worktree")
	require.ErrorContains(t, err, "work_directory")
	assert.Empty(t, stdout)
	assert.Equal(t, beforeInvalidGlobal, f.loadFinalRegistry())
	stdout, _, err = f.execute("repo", "config", "get", "alpha", "--json")
	require.ErrorContains(t, err, "work_directory")
	assert.Empty(t, stdout)
}

func assertRepoConfigDetailText(t *testing.T, stdout, name, stored, effective, origin string) {
	t.Helper()
	assert.Contains(t, stdout, name+"\n")
	assert.Contains(t, stdout, "Stored: "+stored+"\n")
	assert.Contains(t, stdout, "Effective: "+effective+"\n")
	assert.Contains(t, stdout, "Origin: "+origin+"\n")
}

func assertRepoConfigTableRow(t *testing.T, stdout, name, stored, effective, origin string) {
	t.Helper()
	want := append([]string{name}, strings.Fields(stored+" "+effective+" "+origin)...)
	for _, line := range strings.Split(stdout, "\n") {
		if !strings.HasPrefix(line, name+" ") {
			continue
		}
		fields := strings.Fields(line)
		require.GreaterOrEqual(t, len(fields), len(want), "row: %q", line)
		assert.Equal(t, want, fields[:len(want)])
		return
	}
	t.Fatalf("missing table row for %q in:\n%s", name, stdout)
}

func TestIntegrationWorkflowRepoConfigPRDraftOverridesAndRestoresInheritance(t *testing.T) {
	f := newCommandWorkflow(t)
	f.withRegisteredGigRepos("/fixture/repos/alpha")
	stdout, stderr, err := f.execute("repo", "config", "get", "alpha", "pr-draft")
	require.NoError(t, err)
	assert.Empty(t, stderr)
	assert.Contains(t, stdout, "(not set)")
	assert.Contains(t, stdout, "false")

	f.setConfig("publication", map[string]any{"pr_draft": false})
	assertRepoConfigSetting(t, f.readRepoConfigJSON("pr-draft"), "pr-draft", nil, false, "global")
	f.setConfig("publication", map[string]any{"pr_draft": true})
	for _, choice := range []struct {
		value     string
		stored    any
		effective bool
		origin    string
	}{
		{"false", false, false, "repository"},
		{"true", true, true, "repository"},
		{"", nil, true, "global"},
	} {
		_, stderr := f.mustExecute("repo", "config", "set", "alpha", "pr-draft", choice.value)
		assert.Empty(t, stderr)
		assertRepoConfigSetting(t, f.readRepoConfigJSON("pr-draft"), "pr-draft", choice.stored, choice.effective, choice.origin)
		reg := f.loadFinalRegistry()
		if choice.value == "" {
			assert.Nil(t, reg.Repos[0].PRDraft)
		} else {
			require.NotNil(t, reg.Repos[0].PRDraft)
			assert.Equal(t, choice.value == "true", *reg.Repos[0].PRDraft)
		}
	}
	before := f.loadFinalRegistry()
	_, _, err = f.execute("repo", "config", "set", "alpha", "pr-draft", "maybe")
	require.ErrorContains(t, err, "expected true or false")
	assert.Equal(t, before, f.loadFinalRegistry())
	stdout, _, err = f.execute("repo", "config", "get", "alpha", "pr-draft")
	require.NoError(t, err)
	assert.Contains(t, stdout, "(not set)")
	assert.Contains(t, stdout, "true")
}

func TestIntegrationWorkflowRepoConfigSetsAndClearsIncludePRReviewProcess(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t)
	fixture.withRegisteredGigRepos("/fixture/repos/alpha")
	must := require.New(t)

	stdout, stderr, err := fixture.execute(
		"repo", "config", "get", "alpha", "include-pr-review-process",
	)
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "include-pr-review-process")
	is.Contains(stdout, "(not set)")
	is.Contains(stdout, "true")

	stdout, stderr, err = fixture.execute(
		"repo", "config", "set", "alpha", "include-pr-review-process", "false",
	)
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "include-pr-review-process")
	is.Contains(stdout, "false")

	reg := fixture.loadFinalRegistry()
	must.Len(reg.Repos, 1)
	must.NotNil(reg.Repos[0].IncludePRReviewProcess)
	is.False(*reg.Repos[0].IncludePRReviewProcess)
	assertRepoConfigSetting(t, fixture.readRepoConfigJSON("include-pr-review-process"), "include-pr-review-process", false, false, "repository")

	fixture.setConfig("reviews", map[string]any{"include_pr_review_process": false})
	stdout, stderr, err = fixture.execute(
		"repo", "config", "set", "alpha", "include-pr-review-process", "true",
	)
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "true")

	reg = fixture.loadFinalRegistry()
	must.Len(reg.Repos, 1)
	must.NotNil(reg.Repos[0].IncludePRReviewProcess)
	is.True(*reg.Repos[0].IncludePRReviewProcess)

	stdout, stderr, err = fixture.execute(
		"repo", "config", "set", "alpha", "include-pr-review-process", "",
	)
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "(not set)")
	is.Contains(stdout, "false")

	reg = fixture.loadFinalRegistry()
	must.Len(reg.Repos, 1)
	is.Nil(reg.Repos[0].IncludePRReviewProcess)
	assertRepoConfigSetting(t, fixture.readRepoConfigJSON("include-pr-review-process"), "include-pr-review-process", nil, false, "global")
}

func TestIntegrationWorkflowRepoConfigSetInvalidGlobalPublicationFlowDoesNotMutateRegistry(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t)
	fixture.withRegisteredGigRepos("/fixture/repos/alpha")
	must := require.New(t)

	before := fixture.loadFinalRegistry()
	fixture.setConfig("publication", map[string]any{"integration_flow": "invalid-flow"})

	stdout, _, err := fixture.execute(
		"repo", "config", "set", "alpha", "summary-guidance", "would otherwise persist",
	)
	must.Error(err)
	is.Empty(stdout)
	after := fixture.loadFinalRegistry()
	is.Equal(before, after)

	stdout, _, err = fixture.execute("repo", "config", "get", "alpha", "--json")
	must.ErrorContains(err, "invalid-flow")
	is.Empty(stdout)
	is.Equal(before, fixture.loadFinalRegistry())
}

func TestIntegrationWorkflowRepoConfigSetsAndClearsReviewPipelineDefault(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t)
	fixture.withRegisteredGigRepos("/fixture/repos/alpha")
	must := require.New(t)

	fixture.withReviewPipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "manual", "name": "standard-review"}},
		"go":       {{"kind": "manual", "name": "go-review"}},
	})

	stdout, stderr, err := fixture.execute("repo", "config", "set", "alpha", "review-pipeline", "go")
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "review-pipeline")
	is.Contains(stdout, "go")

	stdout, stderr, err = fixture.execute("repo", "config", "get", "alpha", "review-pipeline")
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "review-pipeline")
	is.Contains(stdout, "go")
	is.NotContains(stdout, "summary-guidance")
	assertRepoConfigSetting(t, fixture.readRepoConfigJSON("review-pipeline"), "review-pipeline", "go", "go", "repository")

	reg := fixture.loadFinalRegistry()
	must.Len(reg.Repos, 1)
	is.Equal("go", reg.Repos[0].ReviewPipeline)

	stdout, stderr, err = fixture.execute("repo", "config", "set", "alpha", "review-pipeline", "")
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "(not set)")
	is.Contains(stdout, "standard")

	reg = fixture.loadFinalRegistry()
	must.Len(reg.Repos, 1)
	is.Empty(reg.Repos[0].ReviewPipeline)
	assertRepoConfigSetting(t, fixture.readRepoConfigJSON("review-pipeline"), "review-pipeline", nil, "standard", "global")
}

func TestIntegrationWorkflowRepoConfigSetsAndClearsReviewPipelineAlias(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t)
	fixture.withRegisteredGigRepos("/fixture/repos/alpha")
	must := require.New(t)

	fixture.withReviewPipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "manual", "name": "standard-review"}},
		"go":       {{"kind": "manual", "name": "go-review"}},
	})

	stdout, stderr, err := fixture.execute(
		"repo", "config", "set", "alpha", "review-pipeline-alias.quick", "go",
	)
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "review-pipeline-alias.quick")
	is.Contains(stdout, "go")

	stdout, stderr, err = fixture.execute("repo", "config", "get", "alpha")
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "review-pipeline-alias.quick")
	is.Contains(stdout, "go")

	reg := fixture.loadFinalRegistry()
	must.Len(reg.Repos, 1)
	is.Equal(map[string]string{"quick": "go"}, reg.Repos[0].ReviewPipelineAliases)
	const key = "review-pipeline-alias.quick"
	settings := fixture.readRepoConfigJSON()
	assertRepoConfigSetting(t, settings, key, "go", "go", "repository")
	assert.Equal(t, settings[key], fixture.readRepoConfigJSON(key)[key])

	fixture.withReviewPipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "manual", "name": "standard-review"}},
	})
	stdout, _, err = fixture.execute("repo", "config", "get", "alpha", "--json", key)
	require.ErrorContains(t, err, "does not match a configured global review pipeline")
	assert.Empty(t, stdout)
	assert.Equal(t, reg, fixture.loadFinalRegistry())

	stdout, stderr, err = fixture.execute(
		"repo", "config", "set", "alpha", "review-pipeline-alias.quick", "",
	)
	require.NoError(t, err)
	is.Empty(stderr)
	is.Contains(stdout, "review-pipeline-alias.quick")
	is.Contains(stdout, "(not set)")

	reg = fixture.loadFinalRegistry()
	must.Len(reg.Repos, 1)
	is.Empty(reg.Repos[0].ReviewPipelineAliases)
	assert.NotContains(t, fixture.readRepoConfigJSON(), key)
	assertRepoConfigSetting(t, fixture.readRepoConfigJSON(key), key, nil, nil, "unset")
}

func TestIntegrationWorkflowRepoConfigRejectsUnknownReviewPipelineWithoutMutatingRegistry(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t)
	fixture.withRegisteredGigRepos("/fixture/repos/alpha")
	must := require.New(t)

	fixture.withReviewPipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "manual", "name": "standard-review"}},
	})

	for _, args := range [][]string{
		{"repo", "config", "set", "alpha", "review-pipeline", "missing"},
		{"repo", "config", "set", "alpha", "review-pipeline-alias.quick", "missing"},
	} {
		stdout, _, err := fixture.execute(args...)
		must.Error(err)
		is.Empty(stdout)
		is.ErrorContains(err, "does not match a configured global review pipeline")
		is.ErrorContains(err, "configured pipelines: standard")
	}

	reg := fixture.loadFinalRegistry()
	must.Len(reg.Repos, 1)
	is.Empty(reg.Repos[0].ReviewPipeline)
	is.Empty(reg.Repos[0].ReviewPipelineAliases)
}

func (f *workflowFixture) withReviewPipelines(defaultPipeline string, pipelines map[string][]map[string]any) {
	f.t.Helper()
	configured := make(map[string]any, len(pipelines))
	for name, steps := range pipelines {
		configured[name] = map[string]any{"steps": steps}
	}
	f.setConfig("reviews", map[string]any{"default_pipeline": defaultPipeline, "pipelines": configured})
}
func TestIntegrationWorkflowRepoConfigRejectsInvalidPublicationSettingWithoutMutation(t *testing.T) {
	fixture := newCommandWorkflow(t)
	fixture.withRegisteredGigRepos("/fixture/repos/alpha")
	_, _, err := fixture.execute("repo", "config", "set", "alpha", "title-template", "[OPS] {{summary}}")
	require.NoError(t, err)
	before := fixture.loadFinalRegistry()
	help, _ := fixture.mustExecute("repo", "config", "get", "--help")
	for _, name := range []string{"summary-guidance", "summary-style", "title-template", "branch-template", "work-directory", "integration-flow", "pr-draft", "include-pr-review-process", "review-pipeline", "review-pipeline-alias.<alias>", "--json"} {
		assert.Contains(t, help, name)
	}
	setHelp, _ := fixture.mustExecute("repo", "config", "set", "--help")
	assert.Contains(t, setHelp, "work-directory")
	assert.Contains(t, setHelp, "repo-root")
	for _, test := range []struct{ key, value, want string }{
		{"summary-style", "informal", "invalid"},
		{"title-template", "{{task_id}}: {{summary}}", "unsupported placeholder"},
		{"branch-template", "{{summary}}", "unsupported placeholder"},
		{"work-directory", "repo_root", "invalid"},
		{"unknown", "value", "unknown"},
	} {
		t.Run(test.key, func(t *testing.T) {
			stdout, _, err := fixture.execute("repo", "config", "set", "alpha", test.key, test.value)
			require.ErrorContains(t, err, test.want)
			assert.Empty(t, stdout)
			assert.Equal(t, before, fixture.loadFinalRegistry())
		})
	}
}
