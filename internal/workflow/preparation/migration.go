package preparation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// WorkflowResetRequest identifies an existing task checkout and optional
// cross-mode destination directory, never a new branch.
type WorkflowResetRequest struct {
	RepoPath, Directory, TargetDirectory, Branch, DefaultBranch, Ref string
	Target                                                           revisions.Record
	// Public commits may otherwise be reachable only through the moving task branch.
	// Private history already has owned refs, or has intentionally been released.
	RetainCommits []string
}

type workflowResetMode int

const (
	workflowResetSameMode workflowResetMode = iota
	workflowResetWorktreeToRepoRoot
	workflowResetRepoRootToWorktree
)

type workflowResetPlan struct {
	repoPath  string
	commonDir string
	sourceDir string
	targetDir string
	mode      workflowResetMode
}

func resolveWorkflowResetPlan(ctx context.Context, git ResetGit, req WorkflowResetRequest) (workflowResetPlan, error) {
	repoPath, err := tasktarget.CanonicalRepoPath(req.RepoPath, git.CanonicalPath)
	if err != nil {
		return workflowResetPlan{}, err
	}
	repoRoot, err := git.WorktreeRoot(ctx, repoPath)
	if err != nil {
		return workflowResetPlan{}, err
	}
	if repoRoot != repoPath {
		return workflowResetPlan{}, fmt.Errorf("registered repo path %q resolves to Git root %q", repoPath, repoRoot)
	}
	common, err := git.CommonDir(ctx, repoPath)
	if err != nil {
		return workflowResetPlan{}, err
	}
	sourceDir, err := tasktarget.CanonicalRepoPath(req.Directory, git.CanonicalPath)
	if err != nil {
		return workflowResetPlan{}, fmt.Errorf("reset source checkout: %w", err)
	}
	targetDir := sourceDir
	if strings.TrimSpace(req.TargetDirectory) != "" {
		targetDir, err = tasktarget.CanonicalRepoPath(req.TargetDirectory, git.CanonicalPath)
		if err != nil {
			return workflowResetPlan{}, fmt.Errorf("reset target checkout: %w", err)
		}
	}
	var mode workflowResetMode
	switch {
	case sourceDir == targetDir:
		mode = workflowResetSameMode
	case sourceDir != repoPath && targetDir == repoPath:
		mode = workflowResetWorktreeToRepoRoot
	case sourceDir == repoPath && targetDir != repoPath:
		mode = workflowResetRepoRootToWorktree
	default:
		return workflowResetPlan{}, fmt.Errorf("unsupported cross-directory workflow reset from %q to %q", sourceDir, targetDir)
	}
	if mode != workflowResetSameMode {
		if err := gitmeta.CheckBranchRef(ctx, git, repoPath, "default branch", req.DefaultBranch); err != nil {
			return workflowResetPlan{}, err
		}
		if strings.TrimSpace(req.Branch) == strings.TrimSpace(req.DefaultBranch) {
			return workflowResetPlan{}, fmt.Errorf("cannot migrate default branch %q across work-directory modes during reset", req.DefaultBranch)
		}
	}
	return workflowResetPlan{
		repoPath:  repoPath,
		commonDir: common,
		sourceDir: sourceDir,
		targetDir: targetDir,
		mode:      mode,
	}, nil
}

// InspectWorkflowReset observes ordinary Git status without fetching or mutating.
// When migrating across work-directory modes, it also pre-verifies target readiness.
func InspectWorkflowReset(ctx context.Context, git ResetGit, req WorkflowResetRequest) (string, error) {
	plan, err := resolveWorkflowResetPlan(ctx, git, req)
	if err != nil {
		return "", err
	}
	if err := tasktarget.CheckWorktree(ctx, git, plan.sourceDir, req.Branch, plan.commonDir); err != nil {
		return "", err
	}
	if err := validateCrossModeResetPreflight(ctx, git, plan, req); err != nil {
		return "", err
	}
	return git.ShortStatus(ctx, plan.sourceDir)
}

