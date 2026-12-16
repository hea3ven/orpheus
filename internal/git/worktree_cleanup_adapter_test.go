//go:build integration

package git_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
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
			ctx := t.Context()
			if kind == "last-minute" {
				ctx = gitmeta.ContextWithRunner(ctx, editBeforeRemoval{t: t, path: tracked})
			}
			before := runGit(t, dir, "status", "--porcelain=v1", "--ignored=matching")
			err := (gitmeta.Commands{}).RemoveWorktree(ctx, dir, dir)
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

type editBeforeRemoval struct {
	t    *testing.T
	path string
}

func (r editBeforeRemoval) Run(ctx context.Context, command gitmeta.Command) (gitmeta.CommandResult, error) {
	require.Equal(r.t, []string{"worktree", "remove", command.Directory}, command.Args)
	require.NoError(r.t, os.WriteFile(r.path, []byte("edited\n"), 0o644))
	return gitmeta.NewCommandRunner(nil).Run(ctx, command)
}
func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, string(data))
}
