//go:build integration

package git_test

import (
	"context"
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
			commands := gitmeta.NativePublicationCommands{}
			ctx := t.Context()
			baseline := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
			commitFile(t, dir, "feature.txt", "first\n", "first effort")
			commitFile(t, dir, "feature.txt", "reviewed\n", "repair effort")
			reviewedTree := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD^{tree}"))
			worktrees := strings.Count(runGit(t, dir, "worktree", "list", "--porcelain"), "worktree ")
			require.NoError(t, commands.ResetSoft(ctx, dir, baseline))
			assert.Equal(t, baseline, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
			assert.Equal(t, reviewedTree, strings.TrimSpace(runGit(t, dir, "write-tree")))
			const message = "feat: original intent\n\nExact feature narrative with $ and backticks."

			require.NoError(t, commands.CommitPublicationIndex(ctx, dir, message))

			public := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
			assert.Equal(t, baseline, strings.TrimSpace(runGit(t, dir, "show", "-s", "--format=%P", public)))
			assert.Equal(t, message, strings.TrimSpace(runGit(t, dir, "show", "-s", "--format=%B", public)))
			assert.Equal(t, reviewedTree, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD^{tree}")))
			assert.Empty(t, runGit(t, dir, "status", "--porcelain=v1"))
			assert.Equal(t, worktrees, strings.Count(runGit(t, dir, "worktree", "list", "--porcelain"), "worktree "))
			head, err := commands.ReadPublicHead(ctx, dir, branch)
			require.NoError(t, err)
			assert.Empty(t, head, "packaging stays local")

			require.NoError(t, commands.PushNewPublicBranch(ctx, dir, branch, public))
			commitFile(t, dir, "later.txt", "ordinary later fix\n", "later public work")
			later := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
			require.Error(t, commands.PushNewPublicBranch(ctx, dir, branch, later), "initial push cannot overwrite an occupied branch")
			head, err = commands.ReadPublicHead(ctx, dir, branch)
			require.NoError(t, err)
			assert.Equal(t, public, head)

			runGit(t, dir, "update-ref", "-d", "refs/remotes/origin/"+branch)
			require.NoError(t, commands.TrackPublicBranch(ctx, dir, branch, public))
			assert.Equal(t, "origin/"+branch, strings.TrimSpace(runGit(t, dir, "rev-parse", "--abbrev-ref", "@{upstream}")))
			assert.Equal(t, public, strings.TrimSpace(runGit(t, dir, "rev-parse", "@{upstream}")))
			runGit(t, dir, "push")
			head, err = commands.ReadPublicHead(ctx, dir, branch)
			require.NoError(t, err)
			assert.Equal(t, later, head, "ordinary pushes extend the tracked public history")
		})
	}
}

func TestIntegrationAdapterContractReleasePrivatePublicationRefsKeepsUnrelatedHistory(t *testing.T) {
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
		require.NoError(t, gitmeta.ReleasePrivatePublicationRefs(t.Context(), dir, []string{revisions, inputs}))
		assert.Empty(t, runGit(t, dir, "for-each-ref", "--format=%(refname)", revisions, inputs))
		assert.Equal(t, tip, strings.TrimSpace(runGit(t, dir, "rev-parse", unrelated)))
		assert.Equal(t, tip, strings.TrimSpace(runGit(t, dir, "rev-parse", operator)))
	}
}

func retainedPublicInput(t *testing.T, dir, ref string) gitmeta.Revision {
	t.Helper()
	commit := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	tree := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD^{tree}"))
	runGit(t, dir, "update-ref", ref, commit)
	return gitmeta.Revision{Commit: commit, Tree: tree, RetainedRef: ref}
}

