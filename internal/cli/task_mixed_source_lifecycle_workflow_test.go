//go:build integration

package cli_test

import (
	"io"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/pullrequest"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowGigRegistrationToCompletionAndSyncInMixedWorkspace(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	f.backend = newMemoryTaskBackend(nil)
	f.backend.prefix = "alpha"
	repo := aGitRepository("alpha")
	repo.path = taskWorkflowRepoRoot
	legacyRepo := aGitRepository("legacy")
	discovery := f.withRepoDiscovery(repo, legacyRepo)
	discovery.withLocalBeads(repo, "ignored")
	discovery.withLocalBeads(legacyRepo, "legacy")
	initialized := false
	f.options.Dependencies.InitializeGig = func(dir, prefix string) error {
		assert.Equal(t, f.dataRoot+"/repos/alpha/gig", dir)
		assert.Equal(t, "alpha", prefix)
		initialized = true
		return nil
	}
	legacy := newMemoryTaskBackend([]taskmodel.Task{anOpenTask("legacy-work")})
	f.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		if source.Repository.ID == "legacy" {
			assert.Equal(t, "beads", source.Kind)
			return legacy, nil
		}
		assert.True(t, initialized)
		assert.Equal(t, "gig", source.Kind)
		assert.Equal(t, "alpha", source.Repository.TaskIDPrefix)
		assert.True(t, source.MaintenanceOwned)
		assert.Equal(t, filepath.Join(f.dataRoot, "repos", "alpha", "gig"), source.BackendDir)
		return f.backend, nil
	}

	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	f.run("", "repo", "add", "--task-source", "beads", legacyRepo.path)
	f.run("", "repo", "add", repo.path)
	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
	assert.Equal(t, []string{legacyRepo.path}, discovery.beadsInspections)
	id := f.createOpenTask("Implement in Gig")
	checkoutRepo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	f.implementerEditsAndHandsOff(checkoutRepo, func(w *memoryWorktree) { w.write("filters.conf", "alpha\n") })
	pr := f.withPRDelivery(checkoutRepo)
	f.withWorktreeCleanup(checkoutRepo)
	stdout, _ := f.run("", "task", "list")
	assert.Contains(t, stdout, id)
	assert.Contains(t, stdout, "legacy-work")
	stdout, _ = f.run("", "__complete", "task", "run", "alpha-")
	assert.Contains(t, stdout, id)
	assert.NotContains(t, stdout, "legacy-work")
	stdout, _ = f.run("", "task", "run", id)
	assert.Contains(t, stdout, "Recorded completion for "+id)
	require.Len(t, f.agent.contexts, 1)
	assert.Contains(t, f.agent.contexts[0], "- **Task:** `"+id+"` | Implement in Gig")
	state, item := f.loadFinalTask(id)
	assertWaitingForManualReview(t, state)
	assert.Equal(t, taskmodel.StatusInProgress, item.Status)
	require.Len(t, state.Runs, 1)
	assert.Equal(t, taskstate.RunStatusSucceeded, state.Runs[0].Status)
	f.run("a\n", "task", "run", id)
	f.run("p\n", "task", "run", id)
	_, published := f.loadFinalTask(id)
	assert.Equal(t, fixturePRURL, published.OrpheusMetadata().PRURL)
	pr.state = pullrequest.StateMerged
	stdout, _ = f.run("", "task", "sync", id)
	assert.Contains(t, stdout, "Backend task was closed")
	state, item = f.loadFinalTask(id)
	assert.Equal(t, taskmodel.StatusClosed, item.Status)
	assert.NotEmpty(t, state.Events)
	stdout, _ = f.run("", "task", "stats", id)
	assert.Contains(t, stdout, "implementation")
	assert.Contains(t, stdout, "succeeded")
}
