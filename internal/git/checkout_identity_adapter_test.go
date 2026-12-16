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

func TestIntegrationAdapterContractRestoreCheckoutIdentityRestoresOnlyAuthorizedCheckout(t *testing.T) {
	mutations := map[string]func(*testing.T, string){
		"unstaged": func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "candidate.txt"), []byte("unstaged\n"), 0o644))
		},
		"staged and unstaged": func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "candidate.txt"), []byte("staged\n"), 0o644))
			runGit(t, dir, "add", "candidate.txt")
			require.NoError(t, os.WriteFile(filepath.Join(dir, "candidate.txt"), []byte("unstaged\n"), 0o644))
		},
		"untracked": func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new\n"), 0o644))
		},
		"committed": func(t *testing.T, dir string) {
			runGit(t, dir, "-c", "user.name=Reviewer", "-c", "user.email=r@example.test", "commit", "--allow-empty", "-m", "unwanted")
		},
		"other branch": func(t *testing.T, dir string) { runGit(t, dir, "checkout", "-b", "other", "HEAD^") },
		"detached":     func(t *testing.T, dir string) { runGit(t, dir, "checkout", "--detach", "HEAD^") },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			dir, candidate := committedReviewAdapterCandidate(t)
			ops := gitmeta.Commands{}
			require.NoError(t, os.WriteFile(filepath.Join(dir, "ignored.log"), []byte("keep ignored\n"), 0o644))
			mutate(t, dir)
			refsBefore := runGit(t, dir, "for-each-ref", "--format=%(refname):%(objectname)", "refs/heads/other")

			require.NoError(t, ops.RestoreCheckoutIdentity(t.Context(), dir, candidate))
			assert.Equal(t, candidate.Commit, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
			assert.Equal(t, candidate.Ref, strings.TrimSpace(runGit(t, dir, "symbolic-ref", "HEAD")))
			assert.Empty(t, runGit(t, dir, "status", "--porcelain"))
			assert.Equal(t, "candidate\n", readRevisionTestFile(t, dir, "candidate.txt"))
			assert.Equal(t, "keep ignored\n", readRevisionTestFile(t, dir, "ignored.log"))
			assert.Equal(t, refsBefore, runGit(t, dir, "for-each-ref", "--format=%(refname):%(objectname)", "refs/heads/other"))
		})
	}
}

func committedReviewAdapterCandidate(t *testing.T) (string, gitmeta.CheckoutIdentity) {
	t.Helper()
	dir := newGitRepo(t)
	commitFile(t, dir, "candidate.txt", "base\n", "pre-review content")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "candidate.txt"), []byte("candidate\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("*.log\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.log\n"), 0o644))
	runGit(t, dir, "add", "--all")
	runGit(t, dir, "-c", "user.name=Test", "-c", "user.email=t@example.test", "commit", "-m", "reviewed")
	head := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	return dir, gitmeta.CheckoutIdentity{Commit: head, Ref: "refs/heads/main"}
}

func TestIntegrationAdapterContractRestoreCheckoutIdentityRefusesDataLossAndReportsFailure(t *testing.T) {
	dir, candidate := committedReviewAdapterCandidate(t)
	path := filepath.Join(dir, "candidate.txt")
	require.NoError(t, os.WriteFile(path, []byte("inspect me\n"), 0o644))
	lock := filepath.Join(dir, ".git", "index.lock")
	require.NoError(t, os.WriteFile(lock, []byte("existing lock"), 0o644))
	require.ErrorContains(t, (gitmeta.Commands{}).RestoreCheckoutIdentity(t.Context(), dir, candidate), "restore review checkout")
	assert.Equal(t, "inspect me\n", readRevisionTestFile(t, filepath.Dir(path), filepath.Base(path)))
	assert.Equal(t, "existing lock", readRevisionTestFile(t, filepath.Dir(lock), filepath.Base(lock)))
	require.NoError(t, os.Remove(lock))

	outside := testutil.CanonicalTempDir(t)
	outsidePath := filepath.Join(outside, "candidate.txt")
	require.NoError(t, os.WriteFile(outsidePath, []byte("unrelated\n"), 0o644))
	runGit(t, dir, "config", "core.worktree", outside)
	require.ErrorContains(t, (gitmeta.Commands{}).RestoreCheckoutIdentity(t.Context(), dir, candidate), "redirected")
	assert.Equal(t, "unrelated\n", readRevisionTestFile(t, filepath.Dir(outsidePath), filepath.Base(outsidePath)))
	assert.Equal(t, "inspect me\n", readRevisionTestFile(t, filepath.Dir(path), filepath.Base(path)))
	runGit(t, dir, "config", "--unset", "core.worktree")

	// Resetting .gitignore must not turn an ignored file into clean's victim.
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.log\ninspection.txt\nscratch/\n"), 0o644))
	inspection := filepath.Join(dir, "inspection.txt")
	require.NoError(t, os.WriteFile(inspection, []byte("preserve ignored output\n"), 0o644))
	scratch := filepath.Join(dir, "scratch")
	require.NoError(t, os.Mkdir(scratch, 0o755))
	wildcard := filepath.Join(scratch, "[keep]*?.txt")
	require.NoError(t, os.WriteFile(wildcard, []byte("literal filename\n"), 0o644))
	require.NoError(t, (gitmeta.Commands{}).RestoreCheckoutIdentity(t.Context(), dir, candidate))
	assert.Equal(t, "preserve ignored output\n", readRevisionTestFile(t, dir, "inspection.txt"))
	assert.Equal(t, "literal filename\n", readRevisionTestFile(t, scratch, filepath.Base(wildcard)))
	assert.NotEmpty(t, runGit(t, dir, "status", "--porcelain"), "the preserved files are no longer ignored")
	require.NoError(t, os.Remove(inspection))
	require.NoError(t, os.RemoveAll(scratch))

	runGit(t, dir, "rm", "--force", "candidate.txt")
	require.NoError(t, os.WriteFile(path, []byte("ignored operator data\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("candidate.txt\n"), 0o644))
	require.ErrorContains(t, (gitmeta.Commands{}).RestoreCheckoutIdentity(t.Context(), dir, candidate), "ignored path")
	assert.Equal(t, "ignored operator data\n", readRevisionTestFile(t, filepath.Dir(path), filepath.Base(path)))
}
