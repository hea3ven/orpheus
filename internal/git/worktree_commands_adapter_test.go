//go:build integration

package git_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractAddWorktreeUsesExistingBranchWithoutChangingOtherCheckouts(t *testing.T) {
	repo := newGitRepo(t)
	const branch = "feature/PROJ-7/Ship-the-thing"
	runGit(t, repo, "checkout", "-b", branch)
	commitFile(t, repo, "task.txt", "retained task output\n", "task work")
	tip := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "checkout", "main")
	before := captureRepoRootCheckout(t, repo)
	before["reflog"] = runGit(t, repo, "reflog", "HEAD")
	commands := gitmeta.NativeWorktreeCommands{}
	dir := filepath.Join(testutil.CanonicalTempDir(t), "new parent", "task checkout")

	require.NoError(t, commands.AddWorktree(t.Context(), repo, dir, branch))

	assertGitBranch(t, dir, branch)
	assert.Equal(t, tip, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
	assertFileContent(t, filepath.Join(dir, "task.txt"), "retained task output\n")
	after := captureRepoRootCheckout(t, repo)
	after["reflog"] = runGit(t, repo, "reflog", "HEAD")
	assert.Equal(t, before, after)

	// Git must refuse a second checkout of the branch, not force or detach it.
	other := filepath.Join(filepath.Dir(dir), "second checkout")
	err := commands.AddWorktree(t.Context(), repo, other, branch)
	require.ErrorContains(t, err, "already")
	assert.NoDirExists(t, other)
	assertGitBranch(t, dir, branch)
	assert.Equal(t, tip, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
	assertFileContent(t, filepath.Join(dir, "task.txt"), "retained task output\n")
}

func TestIntegrationAdapterContractWorktreeBranchCommandsCreateAndCheckoutAnExactTip(t *testing.T) {
	repo := newGitRepo(t)
	commands := gitmeta.NativeWorktreeCommands{}
	const branch = "feature/repo-root"
	commitFile(t, repo, "baseline.txt", "task baseline\n", "advance baseline")
	tip := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "update-ref", "refs/remotes/origin/trunk", tip)
	runGit(t, repo, "reset", "--hard", "HEAD^")
	previous := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))

	require.NoError(t, commands.CreateBranch(t.Context(), repo, branch, "refs/remotes/origin/trunk"))

	assertGitBranch(t, repo, "main")
	assert.Equal(t, previous, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
	assert.NoFileExists(t, filepath.Join(repo, "baseline.txt"))
	require.NoError(t, commands.CheckoutBranch(t.Context(), repo, branch))
	assertGitBranch(t, repo, branch)
	assert.Equal(t, tip, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
	assertFileContent(t, filepath.Join(repo, "baseline.txt"), "task baseline\n")
	assert.Equal(t, previous, strings.TrimSpace(runGit(t, repo, "rev-parse", "refs/heads/main")))
}

func TestIntegrationAdapterContractWorktreeCommandsObserveLinkedAndForeignCheckouts(t *testing.T) {
	repo := newGitRepo(t)
	linked := addTaskBranchWorktree(t, repo, "feature/linked")
	foreign := newGitRepo(t)
	commands := gitmeta.NativeWorktreeCommands{}

	for _, dir := range []string{repo, linked, foreign} {
		nested := filepath.Join(dir, "nested", "subdir")
		require.NoError(t, os.MkdirAll(nested, 0o755))
		root, err := commands.WorktreeRoot(t.Context(), nested)
		require.NoError(t, err)
		assert.Equal(t, dir, root)
		common, err := commands.CommonDir(t.Context(), nested)
		require.NoError(t, err)
		owner := repo
		if dir == foreign {
			owner = foreign
		}
		assert.Equal(t, filepath.Join(owner, ".git"), common)
	}
	_, err := commands.WorktreeRoot(t.Context(), testutil.CanonicalTempDir(t))
	assert.Error(t, err)

	before := captureRepoRootCheckout(t, linked)
	branch, err := commands.CurrentBranch(t.Context(), linked)
	require.NoError(t, err)
	assert.Equal(t, "feature/linked", branch)
	head, err := commands.HeadCommit(t.Context(), linked)
	require.NoError(t, err)
	assert.Equal(t, strings.TrimSpace(before["head"]), head)
	assert.Equal(t, before, captureRepoRootCheckout(t, linked))
	prepared, err := gitmeta.HasPreparedTaskCheckout(t.Context(), gitmeta.PreparedCheckoutProbe{
		RepoPath: repo, WorktreePath: linked, Branch: "feature/linked", BaselineRef: "refs/orpheus/baselines/missing/0",
	})
	require.NoError(t, err)
	assert.True(t, prepared, "linked worktree of this repository on the task branch detects prepared checkout")
	prepared, err = gitmeta.HasPreparedTaskCheckout(t.Context(), gitmeta.PreparedCheckoutProbe{
		RepoPath: repo, WorktreePath: linked, Branch: "feature/other", BaselineRef: "refs/orpheus/baselines/missing/0",
	})
	require.NoError(t, err)
	assert.False(t, prepared, "linked worktree on an unrelated branch is not a prepared checkout for this task")

	runGit(t, linked, "checkout", "--detach")
	_, err = commands.CurrentBranch(t.Context(), linked)
	assert.Error(t, err)

	probeDir := testutil.CanonicalTempDir(t)
	missingWorktree := filepath.Join(probeDir, "absent-worktree")
	ordinaryFile := filepath.Join(probeDir, "ordinary-file")
	require.NoError(t, os.WriteFile(ordinaryFile, []byte("not a worktree\n"), 0o644))
	emptyDir := filepath.Join(probeDir, "empty-dir")
	require.NoError(t, os.MkdirAll(emptyDir, 0o755))
	runGit(t, foreign, "checkout", "-b", "feature/linked")

	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "missing path", path: missingWorktree},
		{name: "ordinary file", path: ordinaryFile},
		{name: "empty directory", path: emptyDir},
		{name: "foreign repository on same branch", path: foreign},
		{name: "detached linked worktree", path: linked},
	} {
		prepared, err = gitmeta.HasPreparedTaskCheckout(t.Context(), gitmeta.PreparedCheckoutProbe{
			RepoPath: repo, WorktreePath: tc.path, Branch: "feature/linked", BaselineRef: "refs/orpheus/baselines/missing/0",
		})
		require.NoError(t, err, tc.name)
		assert.False(t, prepared, tc.name)
	}

	prepared, err = gitmeta.HasPreparedTaskCheckout(t.Context(), gitmeta.PreparedCheckoutProbe{
		RepoPath: repo, WorktreePath: missingWorktree, Branch: "main", BaselineRef: "refs/orpheus/baselines/missing/0",
	})
	require.NoError(t, err)
	assert.True(t, prepared, "matching repo-root branch detects prepared checkout")
	runGit(t, repo, "update-ref", "refs/orpheus/baselines/probe/0", strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
	prepared, err = gitmeta.HasPreparedTaskCheckout(t.Context(), gitmeta.PreparedCheckoutProbe{
		RepoPath: repo, WorktreePath: missingWorktree, Branch: "feature/other", BaselineRef: "refs/orpheus/baselines/probe/0",
	})
	require.NoError(t, err)
	assert.True(t, prepared, "retained baseline ref detects prepared checkout")
}

