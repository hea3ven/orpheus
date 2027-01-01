//go:build adapter

package git_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractInspectionCommandsReadNativeRepositoryFacts(t *testing.T) {
	repo := newGitRepo(t)
	commands := gitmeta.Commands{}
	ctx := t.Context()
	_, err := commands.Remotes(ctx, repo)
	require.ErrorIs(t, err, gitmeta.ErrNoRemote)
	_, err = commands.OriginHEADBranch(ctx, repo)
	require.Error(t, err)

	runGit(t, repo, "remote", "add", "upstream", "https://example.com/upstream.git")
	runGit(t, repo, "remote", "add", "origin", "git@example.com:org/repo.git")
	runGit(t, repo, "update-ref", "refs/remotes/origin/trunk", "HEAD")
	runGit(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	runGit(t, repo, "checkout", "-b", "feature/local")
	nested := filepath.Join(repo, "nested", "dir")
	require.NoError(t, os.MkdirAll(nested, 0o755))

	root, err := commands.RepositoryRoot(ctx, nested)
	require.NoError(t, err)
	assert.Equal(t, repo, root)
	remotes, err := commands.Remotes(ctx, repo)
	require.NoError(t, err)
	assert.ElementsMatch(t, []gitmeta.Remote{{Name: "origin", URL: "git@example.com:org/repo.git"}, {Name: "upstream", URL: "https://example.com/upstream.git"}}, remotes)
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
	_, err = commands.RepositoryRoot(ctx, testutil.CanonicalTempDir(t))
	assert.ErrorIs(t, err, gitmeta.ErrNotRepository)
}

func TestIntegrationAdapterContractCommandsUseScopedEnvironment(t *testing.T) {
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)

	ctx := t.Context()
	repo := newGitRepo(t)
	before, err := (gitmeta.Commands{}).CheckoutIdentity(ctx, repo)
	require.NoError(t, err)
	untracked := filepath.Join(repo, "untracked.txt")
	require.NoError(t, os.WriteFile(untracked, []byte("remove me\n"), 0o644))

	t.Setenv("ORPHEUS_HOST_LEAK", "leaked")
	t.Setenv("LANGUAGE", "fr_FR")

	hostDir := testutil.CanonicalTempDir(t)
	require.NoError(t, testguard.WriteExecutable(filepath.Join(hostDir, "git"), []byte(
		"#!/bin/sh\n"+
			"printf 'host-stdout|%s|%s\\n' \"${ORPHEUS_HOST_LEAK-unset}\" \"${LANGUAGE-unset}\"\n"+
			"printf 'host-stderr\\n' >&2\n"+
			"exit 17\n",
	)))
	t.Setenv("PATH", hostDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	scopedDir := testutil.CanonicalTempDir(t)
	logFile := filepath.Join(testutil.CanonicalTempDir(t), "git.log")
	require.NoError(t, testguard.WriteExecutable(filepath.Join(scopedDir, "git"), []byte(
		"#!/bin/sh\n"+
			"printf '%s|%s|%s|%s|%s|%s\\n' \"$1\" \"$(pwd)\" \"${GIT_SCOPE-unset}\" \"${ORPHEUS_HOST_LEAK-unset}\" \"${LANGUAGE-unset}\" \"${GIT_REFLOG_ACTION-unset}\" >> "+shellQuote(logFile)+"\n"+
			"exec "+shellQuote(realGit)+" \"$@\"\n",
	)))

	scopedHome := testutil.CanonicalTempDir(t)
	scopedEnv := map[string]string{
		"PATH":              scopedDir,
		"HOME":              scopedHome,
		"GIT_SCOPE":         "isolated",
		"LANGUAGE":          "fr_FR",
		"GIT_REFLOG_ACTION": "stale",
	}
	scoped := gitmeta.Commands{Environment: scopedEnv}

	head, err := scoped.HeadCommit(ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, before.Commit, head)

	require.NoError(t, scoped.CleanUntrackedFiles(ctx, repo))
	assert.NoFileExists(t, untracked)

	require.NoError(t, os.WriteFile(filepath.Join(repo, "staged.txt"), []byte("scoped change\n"), 0o644))
	require.NoError(t, scoped.StageAll(ctx, repo))
	committed, err := scoped.CommitIndex(ctx, repo, before, "feat: scoped commit\n", "orpheus capture")
	require.NoError(t, err)

	subject, err := scoped.CommitSubject(ctx, repo, committed)
	require.NoError(t, err)
	assert.Equal(t, "feat: scoped commit", subject)
	reflog, err := scoped.LatestReflogEntry(ctx, repo, before.Ref)
	require.NoError(t, err)
	assert.Equal(t, gitmeta.ReflogEntry{Commit: committed, Action: "orpheus capture"}, reflog)

	loggedBytes, err := os.ReadFile(logFile)
	require.NoError(t, err)
	logged := string(loggedBytes)
	assert.Contains(t, logged, "rev-parse|"+repo+"|isolated|unset|fr_FR|stale\n")
	assert.Contains(t, logged, "clean|"+repo+"|isolated|unset|C|stale\n")
	assert.Contains(t, logged, "commit|"+repo+"|isolated|unset|fr_FR|orpheus capture\n")
	assert.Equal(t, map[string]string{
		"PATH":              scopedDir,
		"HOME":              scopedHome,
		"GIT_SCOPE":         "isolated",
		"LANGUAGE":          "fr_FR",
		"GIT_REFLOG_ACTION": "stale",
	}, scopedEnv, "Git execution must not mutate caller environment map")

	// Scoped PATH miss must never fall back to host PATH.
	missing := gitmeta.Commands{Environment: map[string]string{"PATH": testutil.CanonicalTempDir(t)}}
	_, err = missing.RepositoryRoot(ctx, repo)
	require.ErrorIs(t, err, exec.ErrNotFound)

	// Nil environment retains host PATH, host variables, separate streams, and exit status.
	stdoutOnly, err := (gitmeta.Commands{}).CommitSubject(ctx, repo, "HEAD")
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 17, exitErr.ExitCode())
	assert.Equal(t, "host-stdout|leaked|fr_FR", stdoutOnly)

	err = (gitmeta.Commands{}).CleanUntrackedFiles(ctx, repo)
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 17, exitErr.ExitCode())
	assert.ErrorContains(t, err, "host-stdout|leaked|C")
	assert.ErrorContains(t, err, "host-stderr")

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = scoped.HeadCommit(canceled, repo)
	require.ErrorIs(t, err, context.Canceled)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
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
