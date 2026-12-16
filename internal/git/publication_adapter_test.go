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

func TestIntegrationAdapterContractPublicationCommitAndPushPreserveMessageAndRemoteRef(t *testing.T) {
	for _, branch := range []string{"main", "orpheus/op-publish"} {
		t.Run(branch, func(t *testing.T) {
			repo := newGitRepoWithLocalOrigin(t)
			if branch != "main" {
				runGit(t, repo, "checkout", "-b", branch)
			}
			parent := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
			origin := strings.TrimSpace(runGit(t, repo, "remote", "get-url", "origin"))
			message := "feat: preserve publication text\n\nKeep `code`, $variables and apostrophes: O'Brien.\n\nSecond paragraph."
			require.NoError(t, os.WriteFile(filepath.Join(repo, "reviewed.txt"), []byte("reviewed\n"), 0o644))
			ctx := context.Background()

			commands := gitmeta.Commands{}
			require.NoError(t, commands.StageAll(ctx, repo))
			require.NoError(t, commands.CommitPublicationIndex(ctx, repo, message))
			commit, err := commands.HeadCommit(ctx, repo)
			require.NoError(t, err)
			if branch == "main" {
				err = commands.PushExactCommit(ctx, repo, branch, commit)
			} else {
				err = commands.PushTaskBranch(ctx, repo, branch)
			}
			require.NoError(t, err)

			assert.Equal(t, message, strings.TrimSpace(runGit(t, repo, "log", "-1", "--format=%B")))
			assert.Equal(t, commit, strings.TrimSpace(runGit(t, origin, "rev-parse", "refs/heads/"+branch)))
			assert.Empty(t, strings.TrimSpace(runGit(t, repo, "status", "--porcelain=v1")))
			parents, err := commands.CommitParents(ctx, repo, commit)
			require.NoError(t, err)
			assert.Equal(t, []string{parent}, parents)
			if branch != "main" {
				assert.Equal(t, "origin/"+branch, strings.TrimSpace(runGit(t, repo, "rev-parse", "--abbrev-ref", "@{upstream}")))
				assert.Equal(t, parent, strings.TrimSpace(runGit(t, origin, "rev-parse", "refs/heads/main")))
			}
		})
	}
}

func TestIntegrationAdapterContractPublicationPushReportsUnavailableOriginWithoutChangingCommit(t *testing.T) {
	for _, branch := range []string{"main", "orpheus/op-publish"} {
		t.Run(branch, func(t *testing.T) {
			repo := newGitRepoWithLocalOrigin(t)
			if branch != "main" {
				runGit(t, repo, "checkout", "-b", branch)
			}
			commitFile(t, repo, "reviewed.txt", "reviewed\n", "Reviewed publication")
			commit := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
			runGit(t, repo, "remote", "set-url", "origin", filepath.Join(repo, "missing-origin.git"))

			commands := gitmeta.Commands{}
			var err error
			if branch == "main" {
				err = commands.PushExactCommit(context.Background(), repo, branch, commit)
			} else {
				err = commands.PushTaskBranch(context.Background(), repo, branch)
			}

			require.ErrorContains(t, err, "origin")
			if branch == "main" {
				assert.ErrorContains(t, err, "push authorized commit")
			} else {
				assert.ErrorContains(t, err, "push task branch")
			}
			assert.Equal(t, commit, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")))
		})
	}
}

func TestIntegrationAdapterContractAuthorizedPushPinsSourceDespiteLocalRefChange(t *testing.T) {
	repo := newGitRepoWithLocalOrigin(t)
	origin := strings.TrimSpace(runGit(t, repo, "remote", "get-url", "origin"))
	branch := "orpheus/op-pin"
	runGit(t, repo, "checkout", "-b", branch)
	baseline := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	commitFile(t, repo, "selected.txt", "authorized input\n", "selected publication input")
	selected := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	commitFile(t, repo, "later.txt", "not authorized yet\n", "later operator input")
	later := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
	runGit(t, repo, "reset", "--hard", selected)
	hooks := testutil.CanonicalTempDir(t)
	runGit(t, repo, "config", "core.hooksPath", hooks)
	require.NoError(t, testguard.WriteExecutable(filepath.Join(hooks, "pre-push"), []byte("#!/bin/sh\ngit update-ref refs/heads/"+branch+" "+later+"\n")))

	commands := gitmeta.Commands{}
	require.NoError(t, commands.PushNewPublicBranch(t.Context(), repo, branch, selected))
	assert.Equal(t, selected, strings.TrimSpace(runGit(t, origin, "rev-parse", "refs/heads/"+branch)), "the hook must not substitute newer code for the authorized source")
	assert.Equal(t, later, strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD")), "normal hooks ran without being bypassed")
	require.Error(t, commands.PushNewPublicBranch(t.Context(), repo, branch, baseline))
	assert.Equal(t, selected, strings.TrimSpace(runGit(t, origin, "rev-parse", "refs/heads/"+branch)), "the creation lease must not overwrite remote history")
}
