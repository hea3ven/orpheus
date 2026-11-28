//go:build integration

package git_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	orpheusgit "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/testutil"
)

func TestIntegrationAdapterContractBeginTaskBranchConflictResolutionMergesCleanDefaultChangesWithoutPushing(t *testing.T) {
	repoPath := newGitRepoWithLocalOrigin(t)
	worktreePath := addTaskBranchWorktree(t, repoPath, "orpheus/op-sync")
	commitFile(t, worktreePath, "task.txt", "task\n", "task work")
	runGit(t, worktreePath, "push", "--set-upstream", "origin", "orpheus/op-sync")
	before := runGit(t, worktreePath, "rev-parse", "HEAD")
	pushRemoteCommit(t, repoPath, "default.txt", "default\n")

	result, err := orpheusgit.BeginTaskBranchConflictResolution(context.Background(), orpheusgit.TaskBranchSyncOptions{
		RepoPath:      repoPath,
		DefaultBranch: "main",
		Branch:        "orpheus/op-sync",
		Worktree:      worktreePath,
		UpdatePolicy:  orpheusgit.TaskBranchUpdateAlways,
	})
	if err != nil {
		t.Fatalf("sync task branch: %v", err)
	}
	if result.Status != orpheusgit.TaskBranchSyncUpdated ||
		result.Branch != "orpheus/op-sync" ||
		result.DefaultBranch != "main" ||
		result.PreviousHead == "" ||
		result.Head == "" ||
		result.Head == result.PreviousHead {
		t.Fatalf("result = %#v, want updated branch with old/new heads", result)
	}
	if _, err := os.Stat(filepath.Join(worktreePath, "default.txt")); err != nil {
		t.Fatalf("default branch change was not merged into task branch: %v", err)
	}
	runGit(t, worktreePath, "merge-base", "--is-ancestor", "refs/remotes/origin/main", "HEAD")

	originPath := strings.TrimSpace(runGit(t, repoPath, "remote", "get-url", "origin"))
	originTaskHead := strings.TrimSpace(runGit(t, originPath, "rev-parse", "refs/heads/orpheus/op-sync"))
	localTaskHead := strings.TrimSpace(runGit(t, worktreePath, "rev-parse", "HEAD"))
	if originTaskHead != strings.TrimSpace(before) || localTaskHead != result.Head {
		t.Fatalf("local = %s, origin = %s; begin must leave the new merge %s local-only", localTaskHead, originTaskHead, result.Head)
	}
}

func TestIntegrationAdapterContractBeginTaskBranchConflictResolutionConflictOnlyLeavesCleanBranchUnchanged(t *testing.T) {
	repoPath := newGitRepoWithLocalOrigin(t)
	const branch = "orpheus/op-clean-batch"
	worktreePath := addTaskBranchWorktree(t, repoPath, branch)
	commitFile(t, worktreePath, "task.txt", "task\n", "task work")
	runGit(t, worktreePath, "push", "--set-upstream", "origin", branch)
	originPath := strings.TrimSpace(runGit(t, repoPath, "remote", "get-url", "origin"))
	originTaskHeadBefore := strings.TrimSpace(runGit(t, originPath, "rev-parse", "refs/heads/"+branch))

	commitFile(t, worktreePath, "local.txt", "local only\n", "local task work")
	localHeadBefore := strings.TrimSpace(runGit(t, worktreePath, "rev-parse", "HEAD"))
	pushRemoteCommit(t, repoPath, "default.txt", "clean default change\n")

	result, err := orpheusgit.BeginTaskBranchConflictResolution(context.Background(), orpheusgit.TaskBranchSyncOptions{
		RepoPath:      repoPath,
		DefaultBranch: "main",
		Branch:        branch,
		Worktree:      worktreePath,
		UpdatePolicy:  orpheusgit.TaskBranchUpdateConflictsOnly,
	})
	if err != nil {
		t.Fatalf("sync task branch: %v", err)
	}
	if result.Status != orpheusgit.TaskBranchSyncConflictFree || result.Head != localHeadBefore {
		t.Fatalf("result = %#v, want conflict-free branch at unchanged local head %s", result, localHeadBefore)
	}
	localHeadAfter := strings.TrimSpace(runGit(t, worktreePath, "rev-parse", "HEAD"))
	if localHeadAfter != localHeadBefore {
		t.Fatalf("local HEAD = %s, want unchanged %s", localHeadAfter, localHeadBefore)
	}
	originTaskHeadAfter := strings.TrimSpace(runGit(t, originPath, "rev-parse", "refs/heads/"+branch))
	if originTaskHeadAfter != originTaskHeadBefore {
		t.Fatalf("origin task branch = %s, want unchanged %s", originTaskHeadAfter, originTaskHeadBefore)
	}
	if _, err := os.Stat(filepath.Join(worktreePath, "default.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default branch change was merged into task branch, stat error = %v", err)
	}
}

