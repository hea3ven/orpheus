package preparation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

type TaskWorktreeLifecycle string

const (
	TaskWorktreeLifecycleCreated           TaskWorktreeLifecycle = "created"
	TaskWorktreeLifecycleReused            TaskWorktreeLifecycle = "reused"
	TaskWorktreeLifecycleRecreated         TaskWorktreeLifecycle = "recreated"
	TaskWorktreeLifecycleTaskBranchCreated TaskWorktreeLifecycle = "task_branch_created"
)

type SetupOptions struct {
	tasktarget.TaskWorktreeOptions
	// OwnedContext permits reuse of a recorded task branch without refreshing it.
	// The caller must establish matching task and directory ownership.
	OwnedContext bool
	// A task-only attempt must not recreate shared Git registrations.
	reuseOnly bool
}

var errWorktreeMissing = errors.New("dedicated checkout requires creation")

// Setup is the backend-neutral result of preparing a task execution target.
type Setup struct {
	Branch       string
	WorktreePath string
	Lifecycle    TaskWorktreeLifecycle
	// StartingCommit is the checkout HEAD until baseline preparation replaces
	// it with the original workflow baseline.
	StartingCommit string
	StartingTree   string
	CheckpointRef  string
}

// PreparedCheckoutProbe identifies a task's candidate checkout locations and
// owned baseline retention ref to check whether preparation already touched Git.
type PreparedCheckoutProbe struct {
	RepoPath     string
	WorktreePath string
	Branch       string
	BaselineRef  string
}

// HasPreparedTaskCheckout checks for an existing prepared checkout
// or retained baseline using the supplied Git and path effects.
func HasPreparedTaskCheckout(ctx context.Context, commands ProbeGit, probe PreparedCheckoutProbe) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	repoPath := strings.TrimSpace(probe.RepoPath)
	if ref := strings.TrimSpace(probe.BaselineRef); ref != "" {
		if err := commands.VerifyRef(ctx, repoPath, ref); err == nil {
			return true, nil
		} else if ctx.Err() != nil {
			return false, ctx.Err()
		}
	}
	branch := strings.TrimSpace(probe.Branch)
	if branch == "" {
		return false, nil
	}
	if wt := strings.TrimSpace(probe.WorktreePath); wt != "" {
		ok, err := hasPreparedTaskWorktree(ctx, commands, repoPath, wt, branch)
		if err != nil || ok {
			return ok, err
		}
	}
	if current, err := commands.CurrentBranch(ctx, repoPath); err == nil && current == branch {
		return true, nil
	} else if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return false, nil
}

func hasPreparedTaskWorktree(ctx context.Context, commands ProbeGit, repoPath, wt, branch string) (bool, error) {
	mode, err := commands.PathMode(wt)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !mode.IsDir() {
		return false, nil
	}
	canonicalWT, err := commands.CanonicalPath(wt)
	if err != nil {
		return false, err
	}
	repoCommonDir, err := commands.CommonDir(ctx, repoPath)
	if err != nil {
		return false, ctx.Err()
	}
	if err := tasktarget.CheckWorktree(ctx, commands, canonicalWT, branch, repoCommonDir); err != nil {
		return false, ctx.Err()
	}
	return true, nil
}

// SetupTaskWorktree prepares or reuses the deterministic branch and worktree for a task.
//
// The setup is intentionally conservative: it creates the expected branch only when it
// does not already exist, reuses an existing matching worktree, and refuses existing
// paths or Git state that do not match the deterministic task plan.
func SetupTaskWorktree(ctx context.Context, opts SetupOptions, commands WorktreeCommands) (Setup, error) {
	plan, err := tasktarget.ExpectedTaskWorktree(opts.TaskWorktreeOptions)
	if err != nil {
		return Setup{}, err
	}
	result := Setup{
		Branch:       plan.Branch,
		WorktreePath: plan.WorktreePath,
	}

	repoRoot, repoCommonDir, err := validateTaskWorktreeRepo(ctx, commands, plan)
	if err != nil {
		return Setup{}, err
	}

	branchExists, err := commands.LocalBranchExists(ctx, repoRoot, plan.Branch)
	if err != nil {
		return Setup{}, fmt.Errorf("prepare task worktree %s: %w", plan.TaskID, err)
	}

	pathExists, err := tasktarget.CheckPath(commands, plan.WorktreePath)
	if err != nil {
		return Setup{}, fmt.Errorf("prepare task worktree %s: %w", plan.TaskID, err)
	}
	if opts.reuseOnly && !pathExists {
		return Setup{}, errWorktreeMissing
	}
	if branchExists && !opts.OwnedContext {
		remoteRef, err := tasktarget.FetchDefaultBranchRef(ctx, commands, repoRoot, plan.DefaultBranch)
		if err != nil {
			return Setup{}, err
		}
		if err := checkInitialTaskBranch(ctx, commands, repoRoot, plan.Branch, remoteRef); err != nil {
			return Setup{}, err
		}
	}
	if pathExists {
		if err := tasktarget.CheckWorktree(ctx, commands, plan.WorktreePath, plan.Branch, repoCommonDir); err != nil {
			return Setup{}, fmt.Errorf("prepare task worktree %s: %w", plan.TaskID, err)
		}
		result.Lifecycle = TaskWorktreeLifecycleReused
		return observePreparedTaskContext(ctx, commands, result)
	}
	if branchExists {
		if err := commands.AddWorktree(ctx, repoRoot, plan.WorktreePath, plan.Branch); err != nil {
			return Setup{}, fmt.Errorf("prepare task worktree %s: %w", plan.TaskID, err)
		}
		result.Lifecycle = TaskWorktreeLifecycleRecreated
		return observePreparedTaskContext(ctx, commands, result)
	}

	if err := createTaskWorktree(ctx, commands, repoRoot, plan); err != nil {
		return Setup{}, fmt.Errorf("prepare task worktree %s: %w", plan.TaskID, err)
	}

	result.Lifecycle = TaskWorktreeLifecycleCreated
	return observePreparedTaskContext(ctx, commands, result)
}

