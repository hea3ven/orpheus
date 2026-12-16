//go:build integration

package git_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testguard"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractPublicationCommandsPackageTheIndexAndTrackTheExactPublicHead(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(map[bool]string{false: "repository root", true: "linked worktree"}[linked], func(t *testing.T) {
			repo := newGitRepoWithLocalOrigin(t)
			const branch = "task"
			dir := repo
			if linked {
				dir = addTaskBranchWorktree(t, repo, branch)
			} else {
				runGit(t, repo, "checkout", "-b", branch)
			}
			commands := gitmeta.Commands{}
			ctx := t.Context()
			baseline := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
			commitFile(t, dir, "feature.txt", "first\n", "first effort")
			commitFile(t, dir, "feature.txt", "reviewed\n", "repair effort")
			reviewedTree := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD^{tree}"))
			worktrees := strings.Count(runGit(t, dir, "worktree", "list", "--porcelain"), "worktree ")
			before, err := commands.CheckoutIdentity(ctx, dir)
			require.NoError(t, err)
			require.NoError(t, commands.ResetSoft(ctx, dir, before, baseline))
			assert.Equal(t, baseline, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
			assert.Equal(t, reviewedTree, strings.TrimSpace(runGit(t, dir, "write-tree")))
			const message = "feat: original intent\n\nExact feature narrative with $ and backticks."

			published, err := commands.CommitPublicationIndex(ctx, dir, branch, message)
			require.NoError(t, err)

			public := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
			assert.Equal(t, gitmeta.CheckoutIdentity{Ref: "refs/heads/task", Commit: public}, published)
			assert.Equal(t, baseline, strings.TrimSpace(runGit(t, dir, "show", "-s", "--format=%P", public)))
			assert.Equal(t, message, strings.TrimSpace(runGit(t, dir, "show", "-s", "--format=%B", public)))
			assert.Equal(t, reviewedTree, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD^{tree}")))
			assert.Empty(t, runGit(t, dir, "status", "--porcelain=v1"))
			assert.Equal(t, worktrees, strings.Count(runGit(t, dir, "worktree", "list", "--porcelain"), "worktree "))
			head, err := commands.ObservePublicHead(ctx, dir, branch)
			require.NoError(t, err)
			assert.Empty(t, head, "packaging stays local")

			require.NoError(t, commands.PushNewPublicBranch(ctx, dir, branch, public))
			commitFile(t, dir, "later.txt", "ordinary later fix\n", "later public work")
			later := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
			require.Error(t, commands.PushNewPublicBranch(ctx, dir, branch, later), "initial push cannot overwrite an occupied branch")
			head, err = commands.ObservePublicHead(ctx, dir, branch)
			require.NoError(t, err)
			assert.Equal(t, public, head)

			runGit(t, dir, "update-ref", "-d", "refs/remotes/origin/"+branch)
			require.NoError(t, commands.TrackPublicBranch(ctx, dir, branch, public))
			assert.Equal(t, "origin/"+branch, strings.TrimSpace(runGit(t, dir, "rev-parse", "--abbrev-ref", "@{upstream}")))
			assert.Equal(t, public, strings.TrimSpace(runGit(t, dir, "rev-parse", "@{upstream}")))
			runGit(t, dir, "push")
			head, err = commands.ObservePublicHead(ctx, dir, branch)
			require.NoError(t, err)
			assert.Equal(t, later, head, "ordinary pushes extend the tracked public history")
		})
	}
}

func TestIntegrationAdapterContractDeleteDirectRefsKeepsUnrelatedHistory(t *testing.T) {
	dir := newGitRepo(t)
	tip := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	const revisions = "refs/orpheus/revisions/616c706861/6f702d31/0/"
	const inputs = "refs/orpheus/publication-inputs/616c706861/6f702d31/0/"
	const unrelated = "refs/orpheus/revisions/616c706861/6f702d32/0/1/output"
	const operator = "refs/heads/operator-saved"
	for _, ref := range []string{revisions + "1/output", revisions + "3/input", inputs + tip, unrelated, operator} {
		runGit(t, dir, "update-ref", ref, tip)
	}
	for range 2 {
		for _, prefix := range []string{revisions, inputs} {
			require.NoError(t, (gitmeta.Commands{}).DeleteDirectRefs(t.Context(), dir, prefix))
		}
		assert.Empty(t, runGit(t, dir, "for-each-ref", "--format=%(refname)", revisions, inputs))
		assert.Equal(t, tip, strings.TrimSpace(runGit(t, dir, "rev-parse", unrelated)))
		assert.Equal(t, tip, strings.TrimSpace(runGit(t, dir, "rev-parse", operator)))
	}
}

