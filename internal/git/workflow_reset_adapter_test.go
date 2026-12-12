//go:build integration

package git_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func captureResetCheckout(t *testing.T, dir string) map[string]string {
	t.Helper()
	checkout := captureRepoRootCheckout(t, dir)
	// Fetch and owned target retention are allowed before checkout mutation.
	delete(checkout, "refs")
	delete(checkout, "reflog")
	return checkout
}

func TestIntegrationAdapterContractWorkflowResetCleansExistingCheckoutAndRetainsRecordedOutput(t *testing.T) {
	for _, repoRoot := range []bool{false, true} {
		t.Run(map[bool]string{false: "worktree", true: "repository root"}[repoRoot], func(t *testing.T) {
			ctx := context.Background()
			repo := newGitRepoWithLocalOrigin(t)
			commitFile(t, repo, ".gitignore", "ignored/\n", "ignore local cache")
			commitFile(t, repo, ".gitattributes", "configured.txt text eol=crlf\n", "configure normalization")
			commitFile(t, repo, "configured.txt", "baseline\n", "baseline content")
			runGit(t, repo, "push", "origin", "main")
			const branch = "orpheus/op-reset"
			dir := repo
			if repoRoot {
				runGit(t, repo, "checkout", "-b", branch)
			} else {
				dir = addTaskBranchWorktree(t, repo, branch)
			}
			commitFile(t, dir, "recorded.txt", "recorded output\n", "task public output")
			previous := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
			runGit(t, dir, "update-ref", "refs/orpheus/revisions/retained", previous)
			// An already-released private ref must not be reconstructed by reset.
			runGit(t, dir, "update-ref", "refs/orpheus/revisions/released", previous)
			runGit(t, dir, "update-ref", "-d", "refs/orpheus/revisions/released")
			write := func(path, contents string) {
				require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, path), []byte(contents), 0o644))
			}
			write("recorded.txt", "staged changes\n")
			runGit(t, dir, "add", "recorded.txt")
			write("recorded.txt", "unstaged changes\n")
			write("untracked/nested.txt", "discard me\n")
			write("ignored/keep.txt", "keep operator cache\n")
			// Reset discards local ignore-rule edits too; baseline rules govern clean.
			write(".gitignore", "ignored/\nscratch*.cache\n")
			write("scratch[1].cache", "discard under baseline ignore rules\n")
			before := captureResetCheckout(t, dir)
			req := gitmeta.WorkflowResetRequest{RepoPath: repo, Directory: dir, Branch: branch, DefaultBranch: "main", Ref: "refs/orpheus/baselines/reset/1", RetainCommits: []string{previous}}
			changes, err := gitmeta.InspectWorkflowReset(ctx, req)
			require.NoError(t, err)
			assert.Contains(t, changes, "MM recorded.txt")
			assert.Contains(t, changes, "untracked/")
			assert.NotContains(t, changes, "ignored/")
			assert.Equal(t, before, captureResetCheckout(t, dir))

			origin := strings.TrimSpace(runGit(t, repo, "remote", "get-url", "origin"))
			runGit(t, repo, "remote", "set-url", "origin", filepath.Join(repo, "absent-origin.git"))
			_, err = gitmeta.ResolveWorkflowReset(ctx, req)
			require.ErrorContains(t, err, "fetch origin/main")
			assert.Equal(t, before, captureResetCheckout(t, dir))
			runGit(t, repo, "remote", "set-url", "origin", origin)
			target := pushRemoteBranchCommit(t, repo, "main", "configured.txt", "later baseline\n", "advance after scheduling")
			resolved, err := gitmeta.ResolveWorkflowReset(ctx, req)
			require.NoError(t, err)
			req.Target = resolved
			assert.Equal(t, target, req.Target.Commit)
			assert.Equal(t, before, captureResetCheckout(t, dir), "fetch and target retention do not change checkout")

			wrong := req
			wrong.Branch = "main"
			require.ErrorContains(t, gitmeta.ApplyWorkflowReset(ctx, wrong), "expected")
			assert.Equal(t, before, captureResetCheckout(t, dir))
			// Ordinary Git conversion and mode configuration remain authoritative.
			runGit(t, repo, "config", "core.fileMode", "false")
			require.NoError(t, gitmeta.ApplyWorkflowReset(ctx, req))
			assert.Equal(t, target, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
			assert.Empty(t, strings.TrimSpace(runGit(t, dir, "status", "--porcelain")))
			assert.NoFileExists(t, filepath.Join(dir, "recorded.txt"))
			assert.NoDirExists(t, filepath.Join(dir, "untracked"))
			assert.NoFileExists(t, filepath.Join(dir, "scratch[1].cache"))
			assert.Equal(t, "later baseline\r\n", readRevisionTestFile(t, dir, "configured.txt"))
			assert.Equal(t, "keep operator cache\n", readRevisionTestFile(t, dir, "ignored/keep.txt"))
			require.NoError(t, os.Chmod(filepath.Join(dir, "configured.txt"), 0o755))
			require.NoError(t, gitmeta.CheckCheckout(ctx, dir, gitmeta.CheckoutIdentity{Commit: target, Ref: "refs/heads/" + branch}))
			assert.Equal(t, previous, strings.TrimSpace(runGit(t, repo, "rev-parse", "refs/orpheus/revisions/retained")))
			assert.Equal(t, previous, strings.TrimSpace(runGit(t, repo, "rev-parse", req.Ref+"-history/"+previous)))
			refs := runGit(t, repo, "for-each-ref", "--format=%(refname)", "refs/orpheus/revisions/released")
			assert.Empty(t, strings.TrimSpace(refs))
			assert.Equal(t, "recorded output\n", runGit(t, repo, "show", previous+":recorded.txt"))
			assert.Equal(t, target, strings.TrimSpace(runGit(t, repo, "ls-remote", "origin", "refs/heads/main"))[:40])
			assert.Empty(t, strings.TrimSpace(runGit(t, repo, "ls-remote", "origin", "refs/heads/"+branch)), "reset never publishes the task branch")
		})
	}
}

