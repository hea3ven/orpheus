//go:build workflow

package cli_test

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/stretchr/testify/require"
)

// memoryWorktreeRepo shares refs and commits across virtual checkouts. Git adds
// a checkout at the requested path from the selected branch's commit.
type memoryWorktreeRepo struct {
	root            string
	commonDirs      map[string]string
	remotes         map[string]string
	originHeads     map[string]string
	refs            map[string]string
	commits         map[string]memoryCommit
	worktrees       map[string]*memoryWorktree
	pathModes       map[string]fs.FileMode
	afterNextCommit func(*memoryWorktree) error
}

func (f *taskWorkflowFixture) withMemoryWorktreeRepo(root string, originMain map[string]string) *memoryWorktreeRepo {
	initial := memoryObjectID(memoryTreeID(originMain) + "origin/main")
	repo := &memoryWorktreeRepo{
		root: root, remotes: map[string]string{"origin": "git@example.com:org/alpha.git"},
		originHeads: map[string]string{"main": initial},
		refs:        map[string]string{"refs/heads/main": initial}, commits: map[string]memoryCommit{initial: {files: maps.Clone(originMain)}},
		worktrees: make(map[string]*memoryWorktree),
	}
	repo.addCheckout(root, "main", initial)
	git := repo
	d := &f.options.Dependencies
	d.DispatchGit, d.OutputGit, d.AgentGit, d.ReviewCandidateGit = git, git, git, git
	f.wireWorktreeReview(git)
	f.withPRDelivery(repo)
	f.withWorktreeCleanup(repo)
	return repo
}

func (r *memoryWorktreeRepo) writeAfterNextCommit(path, contents string) {
	r.afterNextCommit = func(checkout *memoryWorktree) error {
		checkout.write(path, contents)
		return nil
	}
}

func (r *memoryWorktreeRepo) afterCommit(checkout *memoryWorktree) error {
	effect := r.afterNextCommit
	r.afterNextCommit = nil
	if effect != nil {
		return effect(checkout)
	}
	return nil
}

func (r *memoryWorktreeRepo) checkout(dir string) (*memoryWorktree, error) {
	if checkout, ok := r.worktrees[dir]; ok {
		return checkout, nil
	}
	return nil, fmt.Errorf("no fixture worktree at %q", dir)
}

func (f *taskWorkflowFixture) requireTaskWorktree(repo *memoryWorktreeRepo, taskID string) *memoryWorktree {
	f.t.Helper()
	_, dir := f.expectedTarget(taskID)
	checkout, err := repo.checkout(dir)
	require.NoError(f.t, err, "task %s has a prepared worktree", taskID)
	return checkout
}

func (*memoryWorktreeRepo) CanonicalPath(path string) (string, error) {
	return filepath.Clean(path), nil
}

func (r *memoryWorktreeRepo) WorktreeRoot(_ context.Context, dir string) (string, error) {
	if dir == r.root {
		return r.root, nil
	}
	_, err := r.checkout(dir)
	return dir, err
}

func (r *memoryWorktreeRepo) CommonDir(ctx context.Context, dir string) (string, error) {
	if _, err := r.WorktreeRoot(ctx, dir); err != nil {
		return "", err
	}
	if common := r.commonDirs[dir]; common != "" {
		return common, nil
	}
	return filepath.Join(r.root, ".git"), nil
}

func (*memoryWorktreeRepo) CheckRefFormat(context.Context, string, string) error { return nil }

func (r *memoryWorktreeRepo) RemoteURL(_ context.Context, dir, remote string) (string, error) {
	if dir != r.root && r.worktrees[dir] == nil {
		return "", fmt.Errorf("unknown fixture repository at %q", dir)
	}
	return r.remotes[remote], nil
}

func (r *memoryWorktreeRepo) LocalBranchExists(_ context.Context, dir, branch string) (bool, error) {
	if dir != r.root && r.worktrees[dir] == nil {
		return false, fmt.Errorf("unknown fixture repository at %q", dir)
	}
	return r.refs["refs/heads/"+branch] != "", nil
}

func (r *memoryWorktreeRepo) PathMode(path string) (fs.FileMode, error) {
	if mode, ok := r.pathModes[path]; ok {
		return mode, nil
	}
	if r.worktrees[path] != nil || r.root == path {
		return fs.ModeDir, nil
	}
	return 0, fs.ErrNotExist
}

func (r *memoryWorktreeRepo) CurrentBranch(_ context.Context, dir string) (string, error) {
	checkout, err := r.checkout(dir)
	if err != nil {
		return "", err
	}
	if checkout.branch == "" {
		return "", fmt.Errorf("HEAD is detached in %q", dir)
	}
	return checkout.branch, nil
}