// SetupRepoRootTaskBranch prepares the registered repo root on the deterministic task branch.
//
// Initial setup requires a clean checkout.
func SetupRepoRootTaskBranch(ctx context.Context, opts SetupOptions, commands RepoRootCommands) (Setup, error) {
	plan, err := tasktarget.ExpectedTaskWorktree(opts.TaskWorktreeOptions)
	if err != nil {
		return Setup{}, err
	}
	result := Setup{
		Branch:       plan.Branch,
		WorktreePath: plan.RepoPath,
		Lifecycle:    TaskWorktreeLifecycleReused,
	}

	repoRoot, err := validateRepoRootTaskBranchRun(ctx, commands, plan)
	if err != nil {
		return Setup{}, err
	}
	current, err := commands.CurrentBranch(ctx, repoRoot)
	if err != nil {
		return Setup{}, err
	}
	if current != plan.DefaultBranch && current != plan.Branch {
		return Setup{}, fmt.Errorf("repo root is on unrelated branch %q; expected default branch %q or task branch %q", current, plan.DefaultBranch, plan.Branch)
	}
	if opts.OwnedContext {
		if err := checkCurrentBranch(ctx, commands, repoRoot, plan.Branch, "task branch"); err != nil {
			return Setup{}, fmt.Errorf("prepare repo-root task branch run %s: %w", plan.TaskID, err)
		}
		return observePreparedTaskContext(ctx, commands, result)
	}
	remoteRef, err := tasktarget.FetchDefaultBranchRef(ctx, commands, repoRoot, plan.DefaultBranch)
	if err != nil {
		return Setup{}, fmt.Errorf("prepare repo-root task branch run %s: %w", plan.TaskID, err)
	}
	if err := checkInitialTaskBranch(ctx, commands, repoRoot, plan.Branch, remoteRef); err != nil {
		return Setup{}, err
	}
	branchCreated, err := ensureRepoRootOnTaskBranch(ctx, commands, repoRoot, plan.Branch, remoteRef)
	if err != nil {
		return Setup{}, fmt.Errorf("prepare repo-root task branch run %s: %w", plan.TaskID, err)
	}
	if err := revisions.RequireClean(ctx, commands, repoRoot, "with --repo-root"); err != nil {
		return Setup{}, fmt.Errorf("prepare repo-root task branch run %s: %w", plan.TaskID, err)
	}
	if branchCreated {
		result.Lifecycle = TaskWorktreeLifecycleTaskBranchCreated
	}

	return observePreparedTaskContext(ctx, commands, result)
}

