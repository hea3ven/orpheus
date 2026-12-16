//go:build integration

package git_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractCleanMergePreflightDoesNotChangeCheckoutAndMergeStaysLocal(t *testing.T) {
	repoPath := newGitRepoWithLocalOrigin(t)
	worktreePath := addTaskBranchWorktree(t, repoPath, "orpheus/op-sync")
	commitFile(t, worktreePath, "task.txt", "task\n", "task work")
	runGit(t, worktreePath, "push", "--set-upstream", "origin", "orpheus/op-sync")
	before := runGit(t, worktreePath, "rev-parse", "HEAD")
	pushRemoteCommit(t, repoPath, "default.txt", "default\n")

	ctx, commands := t.Context(), gitmeta.Commands{}
	require.NoError(t, commands.FetchBranch(ctx, worktreePath, "main"))
	const ref = "refs/remotes/origin/main"
	beforeCheckout := captureRepoRootCheckout(t, worktreePath)
	require.NoError(t, commands.CheckMerge(ctx, worktreePath, ref))
	assert.Equal(t, beforeCheckout, captureRepoRootCheckout(t, worktreePath))
	assert.NoFileExists(t, filepath.Join(worktreePath, "default.txt"))

	merged, err := commands.Merge(ctx, worktreePath, "main", gitmeta.CheckoutIdentity{Ref: "refs/heads/orpheus/op-sync", Commit: strings.TrimSpace(before)})
	require.NoError(t, err)
	assertFileContent(t, filepath.Join(worktreePath, "default.txt"), "default\n")
	runGit(t, worktreePath, "merge-base", "--is-ancestor", "refs/remotes/origin/main", "HEAD")

	originPath := strings.TrimSpace(runGit(t, repoPath, "remote", "get-url", "origin"))
	originTaskHead := strings.TrimSpace(runGit(t, originPath, "rev-parse", "refs/heads/orpheus/op-sync"))
	localTaskHead := strings.TrimSpace(runGit(t, worktreePath, "rev-parse", "HEAD"))
	assert.Equal(t, strings.TrimSpace(before), originTaskHead)
	assert.NotEqual(t, originTaskHead, localTaskHead)
	assert.Equal(t, localTaskHead, merged)
	assert.Equal(t, strings.TrimSpace(before)+" "+strings.TrimSpace(runGit(t, worktreePath, "rev-parse", ref)), strings.TrimSpace(runGit(t, worktreePath, "show", "-s", "--format=%P", "HEAD")))
}

