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

func TestIntegrationAdapterContractHardResetAndCleanUseRestoredIgnoresAndGitConversions(t *testing.T) {
	for _, repoRoot := range []bool{false, true} {
		t.Run(map[bool]string{false: "worktree", true: "repository root"}[repoRoot], func(t *testing.T) {
			ctx := t.Context()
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
			before := captureRepoRootCheckout(t, dir)
			commands := gitmeta.Commands{}
			changes, err := commands.ShortStatus(ctx, dir)
			require.NoError(t, err)
			assert.Contains(t, changes, "MM recorded.txt")
			assert.Contains(t, changes, "untracked/")
			assert.NotContains(t, changes, "ignored/")
			assert.Equal(t, before, captureRepoRootCheckout(t, dir))
			origin := strings.TrimSpace(runGit(t, repo, "remote", "get-url", "origin"))
			runGit(t, repo, "remote", "set-url", "origin", filepath.Join(repo, "absent-origin.git"))
			err = commands.FetchBranch(ctx, repo, "main")
			require.ErrorContains(t, err, "fetch origin/main")
			assert.Equal(t, before, captureRepoRootCheckout(t, dir))
			runGit(t, repo, "remote", "set-url", "origin", origin)
			target := pushRemoteBranchCommit(t, repo, "main", "configured.txt", "later baseline\n", "advance after scheduling")
			require.NoError(t, commands.FetchBranch(ctx, repo, "main"))
			runGit(t, repo, "config", "core.fileMode", "false")
			require.NoError(t, commands.ResetHard(ctx, dir, target))
			require.NoError(t, commands.CleanFiles(ctx, dir))
			assert.Equal(t, target, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
			assert.Empty(t, strings.TrimSpace(runGit(t, dir, "status", "--porcelain")))
			assert.NoFileExists(t, filepath.Join(dir, "recorded.txt"))
			assert.NoDirExists(t, filepath.Join(dir, "untracked"))
			assert.NoFileExists(t, filepath.Join(dir, "scratch[1].cache"))
			assert.Equal(t, "later baseline\r\n", readRevisionTestFile(t, dir, "configured.txt"))
			assert.Equal(t, "keep operator cache\n", readRevisionTestFile(t, dir, "ignored/keep.txt"))
			require.NoError(t, os.Chmod(filepath.Join(dir, "configured.txt"), 0o755))
			dirty, err := commands.HasWorkingTreeChanges(ctx, dir)
			require.NoError(t, err)
			assert.False(t, dirty)
			assertGitBranch(t, dir, branch)
			assert.Equal(t, previous, strings.TrimSpace(runGit(t, repo, "rev-parse", "refs/orpheus/revisions/retained")))
			assert.Equal(t, "recorded output\n", runGit(t, repo, "show", previous+":recorded.txt"))
			assert.Equal(t, target, strings.TrimSpace(runGit(t, repo, "ls-remote", "origin", "refs/heads/main"))[:40])
			assert.Empty(t, strings.TrimSpace(runGit(t, repo, "ls-remote", "origin", "refs/heads/"+branch)), "reset never publishes the task branch")
		})
	}
}

func TestIntegrationAdapterContractHardResetReplacesOnlyObstructingIgnoredPaths(t *testing.T) {
	for _, repoRoot := range []bool{false, true} {
		t.Run(map[bool]string{false: "worktree", true: "repository root"}[repoRoot], func(t *testing.T) {
			ctx := t.Context()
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
			pushRemoteCommit(t, repo, "cache", "incoming tracked file\n")
			target := pushRemoteBranchCommit(t, repo, "main", "incoming.txt", "incoming baseline content\n", "restore baseline over ignored file")
			commands := gitmeta.Commands{}
			require.NoError(t, commands.FetchBranch(ctx, dir, "main"))
			before := captureRepoRootCheckout(t, dir)
			err := commands.CheckRepoRootIgnoredObstructions(ctx, dir, target)
			require.ErrorContains(t, err, "incoming.txt")
			assert.ErrorContains(t, err, "cache")
			assert.Equal(t, "discard obstructing ignored directory\n", readRevisionTestFile(t, dir, "cache/local.txt"))
			assert.Equal(t, "discard obstructing ignored file\n", readRevisionTestFile(t, dir, "incoming.txt"))
			assert.Equal(t, before, captureRepoRootCheckout(t, dir))
			require.NoError(t, commands.ResetHard(ctx, dir, target))
			assert.Equal(t, "incoming tracked file\n", readRevisionTestFile(t, dir, "cache"))
			assert.Equal(t, "incoming baseline content\n", readRevisionTestFile(t, dir, "incoming.txt"))
			assert.Equal(t, "keep unrelated ignored data\n", readRevisionTestFile(t, dir, "unrelated.cache"))
			assert.Equal(t, target, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
			assert.Empty(t, strings.TrimSpace(runGit(t, dir, "status", "--porcelain")))
		})
	}
}

func TestIntegrationAdapterContractProtectedCheckoutRefusesIgnoredCollisionsInBothDirections(t *testing.T) {
	for _, toDefault := range []bool{false, true} {
		t.Run(map[bool]string{false: "task", true: "default"}[toDefault], func(t *testing.T) {
			repo := newGitRepo(t)
			runGit(t, repo, "checkout", "-b", "task")
			target := "task"
			if toDefault {
				target = "main"
				runGit(t, repo, "checkout", target)
			}
			commitFile(t, repo, "cache.txt", "incoming\n", "tracked on destination")
			runGit(t, repo, "checkout", "-")
			require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("cache.txt\nkeep.log\n"), 0o644))
			cache := filepath.Join(repo, "cache.txt")
			require.NoError(t, os.WriteFile(cache, []byte("operator bytes\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(repo, "keep.log"), []byte("keep me"), 0o644))
			commands := gitmeta.Commands{}
			checkout := commands.CheckoutTaskBranchNoOverwriteIgnore
			if toDefault {
				checkout = commands.CheckoutDefaultBranchNoOverwriteIgnore
			}
			before := captureRepoRootCheckout(t, repo)
			err := checkout(t.Context(), repo, target)
			require.ErrorContains(t, err, "without overwriting ignored files")
			assert.ErrorContains(t, err, "cache.txt")
			assert.Equal(t, before, captureRepoRootCheckout(t, repo))
			assertFileContent(t, cache, "operator bytes\n")
			require.NoError(t, os.Remove(cache))
			require.NoError(t, checkout(t.Context(), repo, target))
			assertGitBranch(t, repo, target)
			assertFileContent(t, cache, "incoming\n")
			assertFileContent(t, filepath.Join(repo, "keep.log"), "keep me")
		})
	}
}
