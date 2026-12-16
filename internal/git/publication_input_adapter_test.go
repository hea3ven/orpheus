//go:build integration

package git_test

import (
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractPublicationDiffReportsCommittedChangesWithoutEditingCheckout(t *testing.T) {
	repo := newGitRepo(t)
	dir := addTaskBranchWorktree(t, repo, "task")
	commands := gitmeta.Commands{}
	commitFile(t, dir, "feature.txt", "reviewed\n", "reviewed output")
	reviewed := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	runGit(t, dir, "commit", "--amend", "-m", "change commit identity")
	amended := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "feature.txt", "operator change\n", "operator output")
	changed := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	// Local config must not substitute an external diff for the committed patch.
	runGit(t, dir, "config", "diff.external", "nonexistent-diff-fixture")
	before := captureRepoRootCheckout(t, dir)

	patch, err := commands.PublicationDiff(t.Context(), dir, reviewed, changed)
	require.NoError(t, err)
	assert.Contains(t, patch, "diff --git a/feature.txt b/feature.txt")
	assert.Contains(t, patch, "-reviewed\n+operator change\n")
	patch, err = commands.PublicationDiff(t.Context(), dir, reviewed, amended)
	require.NoError(t, err)
	assert.Empty(t, patch, "an identity-only amendment has no tree diff")
	assert.Equal(t, before, captureRepoRootCheckout(t, dir))
}

func TestIntegrationAdapterContractCommitResolutionAndAncestryRequireNativeCommits(t *testing.T) {
	dir := newGitRepo(t)
	base := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	commitFile(t, dir, "feature.txt", "synchronized output\n", "synchronized output")
	source := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	tree := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD^{tree}"))
	runGit(t, dir, "commit", "--allow-empty", "-m", "destination advanced")
	ahead := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	before := captureRepoRootCheckout(t, dir)
	commands := gitmeta.Commands{}
	ctx := t.Context()

	commit, err := commands.RefCommit(ctx, dir, source)
	require.NoError(t, err)
	assert.Equal(t, source, commit)
	for _, invalid := range []string{tree, strings.Repeat("a", 40)} {
		_, err = commands.RefCommit(ctx, dir, invalid)
		require.Error(t, err)
	}
	for ancestor, want := range map[string]bool{base: true, ahead: false} {
		contains, err := commands.Contains(ctx, dir, source, ancestor)
		require.NoError(t, err)
		assert.Equal(t, want, contains, ancestor)
	}
	assert.Equal(t, before, captureRepoRootCheckout(t, dir))
}
