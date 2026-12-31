//go:build workflow

package cli_test

import (
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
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

func TestIntegrationWorkflowPartialTerminalOverridePreservesOverrideAndDefaults(t *testing.T) {
	paths, err := state.NewMemoryPaths("/fixture/config", "/fixture/data")
	require.NoError(t, err)

	opts := cli.CommandOptions{
		Paths:       &paths,
		Environment: map[string]string{"PATH": "/nonexistent"},
		Dependencies: cli.Dependencies{
			RepositoryRegistrationGit: virtualGitRepositories{{
				root:             "/fixture/repos/alpha",
				currentBranch:    "main",
				remotes:          []gitmeta.Remote{{Name: "origin", URL: "git@example.com:org/alpha.git"}},
				originHEADBranch: "main",
			}},
			InitializeGig: func(string, string) error { return nil },
			Terminal: cli.TerminalCapabilities{
				OutputWidth: func(io.Writer) (int, bool) { return 36, true },
			},
		},
	}

	// repo add uses resolved default InputIsTerminal directly on non-file stdin.
	stdout, stderr, err := executeRootCommand(cli.NewRootCommandWithOptions(opts), "repo", "add", "/fixture/repos/alpha")
	require.NoError(t, err, "stderr: %s", stderr)
	assert.Contains(t, stdout, "Added repo alpha")

	// repo config get preserves the explicit OutputWidth override for wrapping.
	stdout, stderr, err = executeRootCommand(cli.NewRootCommandWithOptions(opts), "repo", "config", "get", "alpha", "summary-guidance")
	require.NoError(t, err, "stderr: %s", stderr)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	normalized := strings.Join(strings.Fields(stdout), " ")
	assert.Contains(t, normalized, "summary-guidance")
	assert.Contains(t, normalized, "Description: Instructs agents how to write the commit subject. Custom instructions replace the built-in style guidance.")
	assert.Greater(t, len(lines), 1, "description wider than 36 columns should wrap across multiple lines")
	for _, line := range lines {
		assert.LessOrEqual(t, len(line), 36, "line should wrap to overridden width: %q", line)
	}
}

func seedRegisteredRepo(t *testing.T, paths state.Paths, repoID string) {
	t.Helper()
	require.NoError(t, registry.NewStore(paths).Save(registry.Registry{Repos: []registry.Repo{{
		ID: repoID, Name: repoID, Path: "/fixture/repos/" + repoID, DefaultBranch: "main",
		BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "op",
	}}}))
}
