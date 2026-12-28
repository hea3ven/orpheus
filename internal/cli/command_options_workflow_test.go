//go:build workflow

package cli_test

import (
	"sync"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowConcurrentInvocationsKeepTheirSelectedRepositories(t *testing.T) {
	first, err := state.NewMemoryPaths("/fixture/config", "/fixture/data")
	require.NoError(t, err)
	second, err := state.NewMemoryPaths("/fixture/other-config", "/fixture/other-data")
	require.NoError(t, err)
	seedRegisteredRepo(t, first, "alpha")
	seedRegisteredRepo(t, second, "beta")
	opts := cli.CommandOptions{Paths: &first, Environment: map[string]string{}}
	alpha := cli.NewRootCommandWithOptions(opts)
	first = second // constructing beta must not retarget alpha
	beta := cli.NewRootCommandWithOptions(opts)

	var concurrent sync.WaitGroup
	for _, tc := range []struct {
		cmd            *cobra.Command
		want, excluded string
	}{{alpha, "alpha", "beta"}, {beta, "beta", "alpha"}} {
		concurrent.Go(func() {
			stdout, stderr, err := executeRootCommand(tc.cmd, "repo", "list")
			assert.NoError(t, err, "stderr: %s", stderr)
			assert.Contains(t, stdout, tc.want)
			assert.NotContains(t, stdout, tc.excluded)
		})
	}
	concurrent.Wait()
}

func TestIntegrationWorkflowRootCommandUsesProcessEnvironmentOnlyWhenNotSupplied(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "invalid-process-root")
	t.Setenv("ORPHEUS_REPO_ID", "leaked-process-repo")

	_, _, defaultErr := executeRootCommand(cli.NewRootCommand(), "repo", "list")
	_, _, emptyEnvErr := executeRootCommand(cli.NewRootCommandWithOptions(cli.CommandOptions{
		Environment: map[string]string{},
	}), "repo", "list")

	paths, err := state.NewMemoryPaths("/fixture/config", "/fixture/data")
	require.NoError(t, err)
	_, _, isolatedAgentErr := executeRootCommand(cli.NewRootCommandWithOptions(cli.CommandOptions{
		Paths:       &paths,
		Environment: map[string]string{},
	}), "agent", "context")

	assert.ErrorContains(t, defaultErr, "XDG_CONFIG_HOME must be an absolute path")
	assert.ErrorContains(t, emptyEnvErr, "home directory is required")
	assert.ErrorContains(t, isolatedAgentErr, "ORPHEUS_REPO_ID")
	assert.NotContains(t, isolatedAgentErr.Error(), "leaked-process-repo")
}

func seedRegisteredRepo(t *testing.T, paths state.Paths, repoID string) {
	t.Helper()
	require.NoError(t, registry.NewStore(paths).Save(registry.Registry{Repos: []registry.Repo{{
		ID: repoID, Name: repoID, Path: "/fixture/repos/" + repoID, DefaultBranch: "main",
		BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "op",
	}}}))
}
