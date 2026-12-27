//go:build adapter

package cli_test

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/registry"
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
	require.NoError(t, registry.NewStore(paths).Save(registry.Registry{Repos: []registry.Repo{{
		ID: "alpha", Name: "alpha", Path: "/fixture/repos/alpha", DefaultBranch: "main",
		BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "op",
	}}}))
	command := cli.NewRootCommandWithOptions(cli.CommandOptions{Environment: environment})
	environment["XDG_CONFIG_HOME"] = "invalid-relative-root"
	environment["XDG_DATA_HOME"] = "invalid-relative-root"

	var stdout, stderr bytes.Buffer
	command.SetIn(bytes.NewReader(nil))
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"repo", "list"})
	err = command.Execute()

	require.NoError(t, err, "stderr: %s", stderr.String())
	assert.Contains(t, stdout.String(), "alpha")
}
