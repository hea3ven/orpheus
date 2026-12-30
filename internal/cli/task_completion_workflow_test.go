//go:build workflow

package cli_test

import (
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowCompletionProtocolSuggestsContextAwareValues(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	paths, alpha, beta, _ := setupCompletionWorkflowFixture(t, fixture, false)
	registered, err := registryStoreForWorkflow(t, fixture).Load()
	require.NoError(t, err)
	registered.Repos = append(registered.Repos, registryRepoWithoutTaskSource("legacy", "Legacy Repo"))
	require.NoError(t, registryStoreForWorkflow(t, fixture).Save(registered))
	require.NoError(t, state.SeedMemoryConfigYAML(paths, agent.ConfigFile, map[string]any{
		"agents": map[string]any{
			"defaults": map[string]any{"implementer": "builder"},
			"profiles": map[string]any{"builder": map[string]any{"command": "agent"}, "fast": map[string]any{"command": "agent"}},
		},
		"reviews": map[string]any{
			"pipelines": map[string]any{"standard": map[string]any{"steps": []map[string]any{{"kind": "manual", "name": "check"}}}},
		},
	}))

	assertCompletionChoices(t, fixture, []string{"task", "show", ""}, []string{
		"review\tInspect review history, an attempt, or a step",
		"thread\tList or read local review threads",
		"workflow\tInspect workflow context, next action, and pending typed decisions",
		"ar-closed\tClosed task (alpha)",
		"ar-epic-open\tOpen epic (alpha)",
		"ar-open\tOpen task (alpha)",
		"br-epic-running\tRunning epic (beta)",
		"br-open\tBeta task (beta)",
	})
	assertCompletionChoices(t, fixture, []string{"task", "stats", ""}, []string{
		"ar-closed\tClosed task (alpha)",
		"ar-epic-open\tOpen epic (alpha)",
		"ar-open\tOpen task (alpha)",
		"br-epic-running\tRunning epic (beta)",
		"br-open\tBeta task (beta)",
	})
	assertCompletionChoices(t, fixture, []string{"task", "stats", "--detail", ""}, []string{})
	assertCompletionChoices(t, fixture, []string{"task", "stats", "--experiment", ""}, []string{"review_scope"})
	assertCompletionChoices(t, fixture, []string{"task", "stats", "--experiment", "review_scope", "--control", ""}, []string{"full", "incremental"})
	assertCompletionChoices(t, fixture, []string{"task", "stats", "--experiment", "review_scope", ""}, []string{})
	assertCompletionChoices(t, fixture, []string{"task", "show", "review", ""}, []string{
		"ar-closed\tClosed task (alpha)",
		"ar-epic-open\tOpen epic (alpha)",
		"ar-open\tOpen task (alpha)",
		"br-epic-running\tRunning epic (beta)",
		"br-open\tBeta task (beta)",
	})
	assertCompletionChoices(t, fixture, []string{"task", "run", ""}, []string{"ar-open\tOpen task (alpha)", "br-open\tBeta task (beta)"})
	for _, command := range []string{"edit", "block", "unblock"} {
		assertCompletionChoices(t, fixture, []string{"task", command, ""}, []string{
			"ar-epic-open\tOpen epic (alpha)",
			"ar-open\tOpen task (alpha)",
			"br-epic-running\tRunning epic (beta)",
			"br-open\tBeta task (beta)",
		})
	}
	assertCompletionChoices(t, fixture, []string{"task", "start", ""}, []string{
		"ar-epic-open\tOpen epic (alpha)",
		"ar-open\tOpen task (alpha)",
		"br-open\tBeta task (beta)",
	})
	assertCompletionChoices(t, fixture, []string{"task", "config", ""}, []string{"ar-open\tOpen task (alpha)", "br-open\tBeta task (beta)"})
	assertCompletionChoices(t, fixture, []string{"task", "reset", ""}, []string{"ar-open\tOpen task (alpha)", "br-open\tBeta task (beta)"})
	assertCompletionChoices(t, fixture, []string{"task", "close", ""}, []string{"br-epic-running\tRunning epic (beta)"})
	assertCompletionChoices(t, fixture, []string{"task", "list", "--repo", ""}, []string{
		"alpha\tAlpha Repo (" + alpha + ")",
		"beta\tBeta Repo (" + beta + ")",
		"legacy\tLegacy Repo (/fixture/repos/legacy)",
	})
	assertCompletionChoices(t, fixture, []string{"task", "create", "--repo", "alpha", "--parent", ""}, []string{"ar-epic-open\tOpen epic (alpha)"})
	assertCompletionChoices(t, fixture, []string{"task", "edit", "ar-open", "--add-block", ""}, []string{"ar-epic-open\tOpen epic (alpha)"})
	assertCompletionChoices(t, fixture, []string{"task", "start", "ar-open", "--agent", ""}, []string{"builder", "fast"})
	assertCompletionChoices(t, fixture, []string{"task", "start", "ar-open", "--pipeline", ""}, []string{"local", "standard"})
	assertCompletionChoices(t, fixture, []string{"task", "config", "ar-open", "--agent", ""}, []string{"builder", "fast"})
	assertCompletionChoices(t, fixture, []string{"task", "config", "ar-open", "--pipeline", ""}, []string{"local", "standard"})
	assertCompletionChoices(t, fixture, []string{"task", "reset", "ar-open", "--agent", ""}, []string{"builder", "fast"})
	assertCompletionChoices(t, fixture, []string{"task", "reset", "ar-open", "--pipeline", ""}, []string{"local", "standard"})
	assertCompletionChoices(t, fixture, []string{"repo", "config", "get", "alpha", ""}, []string{
		"branch-template", "include-pr-review-process", "integration-flow", "pr-draft",
		"review-pipeline", "review-pipeline-alias.local", "summary-guidance", "summary-style",
		"title-template", "work-directory",
	})
	assertCompletionChoices(t, fixture, []string{"repo", "config", "set", "alpha", "integration-flow", ""}, []string{"direct-merge", "pull-request"})
	assertCompletionChoices(t, fixture, []string{"repo", "config", "set", "alpha", "work-directory", ""}, []string{"repo-root", "worktree"})
}

func TestIntegrationWorkflowCompletionProtocolExcludesEditedEpicFromParentCandidates(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	_, alpha, beta, _ := setupCompletionWorkflowFixture(t, fixture, false)
	withWorkflowSources(t, fixture, map[string]taskSourceResult{
		alpha: {tasks: []taskmodel.Task{
			taskWFTask("ar-epic-open", "Edited epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic),
			taskWFTask("ar-epic-other", "Other epic", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic),
		}},
		beta: {tasks: []taskmodel.Task{taskWFTask("br-epic-running", "Beta epic", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic)}},
	})

	assertCompletionChoices(t, fixture, []string{"task", "edit", "ar-epic-open", "--parent", ""}, []string{"ar-epic-other\tOther epic (alpha)"})
}

func TestIntegrationWorkflowCompletionProtocolUsesOneSnapshotAndToleratesRepositoryFailure(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	_, alpha, _, reads := setupCompletionWorkflowFixture(t, fixture, true)

	stdout, stderr, err := fixture.execute("__complete", "task", "create", "--repo", "alpha", "--blocked-by", "")

	require.NoError(t, err)
	assert.Contains(t, stdout, "ar-open\tOpen task (alpha)")
	assert.NotContains(t, stdout, "br-open")
	assert.NotContains(t, stderr, "broken backend")
	assert.Equal(t, 2, reads.count("list"))
	assert.Contains(t, reads.directories(), alpha)
}

func TestIntegrationWorkflowCompletionProtocolScopesCreateRelationsToCurrentDirectory(t *testing.T) {
	fixture := newCommandWorkflow(t)
	_, alpha, _, _ := setupCompletionWorkflowFixture(t, fixture, false)
	nested := filepath.Join(alpha, "nested")
	fixture.options.TaskWorkingDirectory = nested

	assertCompletionChoices(t, fixture, []string{"task", "create", "--parent", ""}, []string{"ar-epic-open\tOpen epic (alpha)"})
	assertCompletionChoices(t, fixture, []string{"task", "create", "--blocked-by", ""}, []string{"ar-epic-open\tOpen epic (alpha)", "ar-open\tOpen task (alpha)"})

	fixture.options.TaskWorkingDirectory = "/fixture/outside"
	assertCompletionChoices(t, fixture, []string{"task", "create", "--parent", ""}, []string{})
	assertCompletionChoices(t, fixture, []string{"task", "create", "--blocked-by", ""}, []string{})

	fixture.options.TaskWorkingDirectory = nested
	registered, err := registryStoreForWorkflow(t, fixture).Load()
	require.NoError(t, err)
	registered.Repos = append(registered.Repos, registryRepoWithPath("nested", "Nested Repo", nested, "nr"))
	require.NoError(t, registryStoreForWorkflow(t, fixture).Save(registered))
	assertCompletionChoices(t, fixture, []string{"task", "create", "--parent", ""}, []string{})
	assertCompletionChoices(t, fixture, []string{"task", "create", "--blocked-by", ""}, []string{})
}

func TestIntegrationWorkflowCompletionProtocolTruncatesUnicodeDescriptionsOnRuneBoundaries(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	_, alpha, beta, _ := setupCompletionWorkflowFixture(t, fixture, false)
	longTitle := strings.Repeat("猫", 100)
	withWorkflowSources(t, fixture, map[string]taskSourceResult{
		alpha: {tasks: []taskmodel.Task{taskWFTask("ar-open", longTitle, taskmodel.StatusOpen, taskmodel.IssueTypeTask)}},
		beta:  {tasks: []taskmodel.Task{taskWFTask("br-open", "Beta task", taskmodel.StatusOpen, taskmodel.IssueTypeTask)}},
	})

	stdout, _, err := fixture.execute("__complete", "task", "show", "ar-o")

	require.NoError(t, err)
	assert.True(t, utf8.ValidString(stdout), "completion protocol output must be valid UTF-8")
	assert.Equal(t, "ar-open\t"+strings.Repeat("猫", 93)+"...\n:4\n", stdout)
}

func TestIntegrationWorkflowCompletionProtocolResolvesOverlappingPrefixesRegardlessOfRegistrationOrder(t *testing.T) {
	lumaSpec := taskWorkflowRepoSpec("luma", "Luma", "luma")
	lumaSpec.aliases = map[string]string{"luma-pipe": "standard"}
	coreSpec := taskWorkflowRepoSpec("luma-core", "Luma Core", "luma-core")
	coreSpec.aliases = map[string]string{"core-pipe": "standard"}
	apiSpec := taskWorkflowRepoSpec("luma-core-api", "Luma Core API", "luma-core-api")
	apiSpec.aliases = map[string]string{"api-pipe": "standard"}

	orders := []struct {
		name  string
		specs []taskWorkflowRepo
	}{
		{name: "short-first", specs: []taskWorkflowRepo{lumaSpec, coreSpec, apiSpec}},
		{name: "long-first", specs: []taskWorkflowRepo{apiSpec, coreSpec, lumaSpec}},
	}

	for _, order := range orders {
		t.Run(order.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			t.Parallel()
			registered := saveTaskWorkflowRepos(t, fixture, order.specs...)
			require.NoError(t, state.SeedMemoryConfigYAML(fixture.paths, agent.ConfigFile, map[string]any{
				"reviews": map[string]any{
					"pipelines": map[string]any{"standard": map[string]any{"steps": []map[string]any{{"kind": "manual", "name": "check"}}}},
				},
			}))

			coreTask := taskWFTask("luma-core-a1b2c3", "Core task", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
			coreTask.Relations.DependencyIDs = []string{"luma-d4e5f6"}
			lumaTask := taskWFTask("luma-d4e5f6", "Luma task", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
			lumaTask.Relations.DependencyIDs = []string{"luma-core-a1b2c3"}

			withWorkflowSources(t, fixture, map[string]taskSourceResult{
				registered["luma"]: {tasks: []taskmodel.Task{
					lumaTask,
					taskWFTask("luma-epic", "Luma epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic),
				}},
				registered["luma-core"]: {tasks: []taskmodel.Task{
					coreTask,
					taskWFTask("luma-core-epic", "Core epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic),
				}},
				registered["luma-core-api"]: {tasks: []taskmodel.Task{
					taskWFTask("luma-core-api-b7c8d9", "API task", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
					taskWFTask("luma-core-api-epic", "API epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic),
				}},
			})

			assertCompletionChoices(t, fixture, []string{"task", "edit", "luma-core-a1b2c3", "--parent", ""}, []string{
				"luma-core-epic\tCore epic (luma-core)",
			})
			assertCompletionChoices(t, fixture, []string{"task", "edit", "luma-core-a1b2c3", "--add-block", ""}, []string{
				"luma-core-epic\tCore epic (luma-core)",
			})
			assertCompletionChoices(t, fixture, []string{"task", "edit", "luma-core-a1b2c3", "--remove-block", ""}, []string{
				"luma-d4e5f6",
			})
			assertCompletionChoices(t, fixture, []string{"task", "edit", "luma-d4e5f6", "--parent", ""}, []string{
				"luma-epic\tLuma epic (luma)",
			})
			assertCompletionChoices(t, fixture, []string{"task", "edit", "luma-d4e5f6", "--remove-block", ""}, []string{
				"luma-core-a1b2c3",
			})
			assertCompletionChoices(t, fixture, []string{"task", "edit", "luma-core-api-b7c8d9", "--parent", ""}, []string{
				"luma-core-api-epic\tAPI epic (luma-core-api)",
			})
			for _, command := range []string{"start", "config", "reset"} {
				assertCompletionChoices(t, fixture, []string{"task", command, "luma-core-a1b2c3", "--pipeline", ""}, []string{"core-pipe", "standard"})
				assertCompletionChoices(t, fixture, []string{"task", command, "luma-d4e5f6", "--pipeline", ""}, []string{"luma-pipe", "standard"})
				assertCompletionChoices(t, fixture, []string{"task", command, "luma-core-api-b7c8d9", "--pipeline", ""}, []string{"api-pipe", "standard"})
			}
		})
	}
}

func setupCompletionWorkflowFixture(t *testing.T, fixture *workflowFixture, brokenBeta bool) (state.Paths, string, string, *taskSourceReads) {
	t.Helper()

	paths := fixture.paths
	alphaSpec := taskWorkflowRepoSpec("alpha", "Alpha Repo", "ar")
	alphaSpec.aliases = map[string]string{"local": "standard"}
	registered := saveTaskWorkflowRepos(t, fixture, alphaSpec, taskWorkflowRepoSpec("beta", "Beta Repo", "br"))
	betaResult := taskSourceResult{tasks: []taskmodel.Task{
		taskWFTask("br-open", "Beta task", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
		taskWFTask("br-epic-running", "Running epic", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic),
	}}
	if brokenBeta {
		betaResult = taskSourceResult{err: assert.AnError}
	}
	reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{
		registered["alpha"]: {tasks: []taskmodel.Task{
			taskWFTask("ar-open", "Open task", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
			taskWFTask("ar-closed", "Closed task", taskmodel.StatusClosed, taskmodel.IssueTypeTask),
			taskWFTask("ar-epic-open", "Open epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic),
			taskWFTask("ar-bug", "Active bug", taskmodel.StatusOpen, taskmodel.IssueTypeBug),
			taskWFTask("ar-chore", "Active chore", taskmodel.StatusInProgress, taskmodel.IssueTypeChore),
			taskWFTask("ar-unknown", "Unknown item", taskmodel.StatusOpen, taskmodel.IssueTypeUnknown),
		}},
		registered["beta"]: betaResult,
	})
	return paths, registered["alpha"], registered["beta"], reads
}

func assertCompletionChoices(t *testing.T, fixture *workflowFixture, args []string, want []string) {
	t.Helper()
	stdout, stderr, err := fixture.execute(append([]string{"__complete"}, args...)...)
	require.NoError(t, err)
	assert.Contains(t, stderr, "Completion ended with directive")
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	require.NotEmpty(t, lines)
	assert.Equal(t, ":4", lines[len(lines)-1])
	assert.Equal(t, want, lines[:len(lines)-1])
}
