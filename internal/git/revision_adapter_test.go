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

func TestIntegrationAdapterContractRevisionCommitIndexRecordsHookOutputAndRecoveryEvidence(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(map[bool]string{false: "repository root", true: "linked worktree"}[linked], func(t *testing.T) {
			repo := newGitRepo(t)
			dir, branch := repo, "main"
			if linked {
				branch = "task"
				dir = addTaskBranchWorktree(t, repo, branch)
			}
			hooks := testutil.CanonicalTempDir(t)
			runGit(t, repo, "config", "core.hooksPath", hooks)
			require.NoError(t, testguard.WriteExecutable(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\nprintf 'hook output\n' > hook.txt\ngit add hook.txt\n")))
			require.NoError(t, testguard.WriteExecutable(filepath.Join(hooks, "post-commit"), []byte("#!/bin/sh\nprintf 'post-commit output\n' > leftover.txt\n")))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature\n"), 0o644))
			parent := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
			commands := gitmeta.Commands{}
			ctx := t.Context()
			require.NoError(t, commands.StageAll(ctx, dir))
			staged, err := commands.IndexTree(ctx, dir)
			require.NoError(t, err)
			assert.Equal(t, "feature\n", runGit(t, dir, "show", staged+":feature.txt"))
			const subject = "feat: retain output"
			const message = subject + "\n\nKeep O'Brien, `code` and $variables."
			const action = "orpheus capture evidence"

			input := gitmeta.CheckoutIdentity{Commit: parent, Ref: "refs/heads/" + branch}
			committed, err := commands.CommitIndex(ctx, dir, input, message, action)
			require.NoError(t, err)

			head := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
			assert.NotEqual(t, parent, head)
			assert.Equal(t, head, committed)
			assert.Equal(t, "hook output\n", runGit(t, dir, "show", head+":hook.txt"))
			assert.Equal(t, "feature\n", runGit(t, dir, "show", head+":feature.txt"))
			assert.Equal(t, "post-commit output\n", readRevisionTestFile(t, dir, "leftover.txt"))
			assert.Equal(t, message, strings.TrimSpace(runGit(t, dir, "show", "-s", "--format=%B", head)))
			assert.Equal(t, "Orpheus Test <orpheus@example.com>\nOrpheus Test <orpheus@example.com>", strings.TrimSpace(runGit(t, dir, "show", "-s", "--format=%an <%ae>%n%cn <%ce>", head)))
			parents, err := commands.CommitParents(ctx, dir, head)
			require.NoError(t, err)
			assert.Equal(t, []string{parent}, parents)
			entry, err := commands.LatestReflogEntry(ctx, dir, "refs/heads/"+branch)
			require.NoError(t, err)
			assert.Equal(t, gitmeta.ReflogEntry{Commit: head, Action: action}, entry)

			// A bare branch-move message is not a commit action, even when
			// its text is exactly the expected action.
			runGit(t, dir, "update-ref", "--create-reflog", "-m", action, "refs/heads/manual", head)
			entry, err = commands.LatestReflogEntry(ctx, dir, "refs/heads/manual")
			require.NoError(t, err)
			assert.Equal(t, gitmeta.ReflogEntry{Commit: head}, entry)
		})
	}
}

func TestIntegrationAdapterContractRevisionCommitIndexHonorsHookAndSigningFailures(t *testing.T) {
	for _, signing := range []bool{false, true} {
		t.Run(map[bool]string{false: "hook rejection", true: "signing rejection"}[signing], func(t *testing.T) {
			dir := newGitRepo(t)
			hooks := testutil.CanonicalTempDir(t)
			runGit(t, dir, "config", "core.hooksPath", hooks)
			if signing {
				signer := filepath.Join(hooks, "signer")
				require.NoError(t, testguard.WriteExecutable(signer, []byte("#!/bin/sh\nprintf 'signer refused\n' >&2\nexit 1\n")))
				runGit(t, dir, "config", "commit.gpgSign", "true")
				runGit(t, dir, "config", "gpg.program", signer)
			} else {
				require.NoError(t, testguard.WriteExecutable(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\nprintf 'hook preserved\n' > hook-leftover.txt\nprintf 'hook refused\n' >&2\nexit 1\n")))
			}
			feature := filepath.Join(dir, "feature.txt")
			require.NoError(t, os.WriteFile(feature, []byte("feature\n"), 0o644))
			runGit(t, dir, "add", "feature.txt")
			before := runGit(t, dir, "rev-parse", "HEAD")

			input := gitmeta.CheckoutIdentity{Commit: strings.TrimSpace(before), Ref: "refs/heads/main"}
			committed, err := (gitmeta.Commands{}).CommitIndex(t.Context(), dir, input, "feat: ordinary policy", "test capture")
			assert.Empty(t, committed)

			require.Error(t, err)
			assert.Equal(t, before, runGit(t, dir, "rev-parse", "HEAD"))
			assert.Equal(t, "feature\n", runGit(t, dir, "show", ":feature.txt"))
			assertFileContent(t, feature, "feature\n")
			if !signing {
				assert.ErrorContains(t, err, "hook refused")
				assertFileContent(t, filepath.Join(dir, "hook-leftover.txt"), "hook preserved\n")
			}
		})
	}
}

func TestIntegrationAdapterContractRevisionRefsRetainObjectsAndRejectIndirectMatches(t *testing.T) {
	dir := newGitRepo(t)
	commitFile(t, dir, "feature.txt", "retained output\n", "implementation")
	tip := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	const ref = "refs/orpheus/revisions/task/0/1/output"
	commands := gitmeta.Commands{}
	ctx := t.Context()

	require.NoError(t, commands.CreateRef(ctx, dir, ref, tip))
	runGit(t, dir, "reset", "--hard", "HEAD^")
	runGit(t, dir, "reflog", "expire", "--expire=now", "--all")
	runGit(t, dir, "gc", "--prune=now")
	retained, err := commands.DirectRef(ctx, dir, ref)
	require.NoError(t, err)
	assert.Equal(t, tip, retained)
	assert.Equal(t, "retained output\n", runGit(t, dir, "show", tip+":feature.txt"))
	assert.Error(t, commands.CreateRef(ctx, dir, ref, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))), "create must not overwrite an existing retention ref")
	assert.Equal(t, tip, strings.TrimSpace(runGit(t, dir, "rev-parse", ref)))

	runGit(t, dir, "symbolic-ref", "refs/orpheus/symbolic", "refs/heads/main")
	_, err = commands.DirectRef(ctx, dir, "refs/orpheus/symbolic")
	assert.ErrorContains(t, err, "must directly retain")
	absent, err := commands.DirectRef(ctx, dir, strings.TrimSuffix(ref, "/output"))
	require.NoError(t, err)
	assert.Empty(t, absent, "a descendant ref is not an exact match")
}

func TestIntegrationAdapterContractRevisionCommandsDetectUnfinishedGitOperations(t *testing.T) {
	dir := newGitRepo(t)
	commands := gitmeta.Commands{}
	head := strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
	for _, operation := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		t.Run(operation, func(t *testing.T) {
			path := filepath.Join(dir, ".git", operation)
			require.NoError(t, os.WriteFile(path, []byte(head), 0o644))
			require.ErrorContains(t, commands.CheckNoOperation(t.Context(), dir), operation+" exists")
			assertFileContent(t, path, head)
			assert.Equal(t, head, strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD")))
			require.NoError(t, os.Remove(path))
		})
	}
	require.NoError(t, commands.CheckNoOperation(t.Context(), dir))
}

func readRevisionTestFile(t *testing.T, dir, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, path))
	require.NoError(t, err)
	return string(data)
}