func TestIntegrationAdapterContractWorktreeFetchSeparatesMissingBranchFromUnavailableOrigin(t *testing.T) {
	repo := newGitRepoWithLocalOrigin(t)
	commands := gitmeta.NativeWorktreeCommands{}
	origin := strings.TrimSpace(runGit(t, repo, "remote", "get-url", "origin"))
	url, err := commands.RemoteURL(t.Context(), repo, "origin")
	require.NoError(t, err)
	assert.Equal(t, origin, url)

	const branch = "feature/remote"
	runGit(t, origin, "branch", branch, "main")
	present, err := commands.FetchTaskBranch(t.Context(), repo, branch)
	require.NoError(t, err)
	assert.True(t, present)
	want := runGit(t, origin, "rev-parse", "refs/heads/"+branch)
	assert.Equal(t, want, runGit(t, repo, "rev-parse", "refs/remotes/origin/"+branch))
	local, err := commands.LocalBranchExists(t.Context(), repo, branch)
	require.NoError(t, err)
	assert.False(t, local, "fetch does not create the task branch")
	present, err = commands.FetchTaskBranch(t.Context(), repo, "feature/missing")
	require.NoError(t, err)
	assert.False(t, present)

	pushRemoteCommit(t, repo, "default.txt", "advanced default\n")
	require.NoError(t, commands.FetchDefaultBranch(t.Context(), repo, "main"))
	assert.Equal(t, runGit(t, origin, "rev-parse", "refs/heads/main"), runGit(t, repo, "rev-parse", "refs/remotes/origin/main"))
	runGit(t, repo, "remote", "set-url", "origin", filepath.Join(repo, "unavailable.git"))
	_, err = commands.FetchTaskBranch(t.Context(), repo, branch)
	assert.Error(t, err, "transport failure is not a confirmed absence")
	runGit(t, repo, "remote", "remove", "origin")
	_, err = commands.RemoteURL(t.Context(), repo, "origin")
	assert.Error(t, err)
}
