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

func TestIntegrationAdapterContractConflictCompletionRefusesUnsafeContentsWithoutPublishing(t *testing.T) {
	for _, kind := range []string{"staged extra", "unstaged extra", "untracked extra", "unresolved deleted", "conflict markers"} {
		t.Run(kind, func(t *testing.T) {
			const branch = "orpheus/op-unsafe"
			conflictFile := "conflict.txt"
			if kind == "conflict markers" {
				conflictFile = " café\n[1].txt "
			}
			repo := newGitRepoWithLocalOrigin(t)
			runGit(t, repo, "config", "core.quotePath", "true")
			worktree := addTaskBranchWorktree(t, repo, branch)
			commitFile(t, worktree, conflictFile, "task\n", "task conflict")
			if kind == "unstaged extra" {
				commitFile(t, worktree, "unexpected.txt", "original\n", "Tracked file")
			}
			runGit(t, worktree, "push", "--set-upstream", "origin", branch)
			pushRemoteCommit(t, repo, conflictFile, "default\n")
			files := mergeConflictingMain(t, worktree)
			require.Equal(t, []string{conflictFile}, files)
			conflict := filepath.Join(worktree, conflictFile)
			wantError := "unexpected changes outside merge conflict files"
			wantContent := "resolved\n"
			if kind == "unresolved deleted" {
				require.NoError(t, os.Remove(conflict))
			} else {
				if kind == "conflict markers" {
					// Keep Git's original marker bytes, which also match AUTO_MERGE.
					content, err := os.ReadFile(conflict)
					require.NoError(t, err)
					wantContent = string(content)
					require.Contains(t, wantContent, "<<<<<<< ")
					wantError = "still contains conflict markers"
				} else {
					require.NoError(t, os.WriteFile(conflict, []byte(wantContent), 0o644))
				}
				runGit(t, worktree, "--literal-pathspecs", "add", "--", conflictFile)
				if strings.Contains(kind, "extra") {
					require.NoError(t, os.WriteFile(filepath.Join(worktree, "unexpected.txt"), []byte("preserve these bytes\n"), 0o644))
					if kind == "staged extra" {
						runGit(t, worktree, "add", "unexpected.txt")
					}
				}
			}
			origin := strings.TrimSpace(runGit(t, repo, "remote", "get-url", "origin"))
			beforeLocal := runGit(t, worktree, "rev-parse", "HEAD")
			beforeRemote := runGit(t, origin, "rev-parse", "refs/heads/"+branch)
			beforeStatus := runGit(t, worktree, "status", "--porcelain=v1")
			beforeIndex := runGit(t, worktree, "diff", "--cached", "--binary")

			_, remaining, err := (gitmeta.Commands{}).CommitResolution(t.Context(), worktree, branch, files)
			assert.Equal(t, beforeLocal, runGit(t, worktree, "rev-parse", "HEAD"))
			assert.Equal(t, beforeRemote, runGit(t, origin, "rev-parse", "refs/heads/"+branch))
			assert.Equal(t, beforeStatus, runGit(t, worktree, "status", "--porcelain=v1"), "refusal must preserve which changes are staged")
			assert.Equal(t, beforeIndex, runGit(t, worktree, "diff", "--cached", "--binary"), "refusal must not stage unrelated operator work")
			assert.NotEmpty(t, runGit(t, worktree, "rev-parse", "--verify", "MERGE_HEAD"))
			if kind == "unresolved deleted" {
				require.NoError(t, err)
				assert.Equal(t, []string{conflictFile}, remaining)
				_, err := os.Stat(conflict)
				assert.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.ErrorContains(t, err, wantError)
				assertFileContent(t, conflict, wantContent)
				if strings.Contains(kind, "extra") {
					assert.ErrorContains(t, err, "unexpected.txt")
					assertFileContent(t, filepath.Join(worktree, "unexpected.txt"), "preserve these bytes\n")
				}
			}
		})
	}
}
