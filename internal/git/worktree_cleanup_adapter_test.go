//go:build adapter

package git_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/procenv"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractRemoveWorktreeDoesNotForceOrDeleteTheBranch(t *testing.T) {
	repo := newGitRepoWithLocalOrigin(t)
	commitFile(t, repo, ".gitignore", "/orpheus\n/artifacts/test-coverage/\n", "Ignore build outputs")
	commitFile(t, repo, "tracked.txt", "original\n", "Add tracked file")
	runGit(t, repo, "push", "origin", "main")
	for _, kind := range []string{"clean", "ignored", "tracked", "staged", "deleted", "untracked", "last-minute"} {
		t.Run(kind, func(t *testing.T) {
			branch := "orpheus/op-" + kind
			dir := addTaskBranchWorktree(t, repo, branch)
			tracked := filepath.Join(dir, "tracked.txt")
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "artifacts/test-coverage"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "artifacts/test-coverage/report.json"), []byte("coverage"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "orpheus"), []byte("binary"), 0o755))
			if kind == "clean" {
				require.NoError(t, os.RemoveAll(filepath.Join(dir, "artifacts")))
				require.NoError(t, os.Remove(filepath.Join(dir, "orpheus")))
			}
			switch kind {
			case "tracked", "staged":
				require.NoError(t, os.WriteFile(tracked, []byte("edited\n"), 0o644))
				if kind == "staged" {
					runGit(t, dir, "add", "tracked.txt")
				}
			case "deleted":
				require.NoError(t, os.Remove(tracked))
			case "untracked":
				require.NoError(t, os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("keep me"), 0o644))
			}
			commands := gitmeta.Commands{}
			if kind == "last-minute" {
				commands = gitmeta.Commands{Environment: wrapGitBeforeWorktreeRemoval(t, dir, tracked)}
			}
			before := runGit(t, dir, "status", "--porcelain=v1", "--ignored=matching")
			err := commands.RemoveWorktree(t.Context(), dir, dir)
			if kind == "clean" || kind == "ignored" {
				require.NoError(t, err)
				assert.NoDirExists(t, dir)
				runGit(t, repo, "show-ref", "--verify", "refs/heads/"+branch)
				return
			}
			require.ErrorContains(t, err, "contains modified or untracked files")
			if kind != "last-minute" {
				assert.Equal(t, before, runGit(t, dir, "status", "--porcelain=v1", "--ignored=matching"))
			}
			assertFileContent(t, filepath.Join(dir, "orpheus"), "binary")
			assertFileContent(t, filepath.Join(dir, "artifacts/test-coverage/report.json"), "coverage")
			switch kind {
			case "tracked", "staged", "last-minute":
				assertFileContent(t, tracked, "edited\n")
			case "deleted":
				_, err := os.Stat(tracked)
				assert.ErrorIs(t, err, os.ErrNotExist)
			case "untracked":
				assertFileContent(t, filepath.Join(dir, "untracked.txt"), "keep me")
			}
		})
	}
}

func wrapGitBeforeWorktreeRemoval(t *testing.T, worktreeDir, trackedFile string) map[string]string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	wrapperDir := testutil.CanonicalTempDir(t)
	script := "#!/bin/sh\n" +
		"if [ \"$#\" -ne 3 ] || [ \"$1\" != worktree ] || [ \"$2\" != remove ] || [ \"$3\" != " + shellQuote(worktreeDir) + " ]; then\n" +
		"  printf 'unexpected git args: %s\\n' \"$*\" >&2\n" +
		"  exit 99\n" +
		"fi\n" +
		"printf 'edited\\n' > " + shellQuote(trackedFile) + "\n" +
		"exec " + shellQuote(realGit) + " \"$@\"\n"
	require.NoError(t, testguard.WriteExecutable(filepath.Join(wrapperDir, "git"), []byte(script)))
	return procenv.Merge(nil, map[string]string{"PATH": wrapperDir})
}
func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, string(data))
}
