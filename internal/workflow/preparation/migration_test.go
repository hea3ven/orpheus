package preparation_test

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type resetRepository struct {
	preparation.ResetGit
	registration   gitmeta.Worktree
	partial        string
	head           gitmeta.CheckoutIdentity
	refs           map[string]string
	tree           string
	obstruction    error
	reset, cleaned bool
}

func (*resetRepository) CanonicalPath(path string) (string, error) { return path, nil }
func (*resetRepository) CommonDir(context.Context, string) (string, error) {
	return "/fixture/repo/.git", nil
}

func (*resetRepository) WorktreeRoot(_ context.Context, dir string) (string, error) {
	if dir != "/fixture/repo" {
		return "", gitmeta.ErrNotRepository
	}
	return dir, nil
}

func (g *resetRepository) PathMode(path string) (fs.FileMode, error) {
	if path == g.partial {
		return fs.ModeDir, nil
	}
	return 0, fs.ErrNotExist
}

func (g *resetRepository) Worktrees(context.Context, string) ([]gitmeta.Worktree, error) {
	return []gitmeta.Worktree{g.registration}, nil
}

func (*resetRepository) CheckRefFormat(context.Context, string, string) error { return nil }
func (*resetRepository) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	return false, nil
}

func (g *resetRepository) CheckRepoRootIgnoredObstructions(context.Context, string, string) error {
	return g.obstruction
}

func (g *resetRepository) CurrentBranch(context.Context, string) (string, error) {
	return strings.TrimPrefix(g.head.Ref, "refs/heads/"), nil
}

func (g *resetRepository) CheckoutIdentity(context.Context, string) (gitmeta.CheckoutIdentity, error) {
	return g.head, nil
}

func (g *resetRepository) DirectRef(_ context.Context, _, ref string) (string, error) {
	return g.refs[ref], nil
}

func (g *resetRepository) RefCommit(_ context.Context, _, ref string) (string, error) {
	return g.refs[ref], nil
}

func (g *resetRepository) CreateRef(_ context.Context, _, ref, id string) error {
	g.refs[ref] = id
	return nil
}

func (g *resetRepository) CommitTree(context.Context, string, string) (string, error) {
	return g.tree, nil
}

func (g *resetRepository) RemovePartialWorktree(_ context.Context, _, path string) error {
	if path != g.partial {
		return fs.ErrNotExist
	}
	g.partial = ""
	return nil
}

func (g *resetRepository) RemoveOwnedWorktreeRegistration(_ context.Context, common, path string) error {
	if common != "/fixture/repo/.git" || path != g.registration.Path {
		return fs.ErrNotExist
	}
	g.registration = gitmeta.Worktree{}
	return nil
}

func (g *resetRepository) CheckoutTaskBranchNoOverwriteIgnore(_ context.Context, _, branch string) error {
	g.head.Ref = "refs/heads/" + branch
	g.head.Commit = g.refs[g.head.Ref]
	return nil
}

func (g *resetRepository) ResetHard(_ context.Context, _, commit string) error {
	g.reset = true
	g.head.Commit = commit
	return nil
}

func (g *resetRepository) CleanFiles(context.Context, string) error {
	g.cleaned = true
	return nil
}

func TestSameModeResetRefusesWrongBranchBeforeDiscardingChanges(t *testing.T) {
	const dir = "/fixture/repo"
	const ref = "refs/orpheus/baselines/task/1"
	req := preparation.WorkflowResetRequest{
		RepoPath: dir, Directory: dir, Branch: "task", DefaultBranch: "main", Ref: ref,
		Target: revision.Record{Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40), RetainedRef: ref},
	}
	head := gitmeta.CheckoutIdentity{Commit: strings.Repeat("c", 40), Ref: "refs/heads/operator"}
	g := &resetRepository{head: head, tree: req.Target.Tree, refs: map[string]string{ref: req.Target.Commit}}

	err := preparation.ApplyWorkflowReset(t.Context(), g, req)

	require.ErrorContains(t, err, "operator")
	assert.Equal(t, head, g.head)
	assert.False(t, g.reset, "must not reset the wrong branch or its index")
	assert.False(t, g.cleaned, "must not discard untracked files")
}

func TestResetRetryOnlyRemovesMatchingInterruptedWorktree(t *testing.T) {
	const dir = "/fixture/partial"
	const ref = "refs/orpheus/baselines/task/1"
	target := revision.Record{Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40), RetainedRef: ref}
	previous := strings.Repeat("c", 40)
	req := preparation.WorkflowResetRequest{
		Directory: dir, RepoPath: "/fixture/repo", TargetDirectory: "/fixture/repo",
		Branch: "task", DefaultBranch: "main", Ref: ref, Target: target, RetainCommits: []string{previous},
	}
	for _, partial := range []string{"", dir} {
		t.Run(map[bool]string{true: "partial directory", false: "absent directory"}[partial != ""], func(t *testing.T) {
			head := gitmeta.CheckoutIdentity{Commit: previous, Ref: "refs/heads/main"}
			reg := gitmeta.Worktree{Path: dir, Branch: "task", Head: target.Commit}
			g := &resetRepository{registration: reg, head: head, partial: partial, tree: target.Tree, refs: map[string]string{"refs/heads/task": target.Commit}}
			g.registration.Head = previous
			require.ErrorContains(t, preparation.ApplyWorkflowReset(t.Context(), g, req), "expected recorded reset target")
			assert.Equal(t, partial, g.partial)
			assert.Equal(t, previous, g.registration.Head)

			g.registration = reg
			g.obstruction = errors.New("ignored operator file")
			require.ErrorIs(t, preparation.ApplyWorkflowReset(t.Context(), g, req), g.obstruction)
			assert.Equal(t, reg, g.registration)
			assert.Equal(t, partial, g.partial)
			assert.Equal(t, head, g.head)

			g.obstruction = nil
			require.NoError(t, preparation.ApplyWorkflowReset(t.Context(), g, req))
			assert.Empty(t, g.partial)
			assert.Empty(t, g.registration)
			assert.Equal(t, gitmeta.CheckoutIdentity{Commit: target.Commit, Ref: "refs/heads/task"}, g.head)
			assert.Equal(t, map[string]string{
				"refs/heads/task":            target.Commit,
				ref:                          target.Commit,
				ref + "-history/" + previous: previous,
			}, g.refs, "retain public history without recreating released private refs")
		})
	}
}
