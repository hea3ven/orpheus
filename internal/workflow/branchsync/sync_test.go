package branchsync_test

import (
	"context"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An eligibility or verification check must not attempt a rollback.
type conflictFacts struct {
	branchsync.RecoveryGit
	head, mergeSource, remote string
	dirtyDir                  string
}

func (conflictFacts) CanonicalPath(path string) (string, error)                  { return path, nil }
func (conflictFacts) WorktreeRoot(_ context.Context, dir string) (string, error) { return dir, nil }
func (conflictFacts) CheckRefFormat(context.Context, string, string) error       { return nil }
func (conflictFacts) RemoteURL(context.Context, string, string) (string, error) {
	return "origin.git", nil
}

func (conflictFacts) CommonDir(context.Context, string) (string, error) {
	return "/fixture/repo/.git", nil
}

func (conflictFacts) CurrentBranch(context.Context, string) (string, error) { return "task", nil }
func (g conflictFacts) HeadCommit(context.Context, string) (string, error)  { return g.head, nil }
func (g conflictFacts) HasWorkingTreeChanges(_ context.Context, dir string) (bool, error) {
	return dir == g.dirtyDir, nil
}

func (g conflictFacts) MergeActive(context.Context, string) bool        { return g.mergeSource != "" }
func (conflictFacts) FetchBranch(context.Context, string, string) error { return nil }
func (g conflictFacts) ResolveRef(_ context.Context, _, ref string) (string, error) {
	switch ref {
	case "MERGE_HEAD":
		return g.mergeSource, nil
	case "refs/remotes/origin/task":
		return g.remote, nil
	default:
		panic("unexpected ref: " + ref)
	}
}

func TestConflictRollbackDistinguishesOwnedMergeFromRestoredCheckpoint(t *testing.T) {
	ctx := t.Context()
	opts := branchsync.TaskBranchSyncOptions{RepoPath: "/fixture/repo", Worktree: "/fixture/task", Branch: "task", DefaultBranch: "main"}
	checkpoint := branchsync.TaskBranchConflictCheckpoint{LocalHead: "local", RemoteHead: "remote", MergeSource: "source"}
	g := conflictFacts{head: "local", remote: "remote", mergeSource: "other"}
	eligible := func(completed string) error {
		return branchsync.InspectTaskBranchConflictRollbackEligibility(ctx, g, opts, checkpoint, completed)
	}
	verify := func() error { return branchsync.VerifyTaskBranchConflictRollback(ctx, g, opts, checkpoint) }
	require.ErrorContains(t, eligible(""), "merge source")
	g.mergeSource = "source"
	require.NoError(t, eligible(""))
	assert.ErrorContains(t, verify(), "merge state remains")

	g.mergeSource = ""
	g.head = "merge"
	require.ErrorContains(t, eligible("other"), "local completed head")
	g.dirtyDir = opts.Worktree
	require.ErrorContains(t, eligible("merge"), "uncommitted changes")
	g.dirtyDir = ""
	require.NoError(t, eligible("merge"))
	assert.ErrorContains(t, verify(), "checkpoint head")

	g.head = "local"
	g.remote = "advanced"
	assert.ErrorContains(t, verify(), "remote task branch changed")
	g.remote = "remote"
	require.NoError(t, verify())
}

type localSyncFacts struct {
	conflictFacts
	fetched string
	merges  int
}

func (g *localSyncFacts) VerifyRef(context.Context, string, string) error { return nil }
func (g *localSyncFacts) Resolve(context.Context, string, string) (string, error) {
	return g.fetched, nil
}
func (g *localSyncFacts) Contains(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (g *localSyncFacts) CheckMerge(context.Context, string, string) error {
	panic("unexpected preflight")
}
func (g *localSyncFacts) UnmergedFiles(context.Context, string) ([]string, error) {
	panic("unexpected conflicts")
}
func (g *localSyncFacts) Merge(context.Context, string, string, gitmeta.CheckoutIdentity) (string, error) {
	g.merges++
	return g.head, nil
}

func TestLocalSyncRequiresBothCleanCheckoutsAndRecordedDestination(t *testing.T) {
	opts := branchsync.TaskBranchSyncOptions{RepoPath: "/fixture/repo", Worktree: "/fixture/task", Branch: "task", DefaultBranch: "main"}
	g := &localSyncFacts{conflictFacts: conflictFacts{head: "task tip", dirtyDir: opts.RepoPath}, fetched: "destination"}
	_, err := branchsync.BeginLocalTaskBranchSync(t.Context(), g, opts, "destination")
	require.ErrorContains(t, err, "uncommitted")
	assert.Zero(t, g.merges)
	g.dirtyDir = ""
	g.fetched = "advanced"
	_, err = branchsync.BeginLocalTaskBranchSync(t.Context(), g, opts, "destination")
	require.ErrorContains(t, err, "destination advanced")
	assert.Zero(t, g.merges)
}