// ResolveWorkflowReset shares initial task preparation's fetch and baseline lookup.
// Preparation persists this target before ApplyWorkflowReset retains and applies it.
func ResolveWorkflowReset(ctx context.Context, git ResetGit, req WorkflowResetRequest) (revisions.Record, error) {
	plan, err := resolveWorkflowResetPlan(ctx, git, req)
	if err != nil {
		return revisions.Record{}, err
	}
	if err := tasktarget.CheckWorktree(ctx, git, plan.sourceDir, req.Branch, plan.commonDir); err != nil {
		return revisions.Record{}, err
	}
	if err := gitmeta.CheckBranchRef(ctx, git, plan.repoPath, "default branch", req.DefaultBranch); err != nil {
		return revisions.Record{}, err
	}
	if err := validateCrossModeResetPreflight(ctx, git, plan, req); err != nil {
		return revisions.Record{}, err
	}
	remote, err := tasktarget.FetchDefaultBranchRef(ctx, git, plan.repoPath, req.DefaultBranch)
	if err != nil {
		return revisions.Record{}, err
	}
	commit, err := git.RefCommit(ctx, plan.repoPath, remote)
	if err != nil {
		return revisions.Record{}, err
	}
	tree, err := git.CommitTree(ctx, plan.repoPath, commit)
	if err != nil {
		return revisions.Record{}, err
	}
	if plan.mode == workflowResetWorktreeToRepoRoot {
		if err := git.CheckRepoRootIgnoredObstructions(ctx, plan.repoPath, commit); err != nil {
			return revisions.Record{}, err
		}
	}
	return revisions.Record{Commit: commit, Tree: tree, RetainedRef: req.Ref}, nil
}

// ApplyWorkflowReset consumes only a previously recorded target. It never fetches
// or writes a remote. Native Git restores the baseline, including over ignored
// obstructions, and preserves unrelated ignored files during untracked cleanup.
// When TargetDirectory selects a different work-directory mode, ApplyWorkflowReset
// runs the uniform reset/clean first, migrates cleanly between dedicated worktree
// and repository root, and reconciles idempotently on retry after partial failure.
func ApplyWorkflowReset(ctx context.Context, git ResetGit, req WorkflowResetRequest) error {
	plan, err := resolveWorkflowResetPlan(ctx, git, req)
	if err != nil {
		return err
	}
	switch plan.mode {
	case workflowResetSameMode:
		if err := tasktarget.CheckWorktree(ctx, git, plan.sourceDir, req.Branch, plan.commonDir); err != nil {
			return err
		}
		if err := retainWorkflowResetRefs(ctx, git, plan.sourceDir, req); err != nil {
			return err
		}
		return resetAndCleanCheckout(ctx, git, plan.sourceDir, req.Branch, req.Target.Commit)
	case workflowResetWorktreeToRepoRoot:
		return applyWorktreeToRepoRootReset(ctx, git, plan, req)
	case workflowResetRepoRootToWorktree:
		return applyRepoRootToWorktreeReset(ctx, git, plan, req)
	default:
		return fmt.Errorf("unsupported workflow reset mode")
	}
}

func validateCrossModeResetPreflight(ctx context.Context, git ResetGit, plan workflowResetPlan, req WorkflowResetRequest) error {
	switch plan.mode {
	case workflowResetWorktreeToRepoRoot:
		if err := validateRepoRootCleanOnBranch(ctx, git, plan.repoPath, req.DefaultBranch); err != nil {
			return err
		}
		return checkWorktreeUnlockedForReset(ctx, git, plan.repoPath, plan.sourceDir)
	case workflowResetRepoRootToWorktree:
		return checkWorktreeTargetAbsent(ctx, git, plan.repoPath, plan.targetDir)
	default:
		return nil
	}
}

func applyWorktreeToRepoRootReset(ctx context.Context, git ResetGit, plan workflowResetPlan, req WorkflowResetRequest) error {
	oldExists, err := tasktarget.CheckPath(git, plan.sourceDir)
	if err != nil {
		return err
	}
	if oldExists {
		validateErr := tasktarget.CheckWorktree(ctx, git, plan.sourceDir, req.Branch, plan.commonDir)
		if validateErr == nil {
			return migrateExistingWorktreeToRepoRoot(ctx, git, plan, req)
		}
		if _, statErr := git.PathMode(filepath.Join(plan.sourceDir, ".git")); errors.Is(statErr, os.ErrNotExist) {
			return reconcileInterruptedWorktreeRemovalToRepoRoot(ctx, git, plan, req, true)
		}
		return validateErr
	}
	reg, err := inspectWorktreeRegistration(ctx, git, plan.repoPath, plan.sourceDir)
	if err != nil {
		return err
	}
	if reg.Path != "" {
		return reconcileInterruptedWorktreeRemovalToRepoRoot(ctx, git, plan, req, false)
	}
	return reconcileAbsentWorktreeToRepoRoot(ctx, git, plan, req)
}