func TestIntegrationAdapterContractWorkflowResetRestoresBaselineOverIgnoredObstructions(t *testing.T) {
	for _, repoRoot := range []bool{false, true} {
		t.Run(map[bool]string{false: "worktree", true: "repository root"}[repoRoot], func(t *testing.T) {
			ctx := context.Background()
			repo := newGitRepoWithLocalOrigin(t)
			commitFile(t, repo, ".gitignore", "cache/\nunrelated.cache\n", "ignore local caches")
			runGit(t, repo, "push", "origin", "main")
			const branch = "orpheus/op-reset"
			dir := repo
			if repoRoot {
				runGit(t, repo, "checkout", "-b", branch)
			} else {
				dir = addTaskBranchWorktree(t, repo, branch)
			}
			exclude := strings.TrimSpace(runGit(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
			require.NoError(t, os.WriteFile(exclude, []byte("incoming.txt\n"), 0o644))
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "cache"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "cache/local.txt"), []byte("discard obstructing ignored directory\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "incoming.txt"), []byte("discard obstructing ignored file\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "unrelated.cache"), []byte("keep unrelated ignored data\n"), 0o644))
			req := gitmeta.WorkflowResetRequest{RepoPath: repo, Directory: dir, Branch: branch, DefaultBranch: "main", Ref: "refs/orpheus/baselines/reset/1"}
			pushRemoteCommit(t, repo, "cache", "incoming tracked file\n")
			pushRemoteBranchCommit(t, repo, "main", "incoming.txt", "incoming baseline content\n", "restore baseline over ignored file")
			resolved, err := gitmeta.ResolveWorkflowReset(ctx, req)
			require.NoError(t, err)
			req.Target = resolved
			before := captureResetCheckout(t, dir)
			assert.Equal(t, "discard obstructing ignored directory\n", readRevisionTestFile(t, dir, "cache/local.txt"))
			assert.Equal(t, "discard obstructing ignored file\n", readRevisionTestFile(t, dir, "incoming.txt"))
			assert.Equal(t, before, captureResetCheckout(t, dir), "resolution does not modify checkout")

			require.NoError(t, gitmeta.ApplyWorkflowReset(ctx, req))
			assert.Equal(t, "incoming tracked file\n", readRevisionTestFile(t, dir, "cache"))
			assert.Equal(t, "incoming baseline content\n", readRevisionTestFile(t, dir, "incoming.txt"))
			assert.Equal(t, "keep unrelated ignored data\n", readRevisionTestFile(t, dir, "unrelated.cache"))
			assert.Equal(t, req.Target.Commit, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
			assert.Empty(t, strings.TrimSpace(runGit(t, dir, "status", "--porcelain")))
		})
	}
}

