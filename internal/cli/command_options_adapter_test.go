//go:build integration

package cli_test

import (
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractRootCommandCopiesExplicitEnvironmentForPathResolution(t *testing.T) {
	t.Parallel()
	root := testutil.CanonicalTempDir(t)
	environment := map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(root, "config"),
		"XDG_DATA_HOME":   filepath.Join(root, "data"),
	}
	paths, err := state.Resolve(state.ResolveOptions{Env: environment})
	require.NoError(t, err)
	seedRegisteredRepo(t, paths, "alpha")
	command := cli.NewRootCommandWithOptions(cli.CommandOptions{Environment: environment})
	environment["XDG_CONFIG_HOME"] = "invalid-relative-root"
	environment["XDG_DATA_HOME"] = "invalid-relative-root"

	stdout, stderr, err := executeRootCommand(command, "repo", "list")

	require.NoError(t, err, "stderr: %s", stderr)
	assert.Contains(t, stdout, "alpha")
}