func validateTaskWorktreeRepo(ctx context.Context, commands WorktreeCommands, plan tasktarget.Plan) (string, string, error) {
	repoRoot, err := commands.WorktreeRoot(ctx, plan.RepoPath)
	if err != nil {
		return "", "", fmt.Errorf(
			"prepare task worktree %s for repo %s (%s): inspect registered repo root %q: %w",
			plan.TaskID,
			plan.RepoID,
			plan.RepoName,
			plan.RepoPath,
			err,
		)
	}
	if repoRoot != plan.RepoPath {
		return "", "", fmt.Errorf(
			"prepare task worktree %s for repo %s (%s): registered repo path %q resolves to Git root %q; register the repository root before running tasks",
			plan.TaskID,
			plan.RepoID,
			plan.RepoName,
			plan.RepoPath,
			repoRoot,
		)
	}

	if err := gitmeta.CheckBranchRef(ctx, commands, repoRoot, "task branch", plan.Branch); err != nil {
		return "", "", fmt.Errorf("prepare task worktree %s: %w", plan.TaskID, err)
	}
	if err := gitmeta.CheckBranchRef(ctx, commands, repoRoot, "default branch", plan.DefaultBranch); err != nil {
		return "", "", fmt.Errorf("prepare task worktree %s: %w", plan.TaskID, err)
	}

	repoCommonDir, err := commands.CommonDir(ctx, repoRoot)
	if err != nil {
		return "", "", fmt.Errorf(
			"prepare task worktree %s for repo %s (%s): inspect registered repo common Git dir: %w",
			plan.TaskID,
			plan.RepoID,
			plan.RepoName,
			err,
		)
	}
	if err := tasktarget.CheckOrigin(ctx, commands, repoRoot, "deterministic task worktrees"); err != nil {
		return "", "", fmt.Errorf(
			"prepare task worktree %s for repo %s (%s): %w",
			plan.TaskID,
			plan.RepoID,
			plan.RepoName,
			err,
		)
	}
	return repoRoot, repoCommonDir, nil
}

func createTaskWorktree(ctx context.Context, commands WorktreeCommands, repoRoot string, plan tasktarget.Plan) error {
	remoteRef, err := tasktarget.FetchDefaultBranchRef(ctx, commands, repoRoot, plan.DefaultBranch)
	if err != nil {
		return err
	}
	if err := checkInitialTaskBranch(ctx, commands, repoRoot, plan.Branch, remoteRef); err != nil {
		return err
	}
	if err := commands.CreateBranch(ctx, repoRoot, plan.Branch, remoteRef); err != nil {
		return err
	}
	return commands.AddWorktree(ctx, repoRoot, plan.WorktreePath, plan.Branch)
}

func validateRepoRootTaskBranchRun(ctx context.Context, commands RepoRootCommands, plan tasktarget.Plan) (string, error) {
	repoRoot, err := commands.WorktreeRoot(ctx, plan.RepoPath)
	if err != nil {
		return "", fmt.Errorf(
			"prepare repo-root task branch run %s for repo %s (%s): inspect registered repo root %q: %w",
			plan.TaskID,
			plan.RepoID,
			plan.RepoName,
			plan.RepoPath,
			err,
		)
	}
	if repoRoot != plan.RepoPath {
		return "", fmt.Errorf(
			"prepare repo-root task branch run %s for repo %s (%s): registered repo path %q resolves to Git root %q; register the repository root before running tasks",
			plan.TaskID,
			plan.RepoID,
			plan.RepoName,
			plan.RepoPath,
			repoRoot,
		)
	}

	if err := gitmeta.CheckBranchRef(ctx, commands, repoRoot, "task branch", plan.Branch); err != nil {
		return "", fmt.Errorf("prepare repo-root task branch run %s: %w", plan.TaskID, err)
	}
	if err := gitmeta.CheckBranchRef(ctx, commands, repoRoot, "default branch", plan.DefaultBranch); err != nil {
		return "", fmt.Errorf("prepare repo-root task branch run %s: %w", plan.TaskID, err)
	}
	if err := tasktarget.CheckOrigin(ctx, commands, repoRoot, "repo-root task branch runs"); err != nil {
		return "", fmt.Errorf(
			"prepare repo-root task branch run %s for repo %s (%s): %w",
			plan.TaskID,
			plan.RepoID,
			plan.RepoName,
			err,
		)
	}
	if err := revisions.RequireClean(ctx, commands, repoRoot, "with --repo-root"); err != nil {
		return "", fmt.Errorf(
			"prepare repo-root task branch run %s for repo %s (%s): %w",
			plan.TaskID,
			plan.RepoID,
			plan.RepoName,
			err,
		)
	}
	return repoRoot, nil
}

func checkCurrentBranch(ctx context.Context, commands taskCheckoutCommands, repoRoot, expected, label string) error {
	current, err := commands.CurrentBranch(ctx, repoRoot)
	if err != nil {
		return fmt.Errorf("verify current %s checkout: %w", label, err)
	}
	if current != expected {
		return fmt.Errorf("repo root is on branch %q; expected %s %q", current, label, expected)
	}
	return nil
}

