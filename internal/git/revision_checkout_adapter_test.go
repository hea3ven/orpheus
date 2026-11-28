//go:build integration

package git_test

import (
	orpheusgit "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntegrationAdapterContractRevisionCommandsObserveNativeCheckoutWithoutMutation(t *testing.T) {
	repo := newGitRepo(t)
	runGit(t, repo, "config", "user.name", "Test")
	runGit(t, repo, "config", "user.email", "test@example.test")
	input := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("reviewed\n"), 0o644))
	require.NoError(t, os.Symlink("feature.txt", filepath.Join(repo, "link")))
	runGit(t, repo, "add", "--all")
	runGit(t, repo, "commit", "-m", "reviewed")
	tip := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	commands := orpheusgit.NativeRevisionCommands{}
	runGit(t, repo, "config", "core.filemode", "false")
	for _, mutation := range []string{"wrong HEAD", "wrong branch", "detached HEAD", "index", "tracked bytes", "executable mode", "untracked", "ignored output", "assume unchanged", "skip worktree", "symlink target", "symlink replacement", "operation marker"} {
		t.Run(mutation, func(t *testing.T) {
			switch mutation {
			case "wrong HEAD":
				runGit(t, repo, "reset", "--hard", input)
			case "wrong branch":
				runGit(t, repo, "checkout", "-b", "other")
			case "detached HEAD":
				runGit(t, repo, "checkout", "--detach", tip)
			case "index":
				require.NoError(t, os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("staged mutation\n"), 0o644))
				runGit(t, repo, "add", "feature.txt")
				require.NoError(t, os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("reviewed\n"), 0o644))
			case "tracked bytes":
				require.NoError(t, os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("mutation\n"), 0o644))
			case "executable mode":
				require.NoError(t, os.Chmod(filepath.Join(repo, "feature.txt"), 0o755))
			case "untracked":
				require.NoError(t, os.WriteFile(filepath.Join(repo, "extra.txt"), []byte("extra\n"), 0o644))
			case "assume unchanged":
				runGit(t, repo, "update-index", "--assume-unchanged", "feature.txt")
			case "skip worktree":
				runGit(t, repo, "update-index", "--skip-worktree", "feature.txt")
			case "ignored output":
				require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("ignored.txt\n"), 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(repo, "ignored.txt"), []byte("build output\n"), 0o644))
			case "operation marker":
				require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "MERGE_HEAD"), []byte(input), 0o644))
			case "symlink target":
				require.NoError(t, os.Remove(filepath.Join(repo, "link")))
				require.NoError(t, os.Symlink("missing.txt", filepath.Join(repo, "link")))
			case "symlink replacement":
				require.NoError(t, os.Remove(filepath.Join(repo, "feature.txt")))
				require.NoError(t, os.Symlink("link", filepath.Join(repo, "feature.txt")))
			}
			before := captureRepoRootCheckout(t, repo)
			identity, err := commands.CheckoutIdentity(t.Context(), repo)
			require.NoError(t, err)
			want := orpheusgit.CheckoutIdentity{Commit: tip, Ref: "refs/heads/main"}
			switch mutation {
			case "wrong HEAD":
				want.Commit = input
			case "wrong branch":
				want.Ref = "refs/heads/other"
			case "detached HEAD":
				want.Ref = ""
			}
			assert.Equal(t, want, identity)
			dirty, err := commands.HasWorkingTreeChanges(t.Context(), repo)
			require.NoError(t, err)
			switch mutation {
			case "index", "tracked bytes", "untracked", "symlink target", "symlink replacement":
				assert.True(t, dirty)
			default:
				assert.False(t, dirty, "observation respects Git configuration and ignores operation markers")
			}
			assert.Equal(t, before, captureRepoRootCheckout(t, repo), "admission must preserve refs, index and working changes")
			if mutation == "operation marker" {
				assert.Equal(t, input, readRevisionTestFile(t, repo, ".git/MERGE_HEAD"))
				require.NoError(t, os.Remove(filepath.Join(repo, ".git", "MERGE_HEAD")))
			}
			runGit(t, repo, "checkout", "main")
			runGit(t, repo, "reset", "--hard", tip)
			runGit(t, repo, "update-index", "--no-assume-unchanged", "feature.txt")
			runGit(t, repo, "update-index", "--no-skip-worktree", "feature.txt")
			runGit(t, repo, "reset", "--hard", tip)
			require.NoError(t, os.Chmod(filepath.Join(repo, "feature.txt"), 0o644))
			runGit(t, repo, "clean", "-fd")
		})
	}
}

func TestIntegrationAdapterContractRevisionCommandsRespectCRLFConfiguration(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(map[bool]string{false: "repository root", true: "linked worktree"}[linked], func(t *testing.T) {
			repo := newGitRepo(t)
			runGit(t, repo, "config", "core.autocrlf", "false")
			commitFile(t, repo, "windows.txt", "first\r\nsecond\r\n", "CRLF input")
			dir := repo
			if linked {
				dir = filepath.Join(testutil.CanonicalTempDir(t), "work")
				runGit(t, repo, "worktree", "add", "-b", "task", dir)
			}
			// Existing CRLF blobs remain clean when autocrlf is enabled later.
			// Admission must trust status rather than hash renormalized file bytes.
			runGit(t, repo, "config", "core.autocrlf", "true")
			before := captureRepoRootCheckout(t, dir)
			dirty, err := (orpheusgit.NativeRevisionCommands{}).HasWorkingTreeChanges(t.Context(), dir)
			require.NoError(t, err)
			assert.False(t, dirty)
			assert.Equal(t, before, captureRepoRootCheckout(t, dir))
			assert.Equal(t, "first\r\nsecond\r\n", readRevisionTestFile(t, dir, "windows.txt"))
			assert.Equal(t, "first\r\nsecond\r\n", runGit(t, dir, "show", ":windows.txt"))
			assert.Equal(t, "true", strings.TrimSpace(runGit(t, dir, "config", "--local", "core.autocrlf")))
		})
	}
}
