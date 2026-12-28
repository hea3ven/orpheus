//go:build adapter

package tasktarget_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Discovery must reconcile actual directory names with independent Git
// registrations. The Git adapter tests own parsing those registrations.
type inventoryFacts struct {
	tasktarget.Disk
	trees                []gitmeta.Worktree
	repo, branch, common string
	removals             []string
}

func (g *inventoryFacts) Worktrees(context.Context, string) ([]gitmeta.Worktree, error) {
	return g.trees, nil
}

func (g *inventoryFacts) WorktreeRoot(_ context.Context, path string) (string, error) {
	if path != g.repo && g.branch == "" {
		return "", gitmeta.ErrNotRepository
	}
	return path, nil
}

func (g *inventoryFacts) CurrentBranch(context.Context, string) (string, error) { return g.branch, nil }
func (g *inventoryFacts) CommonDir(_ context.Context, path string) (string, error) {
	if path == g.repo {
		return "repo.git", nil
	}
	return g.common, nil
}

func (g *inventoryFacts) RemoveWorktree(_ context.Context, _, path string) error {
	g.removals = append(g.removals, path)
	if err := os.Remove(path); err != nil {
		return err
	}
	return errors.New("administrative cleanup failed")
}

func inventoryFixture(t *testing.T) (tasktarget.TaskWorktreeOptions, string, *inventoryFacts) {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	repo := filepath.Join(root, "repo")
	require.NoError(t, os.Mkdir(repo, 0o755))
	opts := tasktarget.TaskWorktreeOptions{RepoID: "alpha", RepoPath: repo, DefaultBranch: "main", Paths: paths}
	dir, err := paths.DataPath("repos/alpha/worktrees")
	require.NoError(t, err)
	return opts, dir, &inventoryFacts{repo: repo, common: "repo.git"}
}

func TestIntegrationAdapterContractInventoryRetainsMissingRegistrationsAfterPartialRemoval(t *testing.T) {
	ctx := t.Context()
	opts, root, g := inventoryFixture(t)
	found, err := tasktarget.DiscoverRepositoryWorktrees(ctx, g, opts)
	require.NoError(t, err)
	assert.Empty(t, found)
	orphan := filepath.Join(root, "orphan")
	require.NoError(t, os.MkdirAll(orphan, 0o755))
	g.branch = "custom/orphan"
	g.trees = []gitmeta.Worktree{
		{Path: orphan, Branch: g.branch},
		{Path: filepath.Join(root, "missing"), Branch: "custom/missing"},
		{Path: g.repo, Branch: "main"},
	}
	found, err = tasktarget.DiscoverRepositoryWorktrees(ctx, g, opts)
	require.NoError(t, err)
	require.Len(t, found, 2)
	assert.Equal(t, "missing", found[0].TaskID)
	assert.Equal(t, "custom/missing", found[0].Branch)
	assert.Equal(t, "orphan", found[1].TaskID)
	assert.Equal(t, "custom/orphan", found[1].Branch)

	removal := tasktarget.RemoveClosedTaskWorktree(ctx, g, found[1])
	assert.Equal(t, tasktarget.ClosedTaskWorktreeFailed, removal.Outcome)
	assert.Contains(t, removal.Reason, "administrative cleanup failed")
	require.NoDirExists(t, orphan)
	retry := tasktarget.RemoveClosedTaskWorktree(ctx, g, found[1])
	assert.Equal(t, tasktarget.ClosedTaskWorktreeFailed, retry.Outcome)
	assert.Contains(t, retry.Reason, "still registers")
	g.trees = g.trees[1:]
	assert.Equal(t, tasktarget.ClosedTaskWorktreeAbsent, tasktarget.RemoveClosedTaskWorktree(ctx, g, found[1]).Outcome)
	assert.Equal(t, []string{orphan}, g.removals)
	remaining, err := tasktarget.DiscoverRepositoryWorktrees(ctx, g, opts)
	require.NoError(t, err)
	assert.Equal(t, found[:1], remaining)
}

func TestIntegrationAdapterContractInventoryRefusesAmbiguousPathsAndUnsafeRemoval(t *testing.T) {
	for _, kind := range []string{"symlinked root", "unexpected layout", "padded registration", "padded directory", "unregistered", "foreign", "wrong branch", "locked"} {
		t.Run(kind, func(t *testing.T) {
			opts, root, g := inventoryFixture(t)
			require.NoError(t, os.MkdirAll(filepath.Dir(root), 0o755))
			path := filepath.Join(root, "unsafe")
			if kind == "unexpected layout" {
				path = filepath.Join(filepath.Dir(root), "elsewhere")
			}
			if kind == "padded registration" || kind == "padded directory" {
				path = filepath.Join(root, " unsafe ")
			}
			if kind == "symlinked root" {
				require.NoError(t, os.Symlink(testutil.CanonicalTempDir(t), root))
			}
			require.NoError(t, os.MkdirAll(path, 0o755))
			file := filepath.Join(path, "keep")
			require.NoError(t, os.WriteFile(file, []byte("operator data"), 0o644))
			g.branch = "orpheus/unsafe"
			switch kind {
			case "unregistered", "padded directory":
				g.branch = ""
			case "foreign":
				g.common = "foreign.git"
			default:
				g.trees = []gitmeta.Worktree{{Path: path, Branch: g.branch, Locked: kind == "locked", LockReason: "operator repair"}}
				if kind == "wrong branch" {
					g.branch = "other"
				}
			}
			found, err := tasktarget.DiscoverRepositoryWorktrees(t.Context(), g, opts)
			switch kind {
			case "unregistered", "foreign", "wrong branch", "locked":
				require.NoError(t, err)
				require.Len(t, found, 1)
				result := tasktarget.RemoveClosedTaskWorktree(t.Context(), g, found[0])
				assert.Equal(t, tasktarget.ClosedTaskWorktreeUnsafe, result.Outcome)
				if kind == "locked" {
					assert.Contains(t, result.Reason, "operator repair")
				}
			default:
				require.Error(t, err)
				assert.Nil(t, found)
				if kind == "padded registration" || kind == "padded directory" {
					assert.ErrorContains(t, err, path)
					assert.ErrorContains(t, err, "before retrying removal")
				}
			}
			assert.Empty(t, g.removals)
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			assert.Equal(t, "operator data", string(data))
		})
	}
}
