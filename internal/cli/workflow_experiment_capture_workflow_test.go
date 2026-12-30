//go:build workflow

package cli_test

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowCapturesRegisteredExperimentsOnlyForNewWork(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	git := &resetFixtureGit{memoryWorktreeRepo: repo}
	f.options.Dependencies.DispatchGit = git
	const env = "ORPHEUS_EXPERIMENT_REVIEW_SCOPE"
	const invalidSelection = `invalid ORPHEUS_EXPERIMENT_REVIEW_SCOPE="invalid"`
	failIfRandomized := func(int) int {
		t.Fatal("unexpected random selection")
		return 0
	}

	// Invalid explicit selection refuses both task start and auto-starting task run without state changes.
	f.options.Environment[env] = "invalid"
	f.options.Dependencies.RandIntN = failIfRandomized
	before, item := f.loadFinalTask(taskID)
	refs := maps.Clone(repo.refs)
	f.withAgentExitingWithoutCompletion(3)

	_, _, err := f.execute("task", "start", taskID)
	require.ErrorContains(t, err, invalidSelection)
	assertPreparationRefused(t, f, repo, taskID, before, item)

	_, _, err = f.execute("task", "run", taskID)
	require.ErrorContains(t, err, invalidSelection)
	assertPreparationRefused(t, f, repo, taskID, before, item)
	assert.Equal(t, refs, repo.refs)

	// Unset env var selects uniformly at random via RandIntN on workflow creation.
	delete(f.options.Environment, env)
	var drawSizes []int
	f.options.Dependencies.RandIntN = func(n int) int {
		drawSizes = append(drawSizes, n)
		return 1
	}
	f.mustExecute("task", "run", taskID)
	assert.Equal(t, []int{2}, drawSizes)
	assert.Equal(t, map[string]any{"review_scope": "incremental"}, readWorkflowInspection(t, f.workflowFixture, taskID)["experiments"])
	checkout := f.requireTaskWorktree(repo, taskID)

	// Retrying or reconfiguring an existing workflow preserves its recorded selection regardless of env and never re-randomizes.
	f.options.Dependencies.RandIntN = failIfRandomized
	for _, tc := range []struct {
		envVal, prDraft string
	}{{"invalid", "true"}, {"full", "false"}} {
		f.options.Environment[env] = tc.envVal
		f.mustExecute("task", "config", taskID, "--pr-draft", tc.prDraft)
		f.mustExecute("task", "run", taskID)
	}
	assert.Len(t, f.agent.launches, 3, "retries still launch with the captured selection")
	original, originalTask := f.loadFinalTask(taskID)
	require.Len(t, original.Work.Workflows, 1)
	assert.Equal(t, new(false), original.Work.Workflows[0].Config.PRDraft)
	assert.Equal(t, map[string]string{"review_scope": "incremental"}, original.Work.Workflows[0].Experiments)

	// Invalid explicit selection on task reset fails without modifying state or checkout.
	f.options.Environment[env] = "invalid"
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

	// Empty env var on task reset draws a fresh independent selection for the new workflow.
	f.options.Environment[env] = ""
	f.options.Dependencies.RandIntN = func(n int) int {
		drawSizes = append(drawSizes, n)
		return 0
	}
	f.run("y\n", "task", "reset", taskID)

	assert.Equal(t, []int{2, 2}, drawSizes)
	reset, _ := f.loadFinalTask(taskID)
	require.Len(t, reset.Work.Workflows, 2)
	assert.Equal(t, original.Work.Workflows[0], reset.Work.Workflows[0])
	assert.NotNil(t, reset.Work.Workflows[1].ResetRequestedAt)
	view := readWorkflowInspection(t, f.workflowFixture, taskID)
	assert.Equal(t, true, view["reset_pending"])
	assert.Equal(t, map[string]any{"review_scope": "full"}, view["experiments"])

	// Explicit valid env var on task start selects that variant without consulting RandIntN.
	overrideTaskID := f.createOpenTask("Explicit override task")
	f.options.Environment[env] = "incremental"
	f.options.Dependencies.RandIntN = failIfRandomized
	f.mustExecute("task", "start", overrideTaskID)
	assert.Equal(t, map[string]any{"review_scope": "incremental"}, readWorkflowInspection(t, f.workflowFixture, overrideTaskID)["experiments"])
	f.options.Environment[env] = "invalid"
	f.mustExecute("task", "config", overrideTaskID, "--repo-root")
	assert.Equal(t, map[string]any{"review_scope": "incremental"}, readWorkflowInspection(t, f.workflowFixture, overrideTaskID)["experiments"])

	// Another fresh workflow with unset env draws independently from RandIntN.
	freshTaskID := f.createOpenTask("Fresh random task")
	delete(f.options.Environment, env)
	f.options.Dependencies.RandIntN = func(n int) int {
		drawSizes = append(drawSizes, n)
		return 0
	}
	f.mustExecute("task", "start", freshTaskID)
	assert.Equal(t, []int{2, 2, 2}, drawSizes)
	assert.Equal(t, map[string]any{"review_scope": "full"}, readWorkflowInspection(t, f.workflowFixture, freshTaskID)["experiments"])
}