func TestIntegrationAdapterContractPublicPackagingHonorsPolicyAndRequiresExplicitInterruptedRecovery(t *testing.T) {
	for _, kind := range []string{"hook rejection", "signing rejection", "hook changes tree", "lost commit response"} {
		t.Run(kind, func(t *testing.T) {
			repo := newGitRepoWithLocalOrigin(t)
			runGit(t, repo, "checkout", "-b", "task")
			baseline := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
			commitFile(t, repo, "feature.txt", "authorized\n", "selected input")
			input := retainedPublicInput(t, repo, "refs/orpheus/revisions/aa/bb/0/1/output")
			req := gitmeta.PublicCommitRequest{Directory: repo, Branch: "task", Parent: baseline, Ref: "refs/orpheus/revisions/aa/bb/0/3/public", Message: "feat: publish\n\nFeature body", Input: input}
			require.NoError(t, gitmeta.RetainPublicationInput(context.Background(), req))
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
			result, err := gitmeta.PackagePublicCommit(context.Background(), req)
			if kind == "hook changes tree" {
				require.NoError(t, err)
				assert.NotEqual(t, input.Tree, result.Tree)
				assert.Equal(t, result.Commit, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
				assert.Equal(t, "hook output\n", runGit(t, repo, "show", "HEAD:feature.txt"))
				require.ErrorContains(t, gitmeta.PushPublicCommit(context.Background(), req, result), "authorized publication")
				return
			}
			require.Error(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(repo, "discarded.txt"), []byte("operator must see this\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("ignored.log\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(repo, "ignored.log"), []byte("keep ignored data\n"), 0o644))
			beforeHead := runGit(t, repo, "rev-parse", "HEAD")
			beforeIndex := runGit(t, repo, "write-tree")
			disclosure, err := gitmeta.InspectPublicationRecovery(context.Background(), req)
			require.NoError(t, err)
			assert.Contains(t, disclosure.Changes, input.Commit)
			assert.Contains(t, disclosure.Changes, "discarded.txt")
			assert.Equal(t, beforeHead, runGit(t, repo, "rev-parse", "HEAD"), "inspection/manual repair choice cannot reset automatically")
			assert.Equal(t, beforeIndex, runGit(t, repo, "write-tree"))
			data, err := os.ReadFile(filepath.Join(repo, "discarded.txt"))
			require.NoError(t, err)
			assert.Equal(t, "operator must see this\n", string(data))
			require.NoError(t, os.Remove(filepath.Join(hooks, name)))
			if kind == "signing rejection" {
				runGit(t, repo, "config", "commit.gpgsign", "false")
			}
			if kind == "hook rejection" {
				require.NoError(t, os.WriteFile(filepath.Join(repo, "feature.txt"), []byte("manual progress after disclosure\n"), 0o644))
				require.ErrorContains(t, gitmeta.RestorePublicationInput(context.Background(), req, disclosure), "changed")
				data, err = os.ReadFile(filepath.Join(repo, "feature.txt"))
				require.NoError(t, err)
				assert.Equal(t, "manual progress after disclosure\n", string(data), "stale confirmation must not discard new changes")
				assert.Equal(t, beforeHead, runGit(t, repo, "rev-parse", "HEAD"))
				disclosure, err = gitmeta.InspectPublicationRecovery(context.Background(), req)
				require.NoError(t, err)
			}
			require.NoError(t, gitmeta.RestorePublicationInput(context.Background(), req, disclosure))
			assert.NoFileExists(t, filepath.Join(repo, "discarded.txt"))
			data, err = os.ReadFile(filepath.Join(repo, "ignored.log"))
			require.NoError(t, err)
			assert.Equal(t, "keep ignored data\n", string(data))
			assert.Equal(t, input.Commit, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
			result, err = gitmeta.PackagePublicCommit(context.Background(), req)
			require.NoError(t, err)
			assert.Equal(t, input.Tree, result.Tree)
			assert.Equal(t, result.Commit, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
			head, err := gitmeta.ObservePublicHead(context.Background(), repo, "task")
			require.NoError(t, err)
			assert.Empty(t, head, "packaging/recovery cannot push before durable public recording")
		})
	}
}
