//go:build adapter

package git_test

import (
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
