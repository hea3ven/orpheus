//go:build integration

package state_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractYAMLWritesRespectPermissionsAndPreserveObstructions(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	data := filepath.Join(root, "data")
	paths, err := state.NewPaths(filepath.Join(root, "config"), data)
	require.NoError(t, err)
	const rel = "nested/task.yaml"
	path := filepath.Join(data, rel)
	require.NoError(t, paths.WriteDataYAML(rel, "original"))
	file, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), file.Mode().Perm())
	dir, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dir.Mode().Perm()&0o700)
	assert.Zero(t, dir.Mode().Perm()&^os.FileMode(0o755))

	err = paths.WriteDataYAML(rel+"/child", "cannot create")
	require.ErrorContains(t, err, "create parent directory")
	assert.ErrorContains(t, err, rel)

	// A non-empty directory cannot be replaced by an atomic file rename.
	err = paths.WriteDataYAML("nested", "replacement")
	require.ErrorContains(t, err, "write data YAML")
	var content string
	require.NoError(t, paths.ReadDataYAML(rel, &content))
	assert.Equal(t, "original", content)
	entries, err := os.ReadDir(data)
	require.NoError(t, err)
	require.Len(t, entries, 1, "failed replacement leaves no temporary files")
	assert.Equal(t, "nested", entries[0].Name())
}