func TestIntegrationAdapterContractFastForwardOnlyBringsInRemoteTaskChanges(t *testing.T) {
	repoPath := newGitRepoWithLocalOrigin(t)
	const branch = "orpheus/op-remote-ahead"
	worktreePath := addTaskBranchWorktree(t, repoPath, branch)
	commitFile(t, worktreePath, "task.txt", "task\n", "task work")
	runGit(t, worktreePath, "push", "--set-upstream", "origin", branch)
	remoteTaskHead := pushRemoteBranchCommit(t, repoPath, branch, "remote-task.txt", "remote task\n", "remote task work")
	pushRemoteCommit(t, repoPath, "default.txt", "clean default change\n")

	ctx, commands := t.Context(), gitmeta.Commands{}
	present, err := commands.FetchTaskBranch(ctx, worktreePath, branch)
	require.NoError(t, err)
	require.True(t, present)
	require.NoError(t, commands.FastForwardFromOrigin(ctx, worktreePath, branch))
	localHead := strings.TrimSpace(runGit(t, worktreePath, "rev-parse", "HEAD"))
	if localHead != remoteTaskHead {
		t.Fatalf("local HEAD = %s, want fetched remote task head %s", localHead, remoteTaskHead)
	}
	if _, err := os.Stat(filepath.Join(worktreePath, "remote-task.txt")); err != nil {
		t.Fatalf("remote task change was not fast-forwarded: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktreePath, "default.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default branch change was merged into task branch, stat error = %v", err)
	}
}

func TestIntegrationAdapterContractTaskBranchConflictResolutionCommitsMergeWithCleanDefaultRename(t *testing.T) {
	repoPath := newGitRepoWithLocalOrigin(t)
	commitFile(t, repoPath, "old.txt", "base\n", "add old file")
	runGit(t, repoPath, "push", "origin", "main")

	branch := "orpheus/op-resolve-rename"
	worktreePath := addTaskBranchWorktree(t, repoPath, branch)
	commitFile(t, worktreePath, "conflict.txt", "task\n", "task conflict")
	runGit(t, worktreePath, "push", "--set-upstream", "origin", branch)
	pushRemoteRenameAndConflict(t, repoPath)

	files := mergeConflictingMain(t, worktreePath)
	require.Equal(t, []string{"conflict.txt"}, files)
	status := runGit(t, worktreePath, "status", "--porcelain=v1")
	if !strings.Contains(status, "R  old.txt -> new.txt") {
		t.Fatalf("status = %q, want clean default rename", status)
	}

	if err := os.WriteFile(filepath.Join(worktreePath, "conflict.txt"), []byte("resolved\n"), 0o644); err != nil {
		t.Fatalf("write resolved conflict: %v", err)
	}
	runGit(t, worktreePath, "add", "conflict.txt")
	_, remaining, err := (gitmeta.Commands{}).CommitResolution(t.Context(), worktreePath, branch, files)
	require.NoError(t, err)
	assert.Empty(t, remaining)
	assert.Equal(t, "resolved\n", runGit(t, worktreePath, "show", "HEAD:conflict.txt"))
	if _, err := os.Stat(filepath.Join(worktreePath, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old.txt stat error = %v, want file removed by rename", err)
	}
	newContent, err := os.ReadFile(filepath.Join(worktreePath, "new.txt"))
	if err != nil {
		t.Fatalf("read renamed file: %v", err)
	}
	if string(newContent) != "base\n" {
		t.Fatalf("new.txt = %q, want renamed default content", string(newContent))
	}
}

func mergeConflictingMain(t *testing.T, dir string) []string {
	t.Helper()
	ctx, commands := t.Context(), gitmeta.Commands{}
	require.NoError(t, commands.FetchBranch(ctx, dir, "main"))
	const ref = "refs/remotes/origin/main"
	before := captureRepoRootCheckout(t, dir)
	require.ErrorIs(t, commands.CheckMerge(ctx, dir, ref), gitmeta.ErrMergeConflict)
	require.Equal(t, before, captureRepoRootCheckout(t, dir))
	identity, err := commands.CheckoutIdentity(ctx, dir)
	require.NoError(t, err)
	_, err = commands.Merge(ctx, dir, "main", identity)
	require.ErrorIs(t, err, gitmeta.ErrMergeConflict)
	files, err := commands.UnmergedFiles(ctx, dir)
	require.NoError(t, err)
	return files
}

func newGitRepoWithLocalOrigin(t *testing.T) string {
	t.Helper()

	root := testutil.CanonicalTempDir(t)
	originPath := filepath.Join(root, "origin.git")
	if err := os.MkdirAll(originPath, 0o755); err != nil {
		t.Fatalf("create origin: %v", err)
	}
	runGit(t, originPath, "init", "--bare")
	runGit(t, originPath, "symbolic-ref", "HEAD", "refs/heads/main")

	repoPath := filepath.Join(root, "repo")
	if err := os.MkdirAll(repoPath, 0o755); err != nil {
		t.Fatalf("create repo: %v", err)
	}
	runGit(t, repoPath, "init")
	runGit(t, repoPath, "config", "user.name", "Orpheus Test")
	runGit(t, repoPath, "config", "user.email", "orpheus@example.com")
	runGit(t, repoPath, "checkout", "-b", "main")
	runGit(t, repoPath, "commit", "--allow-empty", "-m", "initial")
	runGit(t, repoPath, "remote", "add", "origin", originPath)
	runGit(t, repoPath, "push", "--set-upstream", "origin", "main")
	return repoPath
}

func addTaskBranchWorktree(t *testing.T, repoPath string, branch string) string {
	t.Helper()

	worktreePath := filepath.Join(testutil.CanonicalTempDir(t), "task-worktree")
	runGit(t, repoPath, "branch", branch, "main")
	runGit(t, repoPath, "worktree", "add", worktreePath, branch)
	return worktreePath
}

func commitFile(t *testing.T, dir string, name string, content string, message string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	runGit(t, dir, "add", name)
	runGit(t, dir,
		"-c", "user.name=Orpheus Test",
		"-c", "user.email=orpheus@example.com",
		"commit", "-m", message,
	)
}

func pushRemoteCommit(t *testing.T, repoPath string, name string, content string) {
	t.Helper()

	pushRemoteBranchCommit(t, repoPath, "main", name, content, "remote commit")
}

func pushRemoteRenameAndConflict(t *testing.T, repoPath string) {
	t.Helper()

	originPath := strings.TrimSpace(runGit(t, repoPath, "remote", "get-url", "origin"))
	cloneParent := testutil.CanonicalTempDir(t)
	clonePath := filepath.Join(cloneParent, "origin-work")
	runGit(t, cloneParent, "clone", originPath, clonePath)
	runGit(t, clonePath, "checkout", "main")
	runGit(t, clonePath, "mv", "old.txt", "new.txt")
	if err := os.WriteFile(filepath.Join(clonePath, "conflict.txt"), []byte("default\n"), 0o644); err != nil {
		t.Fatalf("write remote conflict file: %v", err)
	}
	runGit(t, clonePath, "add", "conflict.txt")
	runGit(t, clonePath,
		"-c", "user.name=Orpheus Test",
		"-c", "user.email=orpheus@example.com",
		"commit", "-m", "rename file and add conflict",
	)
	runGit(t, clonePath, "push", "origin", "main")
}

func pushRemoteBranchCommit(
	t *testing.T,
	repoPath string,
	branch string,
	name string,
	content string,
	message string,
) string {
	t.Helper()

	originPath := strings.TrimSpace(runGit(t, repoPath, "remote", "get-url", "origin"))
	cloneParent := testutil.CanonicalTempDir(t)
	clonePath := filepath.Join(cloneParent, "origin-work")
	runGit(t, cloneParent, "clone", originPath, clonePath)
	runGit(t, clonePath, "checkout", branch)
	if err := os.WriteFile(filepath.Join(clonePath, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write remote commit file: %v", err)
	}
	runGit(t, clonePath, "add", name)
	runGit(t, clonePath,
		"-c", "user.name=Orpheus Test",
		"-c", "user.email=orpheus@example.com",
		"commit", "-m", message,
	)
	runGit(t, clonePath, "push", "origin", branch)
	return strings.TrimSpace(runGit(t, clonePath, "rev-parse", "HEAD"))
}

func assertGitBranch(t *testing.T, worktreePath string, expected string) {
	t.Helper()

	branch := strings.TrimSpace(runGit(t, worktreePath, "symbolic-ref", "--quiet", "--short", "HEAD"))
	if branch != expected {
		t.Fatalf("branch at %q = %q, want %q", worktreePath, branch, expected)
	}
	root := strings.TrimSpace(runGit(t, worktreePath, "rev-parse", "--show-toplevel"))
	if root != worktreePath {
		t.Fatalf("worktree root = %q, want %q", root, worktreePath)
	}
}
