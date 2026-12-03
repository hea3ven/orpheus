package workflow

import (
	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/state"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/require"
)

func newDispatchTestPaths(t *testing.T) state.Paths {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config", state.AppName), filepath.Join(root, "data", state.AppName))
	require.NoError(t, err)
	require.NoError(t, testutil.WriteConfigYAML(paths, agent.ConfigFile, map[string]any{"agents": map[string]any{"defaults": map[string]any{"implementer": "implementer"}, "profiles": map[string]any{"implementer": map[string]any{"command": "fixture-agent"}}}}))
	return paths
}
