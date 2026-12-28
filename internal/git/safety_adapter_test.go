//go:build adapter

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
	for _, kind := range []string{
		"unstaged extra",
		"unstaged auto-merged",
		"unstaged conflict",
		"untracked extra",
		"unresolved deleted",
		"conflict markers",
	} {
		t.Run(kind, func(t *testing.T) {
			const branch = "orpheus/op-unsafe"
			conflictFile := "conflict.txt"
			if kind == "conflict markers" {
				conflictFile = " café\n[1].txt "
			}
			repo := newGitRepoWithLocalOrigin(t)
			runGit(t, repo, "config", "core.quotePath", "true")
			if kind == "unstaged auto-merged" {
				commitFile(t, repo, "auto_merged.txt", "top\nmiddle\nbottom\n", "Base auto-merged file")
			}
			worktree := addTaskBranchWorktree(t, repo, branch)
			commitFile(t, worktree, conflictFile, "task\n", "task conflict")
			if kind == "unstaged extra" {
				commitFile(t, worktree, "unexpected.txt", "original\n", "Tracked file")
			}
			if kind == "unstaged auto-merged" {
				commitFile(t, worktree, "auto_merged.txt", "task top\nmiddle\nbottom\n", "Task auto-merged edit")
			}
			runGit(t, worktree, "push", "--set-upstream", "origin", branch)
			if kind == "unstaged auto-merged" {
				commitFile(t, repo, "auto_merged.txt", "top\nmiddle\ndefault bottom\n", "Default auto-merged edit")
			}
			commitFile(t, repo, conflictFile, "default\n", "default conflict")
			runGit(t, repo, "push", "origin", "main")
			files := mergeConflictingMain(t, worktree)
			require.Equal(t, []string{conflictFile}, files)
			if kind == "unstaged auto-merged" {
				assertFileContent(t, filepath.Join(worktree, "auto_merged.txt"), "task top\nmiddle\ndefault bottom\n")
			}
			conflict := filepath.Join(worktree, conflictFile)
			wantError := "unstaged or untracked changes remain"
			wantErrorFile := ""
			wantContent := "resolved\n"
			switch kind {
			case "unresolved deleted":
				require.NoError(t, os.Remove(conflict))
			case "conflict markers":
				// Keep Git's original marker bytes.
				content, err := os.ReadFile(conflict)
				require.NoError(t, err)
				wantContent = string(content)
				require.Contains(t, wantContent, "<<<<<<< ")
				wantError = "still contains conflict markers"
				runGit(t, worktree, "--literal-pathspecs", "add", "--", conflictFile)
			default:
				require.NoError(t, os.WriteFile(conflict, []byte(wantContent), 0o644))
				runGit(t, worktree, "--literal-pathspecs", "add", "--", conflictFile)
				switch kind {
				case "unstaged extra", "untracked extra":
					wantErrorFile = "unexpected.txt"
					require.NoError(t, os.WriteFile(filepath.Join(worktree, "unexpected.txt"), []byte("preserve these bytes\n"), 0o644))
				case "unstaged auto-merged":
					wantErrorFile = "auto_merged.txt"
					require.NoError(t, os.WriteFile(filepath.Join(worktree, "auto_merged.txt"), []byte("preserve auto-merged edits\n"), 0o644))
				case "unstaged conflict":
					wantErrorFile = conflictFile
					wantContent = "unstaged edit after add\n"
					require.NoError(t, os.WriteFile(conflict, []byte(wantContent), 0o644))
				}
			}
			origin := strings.TrimSpace(runGit(t, repo, "remote", "get-url", "origin"))
			beforeLocal := runGit(t, worktree, "rev-parse", "HEAD")
			beforeRemote := runGit(t, origin, "rev-parse", "refs/heads/"+branch)
			beforeStatus := runGit(t, worktree, "status", "--porcelain=v1")
			if kind == "unstaged auto-merged" {
				require.Contains(t, beforeStatus, "MM auto_merged.txt", "auto-merged file must have both staged merge changes and unstaged edits")
			}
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
				return
			}
			require.ErrorContains(t, err, wantError)
			if wantErrorFile != "" {
				assert.ErrorContains(t, err, wantErrorFile)
			}
			assertFileContent(t, conflict, wantContent)
			switch kind {
			case "unstaged extra", "untracked extra":
				assertFileContent(t, filepath.Join(worktree, "unexpected.txt"), "preserve these bytes\n")
			case "unstaged auto-merged":
				assertFileContent(t, filepath.Join(worktree, "auto_merged.txt"), "preserve auto-merged edits\n")
			}
		})
	}
}
