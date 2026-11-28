//go:build integration

package git_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	orpheusgit "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractInspectionCommandsReadNativeRepositoryFacts(t *testing.T) {
	repo := newGitRepo(t)
	commands := orpheusgit.NativeInspectionCommands{}
	ctx := t.Context()
	_, err := commands.Remotes(ctx, repo)
	require.ErrorIs(t, err, orpheusgit.ErrNoRemote)
	_, err = commands.OriginHEADBranch(ctx, repo)
	require.Error(t, err)

	runGit(t, repo, "remote", "add", "upstream", "https://example.com/upstream.git")
	runGit(t, repo, "remote", "add", "origin", "git@example.com:org/repo.git")
	runGit(t, repo, "update-ref", "refs/remotes/origin/trunk", "HEAD")
	runGit(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	runGit(t, repo, "checkout", "-b", "feature/local")
	nested := filepath.Join(repo, "nested", "dir")
	require.NoError(t, os.MkdirAll(nested, 0o755))

	root, err := commands.WorktreeRoot(ctx, nested)
	require.NoError(t, err)
	assert.Equal(t, repo, root)
	remotes, err := commands.Remotes(ctx, repo)
	require.NoError(t, err)
	assert.ElementsMatch(t, []orpheusgit.Remote{{Name: "origin", URL: "git@example.com:org/repo.git"}, {Name: "upstream", URL: "https://example.com/upstream.git"}}, remotes)
	branch, err := commands.OriginHEADBranch(ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, "trunk", branch)
	current, err := commands.CurrentBranch(ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, "feature/local", current)

	runGit(t, repo, "checkout", "--detach", "HEAD")
	_, err = commands.CurrentBranch(ctx, repo)
	assert.Error(t, err)
	branch, err = commands.OriginHEADBranch(ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, "trunk", branch, "detaching the checkout does not affect origin/HEAD")

	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "refs", "remotes", "origin", "HEAD"), []byte("not-a-ref\n"), 0o644))
	_, err = commands.OriginHEADBranch(ctx, repo)
	assert.Error(t, err)
	_, err = commands.WorktreeRoot(ctx, testutil.CanonicalTempDir(t))
	assert.ErrorIs(t, err, orpheusgit.ErrNotRepository)
}

func newGitRepo(t *testing.T) string {
	t.Helper()

	// Inherited identities override repository configuration. Setenv registers
	// cleanup, but Git needs these variables absent rather than empty.
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
	}
	repoPath := testutil.CanonicalTempDir(t)
	runGit(t, repoPath, "init")
	runGit(t, repoPath, "config", "user.name", "Orpheus Test")
	runGit(t, repoPath, "config", "user.email", "orpheus@example.com")
	runGit(t, repoPath, "checkout", "-b", "main")
	runGit(t, repoPath, "commit", "--allow-empty", "-m", "initial")
	return repoPath
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	command := exec.Command("git", args...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, output)
	}
	return string(output)
}
