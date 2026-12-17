//go:build integration

package git_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractConflictCommandsPreserveMergeContentsAndSeparatePush(t *testing.T) {
	repo := newGitRepoWithLocalOrigin(t)
	commitFile(t, repo, "removed.txt", "base\n", "add file before branching")
	branch := "orpheus/recovery"
	worktree := addTaskBranchWorktree(t, repo, branch)
	runGit(t, worktree, "rm", "removed.txt")
	runGit(t, worktree, "commit", "-m", "remove file on task branch")
	commitFile(t, worktree, "conflict.txt", "task\n", "task conflict")
	runGit(t, worktree, "push", "--set-upstream", "origin", branch)
	commitFile(t, repo, "conflict.txt", "default\n", "default conflict")
	commitFile(t, repo, "removed.txt", "modified\n", "modify file on default branch")
	commitFile(t, repo, "clean.txt", "clean default addition\n", "add unrelated default content")
	runGit(t, repo, "push", "origin", "main")
	ctx, commands := t.Context(), gitmeta.Commands{}
	local := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))
	source := strings.TrimSpace(runGit(t, repo, "rev-parse", "main"))
	files := mergeConflictingMain(t, worktree)
	require.Equal(t, []string{"conflict.txt", "removed.txt"}, files)
	assert.True(t, commands.MergeActive(ctx, worktree))
	mergeHead, err := commands.ResolveRef(ctx, worktree, "MERGE_HEAD")
	require.NoError(t, err)
	assert.Equal(t, source, mergeHead)
	runGit(t, worktree, "rm", "removed.txt")
	conflictPath := filepath.Join(worktree, "conflict.txt")
	require.NoError(t, os.WriteFile(conflictPath, []byte("staged resolution\n"), 0o644))
	runGit(t, worktree, "add", "conflict.txt")
	require.NoError(t, os.WriteFile(conflictPath, []byte("resolved\n"), 0o644))

	head, remaining, err := commands.CommitResolution(ctx, worktree, branch, files)
	require.NoError(t, err)
	require.Empty(t, remaining)
	assert.False(t, commands.MergeActive(ctx, worktree))
	committed := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))
	assert.Equal(t, committed, head)
	assert.Equal(t, local+" "+source, strings.TrimSpace(runGit(t, worktree, "show", "-s", "--format=%P", "HEAD")))
	assert.Empty(t, runGit(t, worktree, "ls-tree", committed, "--", "removed.txt"), "merge commit must preserve the deletion")
	assert.Equal(t, "resolved\n", runGit(t, worktree, "show", committed+":conflict.txt"))
	assert.Equal(t, "clean default addition\n", runGit(t, worktree, "show", committed+":clean.txt"))
	remote, err := commands.RemoteHead(ctx, worktree, branch)
	require.NoError(t, err)
	assert.Equal(t, local, remote)
	for range 2 {
		require.NoError(t, commands.PushTaskBranch(ctx, worktree, branch))
		remote, err = commands.RemoteHead(ctx, worktree, branch)
		require.NoError(t, err)
		assert.Equal(t, committed, remote)
	}
	assert.Empty(t, runGit(t, worktree, "status", "--porcelain"))
}

func TestIntegrationAdapterContractAbortMergeRestoresIndexAndLeavesRemoteAlone(t *testing.T) {
	repo := newGitRepoWithLocalOrigin(t)
	const branch = "task"
	worktree := addTaskBranchWorktree(t, repo, branch)
	commitFile(t, worktree, "conflict.txt", "task\n", "task conflict")
	runGit(t, worktree, "push", "origin", branch)
	pushRemoteCommit(t, repo, "conflict.txt", "other\n")
	before := runGit(t, worktree, "rev-parse", "HEAD")
	mergeConflictingMain(t, worktree)
	commands := gitmeta.Commands{}
	require.NoError(t, commands.AbortMerge(t.Context(), worktree))
	assert.False(t, commands.MergeActive(t.Context(), worktree))
	assertFileContent(t, filepath.Join(worktree, "conflict.txt"), "task\n")
	assert.Equal(t, before, runGit(t, worktree, "rev-parse", "HEAD"))
	assert.Empty(t, runGit(t, worktree, "status", "--porcelain"))
	assertGitBranch(t, worktree, branch)
	remote, err := commands.RemoteHead(t.Context(), worktree, branch)
	require.NoError(t, err)
	assert.Equal(t, strings.TrimSpace(before), remote)
}
