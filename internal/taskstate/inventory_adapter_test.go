//go:build integration

package taskstate_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractTaskIDsListsOnlyDirectValidYAMLNamesInRepository(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	data := filepath.Join(root, "data")
	paths, err := state.NewPaths(filepath.Join(root, "config"), data)
	require.NoError(t, err)
	store := taskstate.NewStore(paths)
	for _, rel := range []string{
		"alpha/tasks/op-z.yaml", "alpha/tasks/op-a.yaml", "alpha/tasks/notes.txt",
		"alpha/tasks/.yaml", "alpha/tasks/...yaml", "alpha/tasks/nested.yaml/child.yaml", "beta/tasks/op-other.yaml",
	} {
		path := filepath.Join(data, "repos", rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("not: [valid YAML"), 0o600))
	}

	ids, err := store.TaskIDs("alpha")

	require.NoError(t, err)
	assert.Equal(t, []string{"op-a", "op-z"}, ids)
	missing, err := store.TaskIDs("missing")
	require.NoError(t, err)
	assert.Empty(t, missing)
	_, err = store.TaskIDs("../escape")
	require.Error(t, err)
}