func (r *memoryWorktreeRepo) HeadCommit(_ context.Context, dir string) (string, error) {
	checkout, err := r.checkout(dir)
	if err != nil {
		return "", err
	}
	return checkout.head, nil
}

func (r *memoryWorktreeRepo) FetchBranch(ctx context.Context, dir, branch string) error {
	found, err := r.FetchTaskBranch(ctx, dir, branch)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("origin has no branch %q", branch)
	}
	return nil
}

func (r *memoryWorktreeRepo) FetchTaskBranch(ctx context.Context, dir, branch string) (bool, error) {
	url, err := r.RemoteURL(ctx, dir, "origin")
	if err != nil {
		return false, err
	}
	if url == "" {
		return false, fmt.Errorf("no origin in %q", dir)
	}
	commit := r.originHeads[branch]
	if commit == "" {
		return false, nil
	}
	r.refs["refs/remotes/origin/"+branch] = commit
	return true, nil
}

func (r *memoryWorktreeRepo) VerifyRef(ctx context.Context, dir, ref string) error {
	_, err := r.RefCommit(ctx, dir, ref)
	return err
}

func (r *memoryWorktreeRepo) RefCommit(ctx context.Context, dir, ref string) (string, error) {
	if _, err := r.WorktreeRoot(ctx, dir); err != nil {
		return "", err
	}
	if _, ok := r.commits[ref]; ok {
		return ref, nil
	}
	commit, ok := r.refs[ref]
	if !ok {
		return "", fmt.Errorf("unknown fixture ref %q", ref)
	}
	return commit, nil
}

func (r *memoryWorktreeRepo) CreateBranch(ctx context.Context, dir, branch, startRef string) error {
	commit, err := r.RefCommit(ctx, dir, startRef)
	if err != nil {
		return err
	}
	ref := "refs/heads/" + branch
	if _, exists := r.refs[ref]; exists {
		return fmt.Errorf("branch %q already exists", branch)
	}
	r.refs[ref] = commit
	return nil
}

func (r *memoryWorktreeRepo) AddWorktree(ctx context.Context, dir, path, branch string) error {
	commit, err := r.RefCommit(ctx, dir, "refs/heads/"+branch)
	if err != nil {
		return err
	}
	if r.worktrees[path] != nil || path == r.root {
		return fmt.Errorf("worktree path %q already exists", path)
	}
	targetCommon, _ := r.CommonDir(ctx, dir)
	for otherPath, wt := range r.worktrees {
		otherCommon, _ := r.CommonDir(ctx, otherPath)
		if otherCommon == targetCommon && wt.branch == branch {
			return fmt.Errorf("branch %q is already checked out at %q", branch, otherPath)
		}
	}
	r.addCheckout(path, branch, commit)
	return nil
}

func (r *memoryWorktreeRepo) addCheckout(path, branch, commit string) {
	checkout := newMemoryWorktree(path, branch, commit, r.commits, r.refs)
	checkout.afterCommit = r.afterCommit
	r.worktrees[path] = checkout
}

func (r *memoryWorktreeRepo) HasWorkingTreeChanges(ctx context.Context, dir string) (bool, error) {
	checkout, err := r.checkout(dir)
	if err != nil {
		return false, err
	}
	return checkout.HasWorkingTreeChanges(ctx, dir)
}

func (r *memoryWorktreeRepo) CheckoutBranch(ctx context.Context, dir, branch string) error {
	checkout, err := r.checkout(dir)
	if err != nil {
		return err
	}
	commit, err := r.RefCommit(ctx, dir, "refs/heads/"+branch)
	if err != nil {
		return err
	}
	targetCommon, _ := r.CommonDir(ctx, dir)
	for otherPath, wt := range r.worktrees {
		otherCommon, _ := r.CommonDir(ctx, otherPath)
		if otherPath != dir && otherCommon == targetCommon && wt.branch == branch {
			return fmt.Errorf("branch %q is already checked out at %q", branch, otherPath)
		}
	}
	checkout.branch, checkout.head = branch, commit
	checkout.files, checkout.index = checkout.filesAt(commit), checkout.filesAt(commit)
	return nil
}

func (r *memoryWorktreeRepo) ObserveRemoteBranch(_ context.Context, _, branch string) (string, error) {
	commit := r.originHeads[branch]
	if commit == "" {
		return "", fmt.Errorf("origin has no branch %q", branch)
	}
	return commit, nil
}

func (r *memoryWorktreeRepo) ShortStatus(ctx context.Context, dir string) (string, error) {
	checkout, err := r.checkout(dir)
	if err != nil {
		return "", err
	}
	return checkout.shortStatus(ctx, dir)
}

