//go:build integration

package git_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractWorktreesPreservePathsLocksAndMissingRegistrations(t *testing.T) {
	repo := newGitRepo(t)
	root := testutil.CanonicalTempDir(t)
	locked, stale := filepath.Join(root, " padded "), filepath.Join(root, "missing")
	runGit(t, repo, "worktree", "add", "-b", "custom/locked", locked, "main")
	runGit(t, repo, "worktree", "lock", "--reason", "operator repair", locked)
	runGit(t, repo, "worktree", "add", "-b", "custom/stale", stale, "main")
	require.NoError(t, os.RemoveAll(stale))
	head := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	commands := gitmeta.Commands{}
	trees, err := commands.Worktrees(t.Context(), repo)
	require.NoError(t, err)
	assert.ElementsMatch(t, []gitmeta.Worktree{
		{Path: repo, Head: head, Branch: "main"},
		{Path: locked, Head: head, Branch: "custom/locked", Locked: true, LockReason: "operator repair"},
		{Path: stale, Head: head, Branch: "custom/stale"},
	}, trees)

	common := filepath.Join(repo, ".git")
	require.ErrorContains(t, commands.RemoveOwnedWorktreeRegistration(t.Context(), common, locked), "locked")
	for _, partial := range []bool{false, true} {
		dir := addTaskBranchWorktree(t, repo, fmt.Sprintf("partial-%t", partial))
		if partial {
			require.NoError(t, os.Remove(filepath.Join(dir, ".git")))
		} else {
			require.NoError(t, os.RemoveAll(dir))
		}
		require.NoError(t, commands.RemoveOwnedWorktreeRegistration(t.Context(), common, dir))
		if partial {
			assert.DirExists(t, dir, "removing administration does not remove files")
		}
		after, err := commands.Worktrees(t.Context(), repo)
		require.NoError(t, err)
		assert.ElementsMatch(t, trees, after, "unrelated live and stale registrations must survive")
	}
}
