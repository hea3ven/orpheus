//go:build integration

package cli_test

import (
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/pullrequest"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowGigRegistrationFailureDoesNotPersistSource(t *testing.T) {
	for _, source := range []string{"gig", "unknown"} {
		t.Run(source, func(t *testing.T) {
			repo := aGitRepository("alpha")
			legacy := aGitRepository("legacy")
			fixture := newCommandWorkflow(t).withRepoDiscovery(repo, legacy)
			fixture.mustExecute("repo", "add", "--task-source", "beads", legacy.path)
			before := fixture.loadFinalRegistry()
			initErr := errors.New("gig initialization failed")
			fixture.options.Dependencies.InitializeGig = func(string, string) error { return initErr }
			stdout, _, err := fixture.execute("repo", "add", repo.path, "--task-source", source)
			require.Error(t, err)
			if source == "gig" {
				assert.ErrorIs(t, err, initErr)
			} else {
				assert.ErrorContains(t, err, "unsupported task source")
			}
			assert.Empty(t, stdout)
			assert.Equal(t, before, fixture.loadFinalRegistry())
			assert.Equal(t, []string{legacy.path}, fixture.beadsInspections, "only the Beads registration uses local discovery")
		})
	}
}

func TestIntegrationWorkflowGigRegistrationToCompletionAndSyncInMixedWorkspace(t *testing.T) {
	const id = "alpha-implementation"
	f := newFinalizationFixture(t, id)
	f.backend.tasks[id] = anOpenTask(id)
	f.initialTasks[id] = f.backend.tasks[id].Clone()
	f.withRegisteredRepos()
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
		return f.mutations, nil
	}
	f.withCompletingAgent(aCompletion())

	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	f.run("", "repo", "add", "--task-source", "beads", legacyRepo.path)
	f.run("", "repo", "add", repo.path)
	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
	assert.Equal(t, []string{legacyRepo.path}, discovery.beadsInspections)
	stdout, _ := f.run("", "task", "list")
	assert.Contains(t, stdout, id)
	assert.Contains(t, stdout, "legacy-work")
	stdout, _ = f.run("", "__complete", "task", "run", "alpha-")
	assert.Contains(t, stdout, id)
	assert.NotContains(t, stdout, "legacy-work")
	stdout, _ = f.run("", "task", "run", id)
	assert.Contains(t, stdout, "Recorded completion for "+id)
	f.assertIsTaskInAgentContext(id)
	state, item := f.loadFinalTask(id)
	assertWaitingForManualReview(t, state)
	assert.Equal(t, taskmodel.StatusInProgress, item.Status)
	require.Len(t, state.Runs, 1)
	assert.Equal(t, taskstate.RunStatusSucceeded, state.Runs[0].Status)
	f.passedReview(id)
	f.run("", "task", "run", id)
	f.assertPublishedPR(id)
	f.pr.state = pullrequest.StateMerged
	stdout, _ = f.run("", "task", "sync", id)
	assert.Contains(t, stdout, "Backend task was closed")
	state, item = f.loadFinalTask(id)
	assert.Equal(t, taskmodel.StatusClosed, item.Status)
	assert.NotEmpty(t, state.Events)
	stdout, _ = f.run("", "task", "stats", id)
	assert.Contains(t, stdout, "implementation")
	assert.Contains(t, stdout, "succeeded")
}
