//go:build integration

package cli_test

import (
	"fmt"
	"testing"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowRepoRegistrationSelectsStatusBackendAndMaintenanceOwnership(t *testing.T) {
	for _, mode := range []string{"local", "managed"} {
		t.Run(mode, func(t *testing.T) {
			repo := aGitRepository("alpha")
			fixture := newCommandWorkflow(t).withRepoDiscovery(repo)
			wantDir := repo.path
			if mode == "local" {
				fixture.withLocalBeads(repo, "alpha")
			} else {
				wantDir = fixture.dataRoot + "/repos/alpha/beads"
			}
			item := anOpenTask("alpha-visible")
			backend := newMemoryTaskBackend([]taskmodel.Task{item})
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				if source.Kind != "beads" || source.Repository.ID != "alpha" || source.Repository.Path != repo.path ||
					source.BackendDir != wantDir || source.MaintenanceOwned != (mode == "managed") {
					return nil, fmt.Errorf("no fixture backend for %+v", source)
				}
				return backend, nil
			}

			_, addStderr, err := fixture.execute("repo", "add", "--task-source", "beads", repo.path)
			require.NoError(t, err, "stderr: %s", addStderr)
			stdout, stderr, err := fixture.execute("status", "--no-truncate")

			require.NoError(t, err)
			assert.Empty(t, stderr)
			assert.Contains(t, stdout, item.ID)
			assert.Contains(t, stdout, item.Title)
		})
	}
}