func migrateExistingWorktreeToRepoRoot(ctx context.Context, git ResetGit, plan workflowResetPlan, req WorkflowResetRequest) error {
	if err := validateRepoRootCleanOnBranch(ctx, git, plan.repoPath, req.DefaultBranch); err != nil {
		return err
	}
	if err := git.CheckRepoRootIgnoredObstructions(ctx, plan.repoPath, req.Target.Commit); err != nil {
		return err
	}
	if err := tasktarget.CheckWorktree(ctx, git, plan.sourceDir, req.Branch, plan.commonDir); err != nil {
		return err
	}
	if err := checkWorktreeUnlockedForReset(ctx, git, plan.repoPath, plan.sourceDir); err != nil {
		return err
	}
	if err := retainWorkflowResetRefs(ctx, git, plan.repoPath, req); err != nil {
		return err
	}
	if err := resetAndCleanCheckout(ctx, git, plan.sourceDir, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := git.RemoveWorktree(ctx, plan.repoPath, plan.sourceDir); err != nil {
		return fmt.Errorf("remove reset task worktree %q without force: %w", plan.sourceDir, err)
	}
	if err := git.CheckoutTaskBranchNoOverwriteIgnore(ctx, plan.repoPath, req.Branch); err != nil {
		return err
	}
	return revisions.CheckCheckout(ctx, git, plan.repoPath, gitmeta.CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func reconcileInterruptedWorktreeRemovalToRepoRoot(ctx context.Context, git ResetGit, plan workflowResetPlan, req WorkflowResetRequest, removePartialDir bool) error {
	reg, err := inspectWorktreeRegistration(ctx, git, plan.repoPath, plan.sourceDir)
	if err != nil {
		return err
	}
	if err := validateOwnedInterruptedWorktreeRegistration(reg, plan.sourceDir, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := verifyResetBranchAtTarget(ctx, git, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := validateRepoRootCleanOnBranch(ctx, git, plan.repoPath, req.DefaultBranch); err != nil {
		return err
	}
	if err := git.CheckRepoRootIgnoredObstructions(ctx, plan.repoPath, req.Target.Commit); err != nil {
		return err
	}
	if err := retainWorkflowResetRefs(ctx, git, plan.repoPath, req); err != nil {
		return err
	}
	if removePartialDir {
		if err := git.RemovePartialWorktree(ctx, plan.repoPath, plan.sourceDir); err != nil {
			return fmt.Errorf("remove partially deleted reset worktree %q: %w", plan.sourceDir, err)
		}
	}
	if err := git.RemoveOwnedWorktreeRegistration(ctx, plan.commonDir, plan.sourceDir); err != nil {
		return err
	}
	after, err := inspectWorktreeRegistration(ctx, git, plan.repoPath, plan.sourceDir)
	if err != nil {
		return err
	}
	if after.Path != "" {
		return fmt.Errorf("git still registers deterministic worktree %q after removing its administrative entry", plan.sourceDir)
	}
	if err := git.CheckoutTaskBranchNoOverwriteIgnore(ctx, plan.repoPath, req.Branch); err != nil {
		return err
	}
	return revisions.CheckCheckout(ctx, git, plan.repoPath, gitmeta.CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func reconcileAbsentWorktreeToRepoRoot(ctx context.Context, git ResetGit, plan workflowResetPlan, req WorkflowResetRequest) error {
	if err := retainWorkflowResetRefs(ctx, git, plan.repoPath, req); err != nil {
		return err
	}
	current, err := git.CurrentBranch(ctx, plan.repoPath)
	if err != nil {
		return fmt.Errorf("repository root checkout must be on default branch %q or task branch %q: %w", req.DefaultBranch, req.Branch, err)
	}
	if current == req.Branch {
		return resetAndCleanCheckout(ctx, git, plan.repoPath, req.Branch, req.Target.Commit)
	}
	if current != req.DefaultBranch {
		return fmt.Errorf("repo root is on unrelated branch %q; expected default branch %q or task branch %q", current, req.DefaultBranch, req.Branch)
	}
	if err := revisions.RequireClean(ctx, git, plan.repoPath, "workflow reset migration to repository root"); err != nil {
		return err
	}
	if err := git.CheckRepoRootIgnoredObstructions(ctx, plan.repoPath, req.Target.Commit); err != nil {
		return err
	}
	if err := verifyResetBranchAtTarget(ctx, git, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := git.CheckoutTaskBranchNoOverwriteIgnore(ctx, plan.repoPath, req.Branch); err != nil {
		return err
	}
	return revisions.CheckCheckout(ctx, git, plan.repoPath, gitmeta.CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func applyRepoRootToWorktreeReset(ctx context.Context, git ResetGit, plan workflowResetPlan, req WorkflowResetRequest) error {
	current, err := git.CurrentBranch(ctx, plan.repoPath)
	if err != nil {
		return fmt.Errorf("inspect repository root branch before worktree migration: %w", err)
	}
	if current == req.Branch {
		return migrateRepoRootBranchToWorktree(ctx, git, plan, req)
	}
	return reconcileRepoRootToWorktree(ctx, git, plan, req)
}

func migrateRepoRootBranchToWorktree(ctx context.Context, git ResetGit, plan workflowResetPlan, req WorkflowResetRequest) error {
	if err := tasktarget.CheckWorktree(ctx, git, plan.repoPath, req.Branch, plan.commonDir); err != nil {
		return err
	}
	if err := checkWorktreeTargetAbsent(ctx, git, plan.repoPath, plan.targetDir); err != nil {
		return err
	}
	if err := retainWorkflowResetRefs(ctx, git, plan.repoPath, req); err != nil {
		return err
	}
	if err := resetAndCleanCheckout(ctx, git, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := git.CheckoutDefaultBranchNoOverwriteIgnore(ctx, plan.repoPath, req.DefaultBranch); err != nil {
		return err
	}
	if err := git.AddWorktree(ctx, plan.repoPath, plan.targetDir, req.Branch); err != nil {
		return err
	}
	return revisions.CheckCheckout(ctx, git, plan.targetDir, gitmeta.CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func reconcileRepoRootToWorktree(ctx context.Context, git ResetGit, plan workflowResetPlan, req WorkflowResetRequest) error {
	targetExists, err := tasktarget.CheckPath(git, plan.targetDir)
	if err != nil {
		return err
	}
	if targetExists {
		validateErr := tasktarget.CheckWorktree(ctx, git, plan.targetDir, req.Branch, plan.commonDir)
		if validateErr == nil {
			if err := retainWorkflowResetRefs(ctx, git, plan.repoPath, req); err != nil {
				return err
			}
			return resetAndCleanCheckout(ctx, git, plan.targetDir, req.Branch, req.Target.Commit)
		}
		if _, statErr := git.PathMode(filepath.Join(plan.targetDir, ".git")); !errors.Is(statErr, os.ErrNotExist) {
			return validateErr
		}
		return reconcileInterruptedWorktreeAdd(ctx, git, plan, req, true)
	}
	reg, err := inspectWorktreeRegistration(ctx, git, plan.repoPath, plan.targetDir)
	if err != nil {
		return err
	}
	if reg.Path != "" {
		return reconcileInterruptedWorktreeAdd(ctx, git, plan, req, false)
	}
	if err := retainWorkflowResetRefs(ctx, git, plan.repoPath, req); err != nil {
		return err
	}
	if err := verifyResetBranchAtTarget(ctx, git, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := git.AddWorktree(ctx, plan.repoPath, plan.targetDir, req.Branch); err != nil {
		return err
	}
	return revisions.CheckCheckout(ctx, git, plan.targetDir, gitmeta.CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func reconcileInterruptedWorktreeAdd(ctx context.Context, git ResetGit, plan workflowResetPlan, req WorkflowResetRequest, removePartialDir bool) error {
	reg, err := inspectWorktreeRegistration(ctx, git, plan.repoPath, plan.targetDir)
	if err != nil {
		return err
	}
	if err := validateOwnedInterruptedWorktreeRegistration(reg, plan.targetDir, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := verifyResetBranchAtTarget(ctx, git, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := retainWorkflowResetRefs(ctx, git, plan.repoPath, req); err != nil {
		return err
	}
	if removePartialDir {
		if err := git.RemovePartialWorktree(ctx, plan.repoPath, plan.targetDir); err != nil {
			return fmt.Errorf("remove partially created reset worktree %q: %w", plan.targetDir, err)
		}
	}
	if err := git.RemoveOwnedWorktreeRegistration(ctx, plan.commonDir, plan.targetDir); err != nil {
		return err
	}
	if err := git.AddWorktree(ctx, plan.repoPath, plan.targetDir, req.Branch); err != nil {
		return err
	}
	return revisions.CheckCheckout(ctx, git, plan.targetDir, gitmeta.CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func retainWorkflowResetRefs(ctx context.Context, git ResetGit, dir string, req WorkflowResetRequest) error {
	if err := revisions.Retain(ctx, git, dir, req.Target.RetainedRef, req.Target.Commit); err != nil {
		return err
	}
	if err := revisions.VerifyRetainedRevision(ctx, git, dir, req.Target); err != nil {
		return err
	}
	for _, commit := range req.RetainCommits {
		if err := revisions.Retain(ctx, git, dir, req.Ref+"-history/"+commit, commit); err != nil {
			return err
		}
	}
	return nil
}

func resetAndCleanCheckout(ctx context.Context, git ResetGit, dir, branch, commit string) error {
	if err := git.ResetHard(ctx, dir, commit); err != nil {
		return fmt.Errorf("reset task checkout: %w", err)
	}
	if err := git.CleanFiles(ctx, dir); err != nil {
		return fmt.Errorf("clean task checkout: %w", err)
	}
	return revisions.CheckCheckout(ctx, git, dir, gitmeta.CheckoutIdentity{Commit: commit, Ref: "refs/heads/" + branch})
}

func validateRepoRootCleanOnBranch(ctx context.Context, git ResetGit, repoPath, defaultBranch string) error {
	if err := revisions.RequireClean(ctx, git, repoPath, "workflow reset migration to repository root"); err != nil {
		return err
	}
	current, err := git.CurrentBranch(ctx, repoPath)
	if err != nil {
		return fmt.Errorf("repository root checkout must be on default branch %q: %w", defaultBranch, err)
	}
	if current != defaultBranch {
		return fmt.Errorf("repo root is on unrelated branch %q; expected default branch %q", current, defaultBranch)
	}
	return nil
}

func checkWorktreeUnlockedForReset(ctx context.Context, git ResetGit, repoPath, worktreePath string) error {
	locked, reason, err := tasktarget.WorktreeLock(ctx, git, repoPath, worktreePath)
	if err != nil {
		return fmt.Errorf("inspect task worktree lock before reset migration: %w", err)
	}
	if locked {
		if reason != "" {
			return fmt.Errorf("task worktree %q is locked (%s); unlock it before migrating to repository root", worktreePath, reason)
		}
		return fmt.Errorf("task worktree %q is locked; unlock it before migrating to repository root", worktreePath)
	}
	return nil
}

func checkWorktreeTargetAbsent(ctx context.Context, git ResetGit, repoPath, targetDir string) error {
	exists, err := tasktarget.CheckPath(git, targetDir)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("deterministic worktree path %q already exists; remove or repair it before migrating from repository root", targetDir)
	}
	registered, _, _, err := tasktarget.Registration(ctx, git, repoPath, targetDir)
	if err != nil {
		return err
	}
	if registered {
		return fmt.Errorf("git still registers deterministic worktree %q; inspect and repair the Git worktree registration before migrating from repository root", targetDir)
	}
	return nil
}

func verifyResetBranchAtTarget(ctx context.Context, git ResetGit, repoPath, branch, commit string) error {
	branchCommit, err := git.RefCommit(ctx, repoPath, "refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("inspect reset task branch %q: %w", branch, err)
	}
	if branchCommit != commit {
		return fmt.Errorf("reset task branch %q is at %s, expected recorded reset target %s", branch, branchCommit, commit)
	}
	return nil
}

func validateOwnedInterruptedWorktreeRegistration(reg gitmeta.Worktree, worktreePath, branch, targetCommit string) error {
	if reg.Path == "" {
		return fmt.Errorf("deterministic worktree %q is not registered in Git", worktreePath)
	}
	if reg.Locked {
		if reg.LockReason != "" {
			return fmt.Errorf("task worktree %q is locked (%s); unlock it before retrying reset migration", worktreePath, reg.LockReason)
		}
		return fmt.Errorf("task worktree %q is locked; unlock it before retrying reset migration", worktreePath)
	}
	if reg.Branch != branch {
		return fmt.Errorf("registered worktree %q is on branch %q, expected %q", worktreePath, reg.Branch, branch)
	}
	if reg.Head != targetCommit {
		return fmt.Errorf("registered worktree %q is at %s, expected recorded reset target %s", worktreePath, reg.Head, targetCommit)
	}
	return nil
}

func inspectWorktreeRegistration(ctx context.Context, git ResetGit, repoRoot, worktreePath string) (gitmeta.Worktree, error) {
	trees, err := git.Worktrees(ctx, repoRoot)
	if err != nil {
		return gitmeta.Worktree{}, err
	}
	want := pathutil.CleanPath(worktreePath, git.CanonicalPath)
	for _, tree := range trees {
		if pathutil.CleanPath(tree.Path, git.CanonicalPath) == want {
			return tree, nil
		}
	}
	return gitmeta.Worktree{}, nil
}
