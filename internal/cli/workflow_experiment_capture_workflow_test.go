//go:build integration

package cli_test

import (
	"maps"
	"testing"

	"github.com/hea3ven/orpheus/internal/experiments"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowCapturesRegisteredExperimentsOnlyForNewWork(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	git := &resetFixtureGit{memoryWorktreeRepo: repo}
	f.options.Dependencies.DispatchGit = git
	const env = "ORPHEUS_TEST_EXPERIMENT_EXAMPLE"
	f.options.Dependencies.CaptureExperiments = func(lookup func(string) string) (map[string]string, error) {
		return experiments.Resolve(lookup, experiments.Definition{
			Name: "example", Env: env, Variants: []string{"control", "alternative"}, Default: "control",
		})
	}
	const invalidSelection = `invalid ORPHEUS_TEST_EXPERIMENT_EXAMPLE="invalid"`
	f.options.Environment[env] = "invalid"
	before, item := f.loadFinalTask(taskID)
	refs := maps.Clone(repo.refs)
	f.withAgentExitingWithoutCompletion(2)

	_, _, err := f.execute("task", "run", taskID)

	require.ErrorContains(t, err, invalidSelection)
	assertPreparationRefused(t, f, repo, taskID, before, item)
	assert.Equal(t, refs, repo.refs)

	f.options.Environment[env] = "alternative"
	f.mustExecute("task", "run", taskID)
	assert.Equal(t, map[string]any{"example": "alternative"}, readWorkflowInspection(t, f.workflowFixture, taskID)["experiments"])
	checkout := f.requireTaskWorktree(repo, taskID)

	f.options.Environment[env] = "invalid"
	f.mustExecute("task", "run", taskID)
	assert.Len(t, f.agent.launches, 2, "retry still launches with the captured selection")
	original, originalTask := f.loadFinalTask(taskID)
	require.Len(t, original.Work.Workflows, 1)
	assert.Equal(t, map[string]string{"example": "alternative"}, original.Work.Workflows[0].Experiments)

	checkout.write("draft.txt", "operator edits")
	head, files := checkout.head, maps.Clone(checkout.files)
	refs = maps.Clone(repo.refs)
	_, _, err = f.executeWithInput("y\n", "task", "reset", taskID)

	require.ErrorContains(t, err, invalidSelection)
	unchanged, unchangedTask := f.loadFinalTask(taskID)
	assert.Equal(t, original, unchanged)
	assert.Equal(t, originalTask, unchangedTask)
	assert.Equal(t, head, checkout.head)
	assert.Equal(t, files, checkout.files)
	assert.Equal(t, refs, repo.refs)
	assert.Equal(t, []string{"main"}, git.resolutions, "only the initial setup should fetch")
	assert.Empty(t, git.applies)

	delete(f.options.Environment, env)
	f.run("y\n", "task", "reset", taskID)

	reset, _ := f.loadFinalTask(taskID)
	require.Len(t, reset.Work.Workflows, 2)
	assert.Equal(t, original.Work.Workflows[0], reset.Work.Workflows[0])
	assert.NotNil(t, reset.Work.Workflows[1].ResetRequestedAt)
	view := readWorkflowInspection(t, f.workflowFixture, taskID)
	assert.Equal(t, true, view["reset_pending"])
	assert.Equal(t, map[string]any{"example": "control"}, view["experiments"])
}
