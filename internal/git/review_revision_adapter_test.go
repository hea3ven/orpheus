//go:build integration

package git_test

import (
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractRevisionCommandsDescribeNativeCommitHistory(t *testing.T) {
	ctx := t.Context()
	dir := newGitRepo(t)
	commands := git.NativeRevisionCommands{}
	base := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "feature.txt", "implemented\n", "Original implementation")
	original := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))

	runGit(t, dir, "commit", "--amend", "-m", "Operator rewrote the handoff")
	amended := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	amendedShort := strings.TrimSpace(runGit(t, dir, "rev-parse", "--short", "HEAD"))
	ancestor, err := commands.MergeBase(ctx, dir, original, amended)
	require.NoError(t, err)
	assert.Equal(t, base, ancestor)
	originalTree, err := commands.CommitTree(ctx, dir, original)
	require.NoError(t, err)
	amendedTree, err := commands.CommitTree(ctx, dir, amended)
	require.NoError(t, err)
	assert.Equal(t, originalTree, amendedTree, "a changed commit need not change the tree")
	summaries, err := commands.CommitSummaries(ctx, dir, original, amended)
	require.NoError(t, err)
	assert.Equal(t, []string{amendedShort + " Operator rewrote the handoff"}, summaries)

	runGit(t, dir, "commit", "--allow-empty", "-m", "Second operator change")
	second := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	secondShort := strings.TrimSpace(runGit(t, dir, "rev-parse", "--short", "HEAD"))
	before := captureRepoRootCheckout(t, dir)
	ancestor, err = commands.MergeBase(ctx, dir, amended, second)
	require.NoError(t, err)
	assert.Equal(t, amended, ancestor)
	summaries, err = commands.CommitSummaries(ctx, dir, base, second)
	require.NoError(t, err)
	assert.Equal(t, []string{secondShort + " Second operator change", amendedShort + " Operator rewrote the handoff"}, summaries)
	summaries, err = commands.CommitSummaries(ctx, dir, second, base)
	require.NoError(t, err)
	assert.Empty(t, summaries)
	assert.Equal(t, before, captureRepoRootCheckout(t, dir))
}
