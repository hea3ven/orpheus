//go:build integration

package git_test

import (
	"context"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractFastForwardAndPushOnlyUpdateNamedDestination(t *testing.T) {
	ctx := context.Background()
	repo := newGitRepoWithLocalOrigin(t)
	runGit(t, repo, "checkout", "-b", "release/next")
	commitFile(t, repo, "release.txt", "release\n", "Release work")
	runGit(t, repo, "push", "origin", "release/next")
	destination := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	main := strings.TrimSpace(runGit(t, repo, "rev-parse", "main"))
	runGit(t, repo, "checkout", "-b", "task")
	commitFile(t, repo, "reviewed.txt", "reviewed\n", "Reviewed work")
	commands := gitmeta.Commands{}
	source := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	const branch = "release/next"
	fetched, err := commands.FetchDestination(ctx, repo, branch)
	require.NoError(t, err)
	assert.Equal(t, destination, fetched)
	require.NoError(t, commands.CheckoutTrackingBranch(ctx, repo, branch))
	require.NoError(t, commands.FastForward(ctx, repo, branch, source))
	assertGitBranch(t, repo, branch)
	assert.Equal(t, source, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
	remote, observeErr := commands.ObserveRemoteBranch(ctx, repo, branch)
	require.NoError(t, observeErr)
	assert.Equal(t, destination, remote)
	pushed, err := commands.PushExactCommit(ctx, repo, branch, source)
	require.NoError(t, err)
	assert.Equal(t, source, pushed)
	assert.Empty(t, runGit(t, repo, "ls-remote", "--heads", "origin", "refs/heads/task"))
	assert.Equal(t, source, strings.Fields(runGit(t, repo, "ls-remote", "origin", "refs/heads/release/next"))[0])
	assert.Equal(t, main, strings.Fields(runGit(t, repo, "ls-remote", "origin", "refs/heads/main"))[0])
	_, observeErr = commands.ObserveRemoteBranch(ctx, repo, "release/missing")
	require.ErrorContains(t, observeErr, "does not exist on origin")
	_, observeErr = commands.ObserveRemoteBranch(ctx, repo, "-unsafe")
	require.ErrorContains(t, observeErr, "safe Git branch name")
}