func ensureRepoRootOnTaskBranch(ctx context.Context, commands RepoRootCommands, repoRoot string, branch string, startPoint string) (bool, error) {
	current, currentErr := commands.CurrentBranch(ctx, repoRoot)
	if currentErr == nil && current == branch {
		return false, nil
	}

	branchExists, err := commands.LocalBranchExists(ctx, repoRoot, branch)
	if err != nil {
		return false, err
	}
	branchCreated := false
	if !branchExists {
		if err := commands.CreateBranch(ctx, repoRoot, branch, startPoint); err != nil {
			return false, err
		}
		branchCreated = true
	}

	if err := commands.CheckoutBranch(ctx, repoRoot, branch); err != nil {
		if currentErr != nil {
			return false, fmt.Errorf(
				"switch to task branch %q (current branch could not be read: %w): %w",
				branch,
				currentErr,
				err,
			)
		}
		return false, fmt.Errorf("switch to task branch %q: %w", branch, err)
	}

	current, err = commands.CurrentBranch(ctx, repoRoot)
	if err != nil {
		return false, fmt.Errorf("verify task branch checkout: %w", err)
	}
	if current != branch {
		return false, fmt.Errorf(
			"repo root is on branch %q after checkout; expected task branch %q",
			current,
			branch,
		)
	}
	return branchCreated, nil
}

func observePreparedTaskContext(ctx context.Context, commands taskCheckoutCommands, result Setup) (Setup, error) {
	commit, err := commands.HeadCommit(ctx, result.WorktreePath)
	if err != nil {
		return Setup{}, fmt.Errorf("inspect prepared task starting commit: %w", err)
	}
	result.StartingCommit = commit
	return result, nil
}

// checkInitialTaskBranch refuses unrelated history before changing a checkout.
// A matching ref is safe to reuse after a partial setup with no run history.
func checkInitialTaskBranch(ctx context.Context, commands taskCheckoutCommands, repoRoot, branch, startPoint string) error {
	local, err := commands.LocalBranchExists(ctx, repoRoot, branch)
	if err != nil {
		return err
	}
	remote, err := commands.FetchTaskBranch(ctx, repoRoot, branch)
	if err != nil {
		return err
	}
	expected, err := commands.RefCommit(ctx, repoRoot, startPoint)
	if err != nil {
		return err
	}
	for ref, exists := range map[string]bool{"refs/heads/" + branch: local, "refs/remotes/origin/" + branch: remote} {
		if !exists {
			continue
		}
		commit, err := commands.RefCommit(ctx, repoRoot, ref)
		if err != nil {
			return err
		}
		if commit != expected {
			return fmt.Errorf("task branch %q has unrelated history at %s; refusing to reuse divergent branch", ref, commit)
		}
	}
	return nil
}

type ProbeGit interface {
	tasktarget.IdentityGit
	PathMode(string) (fs.FileMode, error)
	CanonicalPath(string) (string, error)
	VerifyRef(context.Context, string, string) error
}

// ExistingCheckoutGit supplies the minimal local checks needed to confirm an
// established checkout directory and task branch before resuming implementation.
type ExistingCheckoutGit interface {
	PathMode(path string) (fs.FileMode, error)
	WorktreeRoot(ctx context.Context, dir string) (string, error)
	CurrentBranch(ctx context.Context, dir string) (string, error)
}

// VerifyEstablishedCheckout confirms that the recorded work directory exists as
// a Git checkout root on the expected task branch without mutating Git state,
// consulting remotes, or reconciling task-source metadata.
func VerifyEstablishedCheckout(ctx context.Context, commands ExistingCheckoutGit, dir, branch string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir = filepath.Clean(strings.TrimSpace(dir))
	branch = strings.TrimSpace(branch)
	mode, err := commands.PathMode(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("recorded checkout %q for task branch %q is missing; restore the checkout before retrying", dir, branch)
		}
		return fmt.Errorf("inspect recorded checkout %q for task branch %q: %w; repair the checkout before retrying", dir, branch, err)
	}
	if !mode.IsDir() {
		return fmt.Errorf("recorded checkout %q for task branch %q is not a directory; repair the checkout before retrying", dir, branch)
	}
	root, err := commands.WorktreeRoot(ctx, dir)
	if err != nil {
		return fmt.Errorf("recorded checkout %q for task branch %q is not a valid Git checkout: %w; repair the checkout before retrying", dir, branch, err)
	}
	if filepath.Clean(root) != dir {
		return fmt.Errorf("recorded checkout %q for task branch %q resolves to Git root %q; repair the checkout before retrying", dir, branch, root)
	}
	current, err := commands.CurrentBranch(ctx, dir)
	if err != nil {
		return fmt.Errorf("verify recorded checkout %q is on task branch %q: %w; repair the checkout before retrying", dir, branch, err)
	}
	if current != branch {
		return fmt.Errorf("recorded checkout %q is on branch %q, expected task branch %q; switch to %q or repair the checkout before retrying", dir, current, branch, branch)
	}
	return nil
}