func TestIntegrationAdapterContractBeginTaskBranchConflictResolutionConflictOnlyRetainsRemoteFastForward(t *testing.T) {
	repoPath := newGitRepoWithLocalOrigin(t)
	const branch = "orpheus/op-remote-ahead"
	worktreePath := addTaskBranchWorktree(t, repoPath, branch)
	commitFile(t, worktreePath, "task.txt", "task\n", "task work")
	runGit(t, worktreePath, "push", "--set-upstream", "origin", branch)
	remoteTaskHead := pushRemoteBranchCommit(t, repoPath, branch, "remote-task.txt", "remote task\n", "remote task work")
	pushRemoteCommit(t, repoPath, "default.txt", "clean default change\n")

	result, err := orpheusgit.BeginTaskBranchConflictResolution(context.Background(), orpheusgit.TaskBranchSyncOptions{
		RepoPath:      repoPath,
		DefaultBranch: "main",
		Branch:        branch,
		Worktree:      worktreePath,
		UpdatePolicy:  orpheusgit.TaskBranchUpdateConflictsOnly,
	})
	if err != nil {
		t.Fatalf("sync task branch: %v", err)
	}
	if result.Status != orpheusgit.TaskBranchSyncConflictFree || result.Head != remoteTaskHead {
		t.Fatalf("result = %#v, want conflict-free branch fast-forwarded to %s", result, remoteTaskHead)
	}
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

	result, err := orpheusgit.BeginTaskBranchConflictResolution(context.Background(), orpheusgit.TaskBranchSyncOptions{
		RepoPath:      repoPath,
		DefaultBranch: "main",
		Branch:        branch,
		Worktree:      worktreePath,
	})
	if err != nil {
		t.Fatalf("begin conflict resolution: %v", err)
	}
	if result.Status != orpheusgit.TaskBranchSyncConflicted ||
		len(result.ConflictFiles) != 1 ||
		result.ConflictFiles[0] != "conflict.txt" {
		t.Fatalf("result = %#v, want conflicted conflict.txt", result)
	}
	status := runGit(t, worktreePath, "status", "--porcelain=v1")
	if !strings.Contains(status, "R  old.txt -> new.txt") {
		t.Fatalf("status = %q, want clean default rename", status)
	}

	if err := os.WriteFile(filepath.Join(worktreePath, "conflict.txt"), []byte("resolved\n"), 0o644); err != nil {
		t.Fatalf("write resolved conflict: %v", err)
	}
	runGit(t, worktreePath, "add", "conflict.txt")
	completed, err := orpheusgit.CommitTaskBranchConflictResolution(
		context.Background(),
		orpheusgit.TaskBranchSyncOptions{
			RepoPath:      repoPath,
			DefaultBranch: "main",
			Branch:        branch,
			Worktree:      worktreePath,
		},
		result.ConflictFiles,
	)
	if err != nil {
		t.Fatalf("complete conflict resolution: %v", err)
	}
	if completed.Status != orpheusgit.TaskBranchSyncUpdated || completed.Head == "" {
		t.Fatalf("completed = %#v, want updated head", completed)
	}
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

type conflictResolutionFixture struct {
	repoPath     string
	worktreePath string
	result       orpheusgit.TaskBranchSyncResult
}

func newConflictResolutionFixture(
	t *testing.T,
	branch string,
	conflictFile string,
	beforePush func(t *testing.T, worktreePath string),
	afterDefaultConflict func(t *testing.T, repoPath string),
) conflictResolutionFixture {
	t.Helper()

	repoPath := newGitRepoWithLocalOrigin(t)
	runGit(t, repoPath, "config", "core.quotePath", "true")
	worktreePath := addTaskBranchWorktree(t, repoPath, branch)
	commitFile(t, worktreePath, conflictFile, "task\n", "task conflict")
	if beforePush != nil {
		beforePush(t, worktreePath)
	}
	runGit(t, worktreePath, "push", "--set-upstream", "origin", branch)
	pushRemoteCommit(t, repoPath, conflictFile, "default\n")
	if afterDefaultConflict != nil {
		afterDefaultConflict(t, repoPath)
	}

	result, err := orpheusgit.BeginTaskBranchConflictResolution(context.Background(), orpheusgit.TaskBranchSyncOptions{
		RepoPath:      repoPath,
		DefaultBranch: "main",
		Branch:        branch,
		Worktree:      worktreePath,
	})
	if err != nil {
		t.Fatalf("begin conflict resolution: %v", err)
	}
	return conflictResolutionFixture{
		repoPath:     repoPath,
		worktreePath: worktreePath,
		result:       result,
	}
}

func newStatePaths(t *testing.T) state.Paths {
	t.Helper()

	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	if err != nil {
		t.Fatalf("create state paths: %v", err)
	}
	return paths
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