func (r *memoryWorktreeRepo) Resolve(ctx context.Context, dir, ref string) (string, error) {
	return r.RefCommit(ctx, dir, ref)
}

func (r *memoryWorktreeRepo) Contains(ctx context.Context, dir, tip, ancestor string) (bool, error) {
	base, err := r.MergeBase(ctx, dir, tip, ancestor)
	return base == ancestor, err
}

func (r *memoryWorktreeRepo) PublicationDiff(ctx context.Context, dir, from, to string) (string, error) {
	files, err := r.DiffFiles(ctx, dir, from, to)
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	return strings.Join(paths, "\n"), err
}

// unavailablePreparation fails WorktreeRoot on DispatchGit without affecting Review's Git checks.
type unavailablePreparation struct {
	preparation.Git
	err error
}

func (g unavailablePreparation) WorktreeRoot(context.Context, string) (string, error) {
	return "", g.err
}

// minimalCheckoutOnlyGit permits only the minimal checkout checks used when
// resuming an established workflow (PathMode, WorktreeRoot, CurrentBranch) and
// explicitly denies every other preparation.Git method. Because it does not
// embed preparation.Git, any new method added to preparation.Git must also be
// explicitly denied here to compile.
type minimalCheckoutOnlyGit struct {
	checkout          preparation.ExistingCheckoutGit
	err               error
	pathModeCalls     int
	worktreeRootCalls int
	branchCalls       int
	inspectedDirs     []string
}

var _ preparation.Git = (*minimalCheckoutOnlyGit)(nil)

func (g *minimalCheckoutOnlyGit) PathMode(path string) (fs.FileMode, error) {
	g.pathModeCalls++
	g.inspectedDirs = append(g.inspectedDirs, path)
	return g.checkout.PathMode(path)
}

func (g *minimalCheckoutOnlyGit) WorktreeRoot(ctx context.Context, dir string) (string, error) {
	g.worktreeRootCalls++
	g.inspectedDirs = append(g.inspectedDirs, dir)
	return g.checkout.WorktreeRoot(ctx, dir)
}

func (g *minimalCheckoutOnlyGit) CurrentBranch(ctx context.Context, dir string) (string, error) {
	g.branchCalls++
	g.inspectedDirs = append(g.inspectedDirs, dir)
	return g.checkout.CurrentBranch(ctx, dir)
}

func (g *minimalCheckoutOnlyGit) CanonicalPath(string) (string, error)                 { return "", g.err }
func (g *minimalCheckoutOnlyGit) CheckRefFormat(context.Context, string, string) error { return g.err }
func (g *minimalCheckoutOnlyGit) RemoteURL(context.Context, string, string) (string, error) {
	return "", g.err
}
func (g *minimalCheckoutOnlyGit) LocalBranchExists(context.Context, string, string) (bool, error) {
	return false, g.err
}
func (g *minimalCheckoutOnlyGit) HeadCommit(context.Context, string) (string, error) {
	return "", g.err
}
func (g *minimalCheckoutOnlyGit) FetchBranch(context.Context, string, string) error { return g.err }
func (g *minimalCheckoutOnlyGit) FetchTaskBranch(context.Context, string, string) (bool, error) {
	return false, g.err
}
func (g *minimalCheckoutOnlyGit) VerifyRef(context.Context, string, string) error { return g.err }
func (g *minimalCheckoutOnlyGit) RefCommit(context.Context, string, string) (string, error) {
	return "", g.err
}
func (g *minimalCheckoutOnlyGit) CreateBranch(context.Context, string, string, string) error {
	return g.err
}
func (g *minimalCheckoutOnlyGit) CommonDir(context.Context, string) (string, error) { return "", g.err }
func (g *minimalCheckoutOnlyGit) AddWorktree(context.Context, string, string, string) error {
	return g.err
}
func (g *minimalCheckoutOnlyGit) CheckoutBranch(context.Context, string, string) error { return g.err }
func (g *minimalCheckoutOnlyGit) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	return false, g.err
}
func (g *minimalCheckoutOnlyGit) DirectRef(context.Context, string, string) (string, error) {
	return "", g.err
}
func (g *minimalCheckoutOnlyGit) CreateRef(context.Context, string, string, string) error {
	return g.err
}
func (g *minimalCheckoutOnlyGit) CommitTree(context.Context, string, string) (string, error) {
	return "", g.err
}
func (g *minimalCheckoutOnlyGit) CheckoutIdentity(context.Context, string) (gitmeta.CheckoutIdentity, error) {
	return gitmeta.CheckoutIdentity{}, g.err
}