func TestIntegrationAdapterContractPublicationCommitHonorsHooksAndSigning(t *testing.T) {
	for _, kind := range []string{"hook rejection", "signing rejection", "hook changes tree", "lost commit response"} {
		t.Run(kind, func(t *testing.T) {
			repo := newGitRepoWithLocalOrigin(t)
			runGit(t, repo, "checkout", "-b", "task")
			baseline := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
			commitFile(t, repo, "feature.txt", "authorized\n", "selected input")
			commands := gitmeta.Commands{}
			ctx := t.Context()
			input := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
			tree := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD^{tree}"))
			require.NoError(t, commands.ResetSoft(ctx, repo, gitmeta.CheckoutIdentity{Ref: "refs/heads/task", Commit: input}, baseline))
			hooks := testutil.CanonicalTempDir(t)
			runGit(t, repo, "config", "core.hooksPath", hooks)
			name, script := "pre-commit", "#!/bin/sh\nexit 17\n"
			switch kind {
			case "signing rejection":
				runGit(t, repo, "config", "commit.gpgsign", "true")
				runGit(t, repo, "config", "gpg.program", filepath.Join(hooks, "missing-signer"))
				script = "#!/bin/sh\nexit 0\n"
			case "hook changes tree":
				script = "#!/bin/sh\nprintf 'hook output\\n' > feature.txt\ngit add feature.txt\n"
			case "lost commit response":
				name = "post-commit"
				script = "#!/bin/sh\nkill -TERM \"$PPID\"\n"
			}
			require.NoError(t, testguard.WriteExecutable(filepath.Join(hooks, name), []byte(script)))
			_, err := commands.CommitPublicationIndex(ctx, repo, "task", "feat: publish\n\nFeature body")
			if kind == "hook changes tree" {
				require.NoError(t, err)
				assert.NotEqual(t, tree, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD^{tree}")))
				assert.Equal(t, "hook output\n", runGit(t, repo, "show", "HEAD:feature.txt"))
				return
			}
			require.Error(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(repo, "discarded.txt"), []byte("operator must see this\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("ignored.log\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(repo, "ignored.log"), []byte("keep ignored data\n"), 0o644))
			beforeHead := runGit(t, repo, "rev-parse", "HEAD")
			beforeIndex := runGit(t, repo, "write-tree")
			if kind == "lost commit response" {
				assert.NotEqual(t, baseline, strings.TrimSpace(beforeHead))
				assert.Equal(t, "authorized\n", runGit(t, repo, "show", "HEAD:feature.txt"))
			} else {
				assert.Equal(t, baseline, strings.TrimSpace(beforeHead))
			}
			assert.Equal(t, tree, strings.TrimSpace(beforeIndex))
			require.NoError(t, os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("manual progress\n"), 0o644))
			status, diff, staged, err := commands.CheckoutChanges(ctx, repo, input)
			require.NoError(t, err)
			assert.Contains(t, status, "discarded.txt")
			assert.Contains(t, diff, "manual progress")
			assert.Empty(t, staged)
			assertFileContent(t, filepath.Join(repo, "feature.txt"), "manual progress\n")
			assert.Equal(t, beforeHead, runGit(t, repo, "rev-parse", "HEAD"), "observing changes must not reset HEAD")
			assert.Equal(t, beforeIndex, runGit(t, repo, "write-tree"))
			data, err := os.ReadFile(filepath.Join(repo, "discarded.txt"))
			require.NoError(t, err)
			assert.Equal(t, "operator must see this\n", string(data))
			require.NoError(t, commands.ResetHard(ctx, repo, input))
			require.NoError(t, commands.CleanFiles(ctx, repo))
			assert.NoFileExists(t, filepath.Join(repo, "discarded.txt"))
			data, err = os.ReadFile(filepath.Join(repo, "ignored.log"))
			require.NoError(t, err)
			assert.Equal(t, "keep ignored data\n", string(data))
			assert.Equal(t, input, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
		})
	}
}