func TestIntegrationAdapterContractWorkflowResetMigratesWorktreeToRepoRootAndRetriesIdempotently(t *testing.T) {
	ctx := context.Background()
	repo := newGitRepoWithLocalOrigin(t)
	commitFile(t, repo, ".gitignore", "ignored/\n", "ignore local cache")
	commitFile(t, repo, "tracked.txt", "baseline\n", "baseline content")
	runGit(t, repo, "push", "origin", "main")
	const branch = "orpheus/op-migrate-root"
	wtDir := addTaskBranchWorktree(t, repo, branch)

	commitFile(t, wtDir, "recorded.txt", "recorded output\n", "task public output")
	previous := strings.TrimSpace(runGit(t, wtDir, "rev-parse", "HEAD"))
	require.NoError(t, os.WriteFile(filepath.Join(wtDir, "recorded.txt"), []byte("dirty edit\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(wtDir, "untracked.txt"), []byte("discard me\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(wtDir, "ignored"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wtDir, "ignored/cache.txt"), []byte("ignored build output\n"), 0o644))

	beforeWT := captureResetCheckout(t, wtDir)
	req := gitmeta.WorkflowResetRequest{
		RepoPath:        repo,
		Directory:       wtDir,
		TargetDirectory: repo,
		Branch:          branch,
		DefaultBranch:   "main",
		Ref:             "refs/orpheus/baselines/migrate/1",
		RetainCommits:   []string{previous},
	}

	// Dirty repo root refuses Inspect, Resolve, and Apply without mutating old worktree.
	dirtyRepoFile := filepath.Join(repo, "uncommitted.txt")
	require.NoError(t, os.WriteFile(dirtyRepoFile, []byte("operator work\n"), 0o644))
	_, err := gitmeta.InspectWorkflowReset(ctx, req)
	require.ErrorContains(t, err, "workflow reset migration to repository root")
	_, err = gitmeta.ResolveWorkflowReset(ctx, req)
	require.ErrorContains(t, err, "workflow reset migration to repository root")
	require.ErrorContains(t, gitmeta.ApplyWorkflowReset(ctx, req), "workflow reset migration to repository root")
	assert.Equal(t, beforeWT, captureResetCheckout(t, wtDir), "dirty repo root must not mutate old worktree")
	require.NoError(t, os.Remove(dirtyRepoFile))

	// Unrelated branch in repo root refuses without mutating old worktree.
	runGit(t, repo, "checkout", "-b", "feature/other")
	_, err = gitmeta.InspectWorkflowReset(ctx, req)
	require.ErrorContains(t, err, "unrelated branch")
	require.ErrorContains(t, gitmeta.ApplyWorkflowReset(ctx, req), "unrelated branch")
	assert.Equal(t, beforeWT, captureResetCheckout(t, wtDir))
	runGit(t, repo, "checkout", "main")

	// Locked old worktree refuses without mutating old worktree.
	runGit(t, repo, "worktree", "lock", "--reason", "operator lock", wtDir)
	_, err = gitmeta.InspectWorkflowReset(ctx, req)
	require.ErrorContains(t, err, "locked")
	require.ErrorContains(t, gitmeta.ApplyWorkflowReset(ctx, req), "locked")
	assert.Equal(t, beforeWT, captureResetCheckout(t, wtDir))
	runGit(t, repo, "worktree", "unlock", wtDir)

	// Clean repo root on default branch permits inspect.
	changes, err := gitmeta.InspectWorkflowReset(ctx, req)
	require.NoError(t, err)
	assert.Contains(t, changes, "recorded.txt")
	assert.Contains(t, changes, "untracked.txt")
	assert.Equal(t, beforeWT, captureResetCheckout(t, wtDir))

	// Destination root has an ignored file that collides with a file introduced by the
	// incoming baseline, plus an unrelated ignored file that must survive migration.
	exclude := strings.TrimSpace(runGit(t, repo, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
	require.NoError(t, os.WriteFile(exclude, []byte("incoming.txt\n"), 0o644))
	rootIncoming := filepath.Join(repo, "incoming.txt")
	require.NoError(t, os.WriteFile(rootIncoming, []byte("operator ignored data\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "ignored"), 0o755))
	rootUnrelatedIgnored := filepath.Join(repo, "ignored/root-keep.txt")
	require.NoError(t, os.WriteFile(rootUnrelatedIgnored, []byte("keep root ignored cache\n"), 0o644))
	assert.Empty(t, strings.TrimSpace(runGit(t, repo, "status", "--porcelain")), "repo root stays clean with ignored files")

	target := pushRemoteBranchCommit(t, repo, "main", "incoming.txt", "baseline incoming content\n", "advance default branch with incoming file")

	// Resolve refuses before locking ResetTarget when an ignored file in destination root would be overwritten.
	_, err = gitmeta.ResolveWorkflowReset(ctx, req)
	require.ErrorContains(t, err, "incoming.txt")
	assert.Equal(t, beforeWT, captureResetCheckout(t, wtDir), "ignored destination obstruction must not mutate old worktree")
	assert.Equal(t, "operator ignored data\n", readRevisionTestFile(t, repo, "incoming.txt"))
	assert.Equal(t, "keep root ignored cache\n", readRevisionTestFile(t, repo, "ignored/root-keep.txt"))

	// Even if an ignored obstruction appears after Resolve, Apply refuses before mutating or removing the old worktree.
	targetTree := strings.TrimSpace(runGit(t, repo, "rev-parse", "--verify", target+"^{tree}"))
	obstructedReq := req
	obstructedReq.Target = gitmeta.Revision{Commit: target, Tree: targetTree, RetainedRef: req.Ref}
	require.ErrorContains(t, gitmeta.ApplyWorkflowReset(ctx, obstructedReq), "incoming.txt")
	assert.DirExists(t, wtDir)
	assert.Equal(t, beforeWT, captureResetCheckout(t, wtDir), "Apply must refuse ignored destination obstruction before mutating old worktree")
	assert.Equal(t, "operator ignored data\n", readRevisionTestFile(t, repo, "incoming.txt"))
	assert.Equal(t, "keep root ignored cache\n", readRevisionTestFile(t, repo, "ignored/root-keep.txt"))

	// Removing only the obstructing ignored file lets Resolve and Apply succeed while preserving unrelated root ignored data.
	require.NoError(t, os.Remove(rootIncoming))
	resolved, err := gitmeta.ResolveWorkflowReset(ctx, req)
	require.NoError(t, err)
	req.Target = resolved
	assert.Equal(t, target, resolved.Commit)
	assert.Equal(t, beforeWT, captureResetCheckout(t, wtDir))

	require.NoError(t, gitmeta.ApplyWorkflowReset(ctx, req))
	assert.NoDirExists(t, wtDir, "old worktree directory must be removed non-forcefully")
	assert.NotContains(t, runGit(t, repo, "worktree", "list", "--porcelain"), wtDir)
	assert.Equal(t, branch, strings.TrimSpace(runGit(t, repo, "symbolic-ref", "--short", "HEAD")))
	assert.Equal(t, target, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
	assert.Empty(t, strings.TrimSpace(runGit(t, repo, "status", "--porcelain")))
	assert.Equal(t, "baseline incoming content\n", readRevisionTestFile(t, repo, "incoming.txt"))
	assert.Equal(t, "keep root ignored cache\n", readRevisionTestFile(t, repo, "ignored/root-keep.txt"))
	assert.NoFileExists(t, filepath.Join(repo, "recorded.txt"))
	assert.Equal(t, previous, strings.TrimSpace(runGit(t, repo, "rev-parse", req.Ref+"-history/"+previous)))
	assert.Equal(t, "recorded output\n", runGit(t, repo, "show", previous+":recorded.txt"))
	assert.Empty(t, strings.TrimSpace(runGit(t, repo, "ls-remote", "origin", "refs/heads/"+branch)))

	// Retry when old worktree is already gone and repo root is already on the task branch reconciles cleanly.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "leftover.txt"), []byte("edit before retry\n"), 0o644))
	require.NoError(t, gitmeta.ApplyWorkflowReset(ctx, req))
	assert.NoFileExists(t, filepath.Join(repo, "leftover.txt"))
	assert.Equal(t, target, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
	assert.Equal(t, "keep root ignored cache\n", readRevisionTestFile(t, repo, "ignored/root-keep.txt"))
	assert.Empty(t, strings.TrimSpace(runGit(t, repo, "status", "--porcelain")))

	// Retry when old worktree was already removed but repo root is still on default branch
	// refuses both dirty root and ignored obstructions without overwriting ignored bytes.
	runGit(t, repo, "checkout", "main")
	require.NoError(t, os.WriteFile(dirtyRepoFile, []byte("keep main edit\n"), 0o644))
	require.ErrorContains(t, gitmeta.ApplyWorkflowReset(ctx, req), "workflow reset migration to repository root")
	assert.Equal(t, "keep main edit\n", readRevisionTestFile(t, repo, "uncommitted.txt"))
	require.NoError(t, os.Remove(dirtyRepoFile))

	require.NoError(t, os.WriteFile(rootIncoming, []byte("retry ignored data\n"), 0o644))
	require.ErrorContains(t, gitmeta.ApplyWorkflowReset(ctx, req), "incoming.txt")
	assert.Equal(t, "retry ignored data\n", readRevisionTestFile(t, repo, "incoming.txt"))
	assert.Equal(t, "main", strings.TrimSpace(runGit(t, repo, "symbolic-ref", "--short", "HEAD")))
	require.NoError(t, os.Remove(rootIncoming))

	require.NoError(t, gitmeta.ApplyWorkflowReset(ctx, req))
	assert.Equal(t, branch, strings.TrimSpace(runGit(t, repo, "symbolic-ref", "--short", "HEAD")))
	assert.Equal(t, target, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
	assert.Equal(t, "keep root ignored cache\n", readRevisionTestFile(t, repo, "ignored/root-keep.txt"))

	// Unrelated active and stale worktrees must be preserved when reconciling an interrupted
	// worktree removal (both absent directory with stale registration and partial directory without .git).
	unrelatedLiveWT := addTaskBranchWorktree(t, repo, "orpheus/unrelated-live")
	unrelatedStaleWT := addTaskBranchWorktree(t, repo, "orpheus/unrelated-stale")
	require.NoError(t, os.RemoveAll(unrelatedStaleWT))

	for _, kind := range []string{"absent_dir_stale_registration", "partial_dir_missing_git_file"} {
		t.Run(kind, func(t *testing.T) {
			runGit(t, repo, "checkout", "main")
			runGit(t, repo, "worktree", "add", wtDir, branch)
			assert.Equal(t, target, strings.TrimSpace(runGit(t, wtDir, "rev-parse", "HEAD")))
			if kind == "absent_dir_stale_registration" {
				// Simulate git worktree remove interrupted after deleting directory, before deleting admin metadata.
				require.NoError(t, os.RemoveAll(wtDir))
				assert.NoDirExists(t, wtDir)
			} else {
				// Simulate git worktree remove interrupted after deleting .git inside the directory.
				require.NoError(t, os.Remove(filepath.Join(wtDir, ".git")))
				assert.DirExists(t, wtDir)
			}
			assert.Contains(t, runGit(t, repo, "worktree", "list", "--porcelain"), wtDir)

			require.NoError(t, gitmeta.ApplyWorkflowReset(ctx, req))
			assert.NoDirExists(t, wtDir)
			wtList := runGit(t, repo, "worktree", "list", "--porcelain")
			assert.NotContains(t, wtList, wtDir, "only the owned stale registration is removed")
			assert.Contains(t, wtList, unrelatedLiveWT, "unrelated live worktree must remain")
			assert.Contains(t, wtList, unrelatedStaleWT, "unrelated stale worktree registration must not be pruned")
			assert.Equal(t, branch, strings.TrimSpace(runGit(t, repo, "symbolic-ref", "--short", "HEAD")))
			assert.Equal(t, target, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
			assert.Equal(t, "baseline incoming content\n", readRevisionTestFile(t, repo, "incoming.txt"))
			assert.Equal(t, "keep root ignored cache\n", readRevisionTestFile(t, repo, "ignored/root-keep.txt"))
			assert.Equal(t, previous, strings.TrimSpace(runGit(t, repo, "rev-parse", req.Ref+"-history/"+previous)))
			assert.Equal(t, "recorded output\n", runGit(t, repo, "show", previous+":recorded.txt"))
		})
	}
}

func TestIntegrationAdapterContractWorkflowResetMigratesRepoRootToWorktreeAndRetriesIdempotently(t *testing.T) {
	ctx := context.Background()
	repo := newGitRepoWithLocalOrigin(t)
	commitFile(t, repo, ".gitignore", "ignored/\n", "ignore local cache")
	commitFile(t, repo, "tracked.txt", "baseline\n", "baseline content")
	commitFile(t, repo, "cache.txt", "old tracked bytes\n", "tracked file removed in newer baseline")
	runGit(t, repo, "push", "origin", "main")
	const branch = "orpheus/op-migrate-wt"
	runGit(t, repo, "checkout", "-b", branch)

	runGit(t, repo, "rm", "cache.txt")
	commitFile(t, repo, "recorded.txt", "recorded output\n", "task public output")
	previous := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "recorded.txt"), []byte("dirty root edit\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("discard me\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "ignored"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "ignored/keep.txt"), []byte("keep operator cache\n"), 0o644))
	// Ignored operator file in root whose path is absent from the newer baseline but still tracked on older local main.
	exclude := strings.TrimSpace(runGit(t, repo, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
	require.NoError(t, os.WriteFile(exclude, []byte("cache.txt\n"), 0o644))
	rootIgnoredCache := filepath.Join(repo, "cache.txt")
	require.NoError(t, os.WriteFile(rootIgnoredCache, []byte("operator ignored bytes\n"), 0o644))

	wtDir := filepath.Join(filepath.Dir(repo), "migrated-worktrees", "op-migrate-wt")
	beforeRoot := captureResetCheckout(t, repo)
	req := gitmeta.WorkflowResetRequest{
		RepoPath:        repo,
		Directory:       repo,
		TargetDirectory: wtDir,
		Branch:          branch,
		DefaultBranch:   "main",
		Ref:             "refs/orpheus/baselines/migrate-wt/1",
		RetainCommits:   []string{previous},
	}

	// Obstructed destination path refuses before mutating repo root.
	require.NoError(t, os.MkdirAll(wtDir, 0o755))
	_, err := gitmeta.InspectWorkflowReset(ctx, req)
	require.ErrorContains(t, err, "already exists")
	_, err = gitmeta.ResolveWorkflowReset(ctx, req)
	require.ErrorContains(t, err, "already exists")
	require.ErrorContains(t, gitmeta.ApplyWorkflowReset(ctx, req), "already exists")
	assert.Equal(t, beforeRoot, captureResetCheckout(t, repo))
	require.NoError(t, os.RemoveAll(wtDir))

	changes, err := gitmeta.InspectWorkflowReset(ctx, req)
	require.NoError(t, err)
	assert.Contains(t, changes, "recorded.txt")
	assert.Contains(t, changes, "untracked.txt")
	assert.NotContains(t, changes, "cache.txt")
	assert.Equal(t, beforeRoot, captureResetCheckout(t, repo))

	// Advance origin/main by removing cache.txt and updating tracked.txt while local main still tracks cache.txt.
	originPath := strings.TrimSpace(runGit(t, repo, "remote", "get-url", "origin"))
	cloneParent := testutil.CanonicalTempDir(t)
	clonePath := filepath.Join(cloneParent, "origin-work")
	runGit(t, cloneParent, "clone", originPath, clonePath)
	runGit(t, clonePath, "checkout", "main")
	runGit(t, clonePath, "rm", "cache.txt")
	require.NoError(t, os.WriteFile(filepath.Join(clonePath, "tracked.txt"), []byte("later baseline\n"), 0o644))
	runGit(t, clonePath, "add", "tracked.txt")
	runGit(t, clonePath, "-c", "user.name=Orpheus Test", "-c", "user.email=orpheus@example.com", "commit", "-m", "advance default branch removing cache.txt")
	runGit(t, clonePath, "push", "origin", "main")
	target := strings.TrimSpace(runGit(t, clonePath, "rev-parse", "HEAD"))

	resolved, err := gitmeta.ResolveWorkflowReset(ctx, req)
	require.NoError(t, err)
	req.Target = resolved
	assert.Equal(t, target, resolved.Commit)
	assert.Equal(t, beforeRoot, captureResetCheckout(t, repo))

	// Switching root back to older local main must refuse overwriting the ignored cache.txt that survived baseline restoration.
	err = gitmeta.ApplyWorkflowReset(ctx, req)
	require.ErrorContains(t, err, "without overwriting ignored files")
	require.ErrorContains(t, err, "cache.txt")
	assert.Equal(t, "operator ignored bytes\n", readRevisionTestFile(t, repo, "cache.txt"), "ignored operator file must survive refusal intact")
	assert.Equal(t, "keep operator cache\n", readRevisionTestFile(t, repo, "ignored/keep.txt"))
	assert.Equal(t, branch, strings.TrimSpace(runGit(t, repo, "symbolic-ref", "--short", "HEAD")))
	assert.Equal(t, target, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
	assert.NoDirExists(t, wtDir)

	// After the operator removes the colliding ignored file, retrying against the persisted reset target succeeds.
	require.NoError(t, os.Remove(rootIgnoredCache))
	require.NoError(t, gitmeta.ApplyWorkflowReset(ctx, req))
	assert.Equal(t, "main", strings.TrimSpace(runGit(t, repo, "symbolic-ref", "--short", "HEAD")), "repo root must switch back to default branch")
	assert.Equal(t, "old tracked bytes\n", readRevisionTestFile(t, repo, "cache.txt"))
	assert.Equal(t, "keep operator cache\n", readRevisionTestFile(t, repo, "ignored/keep.txt"))
	assert.DirExists(t, wtDir)
	assert.Equal(t, branch, strings.TrimSpace(runGit(t, wtDir, "symbolic-ref", "--short", "HEAD")))
	assert.Equal(t, target, strings.TrimSpace(runGit(t, wtDir, "rev-parse", "HEAD")))
	assert.Empty(t, strings.TrimSpace(runGit(t, wtDir, "status", "--porcelain")))
	assert.Equal(t, "later baseline\n", readRevisionTestFile(t, wtDir, "tracked.txt"))
	assert.NoFileExists(t, filepath.Join(wtDir, "recorded.txt"))
	assert.NoFileExists(t, filepath.Join(wtDir, "cache.txt"))
	assert.Equal(t, previous, strings.TrimSpace(runGit(t, repo, "rev-parse", req.Ref+"-history/"+previous)))
	assert.Equal(t, "recorded output\n", runGit(t, repo, "show", previous+":recorded.txt"))
	assert.Empty(t, strings.TrimSpace(runGit(t, repo, "ls-remote", "origin", "refs/heads/"+branch)))

	// Retry when target worktree already exists reconciles cleanly without touching repo root.
	require.NoError(t, os.WriteFile(filepath.Join(wtDir, "leftover.txt"), []byte("edit before retry\n"), 0o644))
	require.NoError(t, gitmeta.ApplyWorkflowReset(ctx, req))
	assert.NoFileExists(t, filepath.Join(wtDir, "leftover.txt"))
	assert.Equal(t, target, strings.TrimSpace(runGit(t, wtDir, "rev-parse", "HEAD")))
	assert.Equal(t, "main", strings.TrimSpace(runGit(t, repo, "symbolic-ref", "--short", "HEAD")))

	// Retry when repo root already switched to default branch before worktree creation.
	runGit(t, repo, "worktree", "remove", wtDir)
	assert.NoDirExists(t, wtDir)
	require.NoError(t, gitmeta.ApplyWorkflowReset(ctx, req))
	assert.DirExists(t, wtDir)
	assert.Equal(t, branch, strings.TrimSpace(runGit(t, wtDir, "symbolic-ref", "--short", "HEAD")))
	assert.Equal(t, target, strings.TrimSpace(runGit(t, wtDir, "rev-parse", "HEAD")))
}
