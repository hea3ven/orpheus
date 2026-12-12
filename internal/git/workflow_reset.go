package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hea3ven/orpheus/internal/pathutil"
)

// WorkflowResetRequest identifies an existing task checkout and optional
// cross-mode destination directory, never a new branch.
type WorkflowResetRequest struct {
	RepoPath, Directory, TargetDirectory, Branch, DefaultBranch, Ref string
	Target                                                           Revision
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

func resolveWorkflowResetPlan(ctx context.Context, req WorkflowResetRequest) (workflowResetPlan, error) {
	repoPath, err := normalizeRegisteredRepoPath(req.RepoPath)
	if err != nil {
		return workflowResetPlan{}, err
	}
	repoRoot, err := worktreeRoot(ctx, repoPath)
	if err != nil {
		return workflowResetPlan{}, err
	}
	if repoRoot != repoPath {
		return workflowResetPlan{}, fmt.Errorf("registered repo path %q resolves to Git root %q", repoPath, repoRoot)
	}
	common, err := gitCommonDir(ctx, repoPath)
	if err != nil {
		return workflowResetPlan{}, err
	}
	sourceDir, err := normalizeRegisteredRepoPath(req.Directory)
	if err != nil {
		return workflowResetPlan{}, fmt.Errorf("reset source checkout: %w", err)
	}
	targetDir := sourceDir
	if strings.TrimSpace(req.TargetDirectory) != "" {
		targetDir, err = normalizeRegisteredRepoPath(req.TargetDirectory)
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
		if err := validateBranchRef(ctx, repoPath, "default branch", req.DefaultBranch); err != nil {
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
func InspectWorkflowReset(ctx context.Context, req WorkflowResetRequest) (string, error) {
	plan, err := resolveWorkflowResetPlan(ctx, req)
	if err != nil {
		return "", err
	}
	if err := validateExistingTaskWorktree(ctx, plan.sourceDir, req.Branch, plan.commonDir); err != nil {
		return "", err
	}
	if err := validateCrossModeResetPreflight(ctx, plan, req); err != nil {
		return "", err
	}
	return ShortStatus(ctx, plan.sourceDir)
}

// ResolveWorkflowReset shares initial task preparation's fetch and baseline lookup.
// Preparation persists this target before ApplyWorkflowReset retains and applies it.
func ResolveWorkflowReset(ctx context.Context, req WorkflowResetRequest) (Revision, error) {
	plan, err := resolveWorkflowResetPlan(ctx, req)
	if err != nil {
		return Revision{}, err
	}
	if err := validateExistingTaskWorktree(ctx, plan.sourceDir, req.Branch, plan.commonDir); err != nil {
		return Revision{}, err
	}
	if err := validateBranchRef(ctx, plan.repoPath, "default branch", req.DefaultBranch); err != nil {
		return Revision{}, err
	}
	if err := validateCrossModeResetPreflight(ctx, plan, req); err != nil {
		return Revision{}, err
	}
	remote, err := prepareDefaultBranchRef(ctx, plan.repoPath, req.DefaultBranch)
	if err != nil {
		return Revision{}, err
	}
	commit, err := gitRefCommit(ctx, plan.repoPath, remote)
	if err != nil {
		return Revision{}, err
	}
	tree, err := revisionTree(ctx, plan.repoPath, commit)
	if err != nil {
		return Revision{}, err
	}
	if plan.mode == workflowResetWorktreeToRepoRoot {
		if err := checkRepoRootIgnoredObstructions(ctx, plan.repoPath, commit); err != nil {
			return Revision{}, err
		}
	}
	return Revision{Commit: commit, Tree: tree, RetainedRef: req.Ref}, nil
}

// ApplyWorkflowReset consumes only a previously recorded target. It never fetches
// or writes a remote. Native Git restores the baseline, including over ignored
// obstructions, and preserves unrelated ignored files during untracked cleanup.
// When TargetDirectory selects a different work-directory mode, ApplyWorkflowReset
// runs the uniform reset/clean first, migrates cleanly between dedicated worktree
// and repository root, and reconciles idempotently on retry after partial failure.
func ApplyWorkflowReset(ctx context.Context, req WorkflowResetRequest) error {
	plan, err := resolveWorkflowResetPlan(ctx, req)
	if err != nil {
		return err
	}
	switch plan.mode {
	case workflowResetSameMode:
		if err := validateExistingTaskWorktree(ctx, plan.sourceDir, req.Branch, plan.commonDir); err != nil {
			return err
		}
		if err := retainWorkflowResetRefs(ctx, plan.sourceDir, req); err != nil {
			return err
		}
		return resetAndCleanCheckout(ctx, plan.sourceDir, req.Branch, req.Target.Commit)
	case workflowResetWorktreeToRepoRoot:
		return applyWorktreeToRepoRootReset(ctx, plan, req)
	case workflowResetRepoRootToWorktree:
		return applyRepoRootToWorktreeReset(ctx, plan, req)
	default:
		return fmt.Errorf("unsupported workflow reset mode")
	}
}

func validateCrossModeResetPreflight(ctx context.Context, plan workflowResetPlan, req WorkflowResetRequest) error {
	switch plan.mode {
	case workflowResetWorktreeToRepoRoot:
		if err := validateRepoRootCleanOnBranch(ctx, plan.repoPath, req.DefaultBranch); err != nil {
			return err
		}
		return checkWorktreeUnlockedForReset(ctx, plan.repoPath, plan.sourceDir)
	case workflowResetRepoRootToWorktree:
		return checkWorktreeTargetAbsent(ctx, plan.repoPath, plan.targetDir)
	default:
		return nil
	}
}

func applyWorktreeToRepoRootReset(ctx context.Context, plan workflowResetPlan, req WorkflowResetRequest) error {
	oldExists, err := deterministicPathExists(plan.sourceDir)
	if err != nil {
		return err
	}
	if oldExists {
		validateErr := validateExistingTaskWorktree(ctx, plan.sourceDir, req.Branch, plan.commonDir)
		if validateErr == nil {
			return migrateExistingWorktreeToRepoRoot(ctx, plan, req)
		}
		if _, statErr := os.Lstat(filepath.Join(plan.sourceDir, ".git")); errors.Is(statErr, os.ErrNotExist) {
			return reconcileInterruptedWorktreeRemovalToRepoRoot(ctx, plan, req, true)
		}
		return validateErr
	}
	reg, err := inspectWorktreeRegistration(ctx, plan.repoPath, plan.sourceDir)
	if err != nil {
		return err
	}
	if reg.registered {
		return reconcileInterruptedWorktreeRemovalToRepoRoot(ctx, plan, req, false)
	}
	return reconcileAbsentWorktreeToRepoRoot(ctx, plan, req)
}

func migrateExistingWorktreeToRepoRoot(ctx context.Context, plan workflowResetPlan, req WorkflowResetRequest) error {
	if err := validateRepoRootCleanOnBranch(ctx, plan.repoPath, req.DefaultBranch); err != nil {
		return err
	}
	if err := checkRepoRootIgnoredObstructions(ctx, plan.repoPath, req.Target.Commit); err != nil {
		return err
	}
	if err := validateExistingTaskWorktree(ctx, plan.sourceDir, req.Branch, plan.commonDir); err != nil {
		return err
	}
	if err := checkWorktreeUnlockedForReset(ctx, plan.repoPath, plan.sourceDir); err != nil {
		return err
	}
	if err := retainWorkflowResetRefs(ctx, plan.repoPath, req); err != nil {
		return err
	}
	if err := resetAndCleanCheckout(ctx, plan.sourceDir, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if output, err := runGitContext(ctx, plan.repoPath, "worktree", "remove", plan.sourceDir); err != nil {
		return fmt.Errorf("remove reset task worktree %q without force: %w%s", plan.sourceDir, err, gitOutputSuffix(output))
	}
	if err := checkoutTaskBranchNoOverwriteIgnore(ctx, plan.repoPath, req.Branch); err != nil {
		return err
	}
	return CheckCheckout(ctx, plan.repoPath, CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func reconcileInterruptedWorktreeRemovalToRepoRoot(ctx context.Context, plan workflowResetPlan, req WorkflowResetRequest, removePartialDir bool) error {
	reg, err := inspectWorktreeRegistration(ctx, plan.repoPath, plan.sourceDir)
	if err != nil {
		return err
	}
	if err := validateOwnedInterruptedWorktreeRegistration(reg, plan.sourceDir, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := verifyResetBranchAtTarget(ctx, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := validateRepoRootCleanOnBranch(ctx, plan.repoPath, req.DefaultBranch); err != nil {
		return err
	}
	if err := checkRepoRootIgnoredObstructions(ctx, plan.repoPath, req.Target.Commit); err != nil {
		return err
	}
	if err := retainWorkflowResetRefs(ctx, plan.repoPath, req); err != nil {
		return err
	}
	if removePartialDir {
		if err := os.RemoveAll(plan.sourceDir); err != nil {
			return fmt.Errorf("remove partially deleted reset worktree %q: %w", plan.sourceDir, err)
		}
	}
	if err := removeOwnedWorktreeRegistration(plan.commonDir, plan.sourceDir); err != nil {
		return err
	}
	after, err := inspectWorktreeRegistration(ctx, plan.repoPath, plan.sourceDir)
	if err != nil {
		return err
	}
	if after.registered {
		return fmt.Errorf("git still registers deterministic worktree %q after removing its administrative entry", plan.sourceDir)
	}
	if err := checkoutTaskBranchNoOverwriteIgnore(ctx, plan.repoPath, req.Branch); err != nil {
		return err
	}
	return CheckCheckout(ctx, plan.repoPath, CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func reconcileAbsentWorktreeToRepoRoot(ctx context.Context, plan workflowResetPlan, req WorkflowResetRequest) error {
	if err := retainWorkflowResetRefs(ctx, plan.repoPath, req); err != nil {
		return err
	}
	current, err := currentBranchAt(ctx, plan.repoPath)
	if err != nil {
		return fmt.Errorf("repository root checkout must be on default branch %q or task branch %q: %w", req.DefaultBranch, req.Branch, err)
	}
	if current == req.Branch {
		return resetAndCleanCheckout(ctx, plan.repoPath, req.Branch, req.Target.Commit)
	}
	if current != req.DefaultBranch {
		return fmt.Errorf("repo root is on unrelated branch %q; expected default branch %q or task branch %q", current, req.DefaultBranch, req.Branch)
	}
	if err := requireCleanRepoRootFor(ctx, plan.repoPath, "workflow reset migration to repository root"); err != nil {
		return err
	}
	if err := checkRepoRootIgnoredObstructions(ctx, plan.repoPath, req.Target.Commit); err != nil {
		return err
	}
	if err := verifyResetBranchAtTarget(ctx, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := checkoutTaskBranchNoOverwriteIgnore(ctx, plan.repoPath, req.Branch); err != nil {
		return err
	}
	return CheckCheckout(ctx, plan.repoPath, CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func applyRepoRootToWorktreeReset(ctx context.Context, plan workflowResetPlan, req WorkflowResetRequest) error {
	current, err := currentBranchAt(ctx, plan.repoPath)
	if err != nil {
		return fmt.Errorf("inspect repository root branch before worktree migration: %w", err)
	}
	if current == req.Branch {
		return migrateRepoRootBranchToWorktree(ctx, plan, req)
	}
	return reconcileRepoRootToWorktree(ctx, plan, req)
}

func migrateRepoRootBranchToWorktree(ctx context.Context, plan workflowResetPlan, req WorkflowResetRequest) error {
	if err := validateExistingTaskWorktree(ctx, plan.repoPath, req.Branch, plan.commonDir); err != nil {
		return err
	}
	if err := checkWorktreeTargetAbsent(ctx, plan.repoPath, plan.targetDir); err != nil {
		return err
	}
	if err := retainWorkflowResetRefs(ctx, plan.repoPath, req); err != nil {
		return err
	}
	if err := resetAndCleanCheckout(ctx, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := checkoutDefaultBranchNoOverwriteIgnore(ctx, plan.repoPath, req.DefaultBranch); err != nil {
		return err
	}
	if err := addWorktree(ctx, plan.repoPath, plan.targetDir, req.Branch); err != nil {
		return err
	}
	return CheckCheckout(ctx, plan.targetDir, CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func reconcileRepoRootToWorktree(ctx context.Context, plan workflowResetPlan, req WorkflowResetRequest) error {
	targetExists, err := deterministicPathExists(plan.targetDir)
	if err != nil {
		return err
	}
	if targetExists {
		validateErr := validateExistingTaskWorktree(ctx, plan.targetDir, req.Branch, plan.commonDir)
		if validateErr == nil {
			if err := retainWorkflowResetRefs(ctx, plan.repoPath, req); err != nil {
				return err
			}
			return resetAndCleanCheckout(ctx, plan.targetDir, req.Branch, req.Target.Commit)
		}
		if _, statErr := os.Lstat(filepath.Join(plan.targetDir, ".git")); !errors.Is(statErr, os.ErrNotExist) {
			return validateErr
		}
		return reconcileInterruptedWorktreeAdd(ctx, plan, req, true)
	}
	reg, err := inspectWorktreeRegistration(ctx, plan.repoPath, plan.targetDir)
	if err != nil {
		return err
	}
	if reg.registered {
		return reconcileInterruptedWorktreeAdd(ctx, plan, req, false)
	}
	if err := retainWorkflowResetRefs(ctx, plan.repoPath, req); err != nil {
		return err
	}
	if err := verifyResetBranchAtTarget(ctx, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := addWorktree(ctx, plan.repoPath, plan.targetDir, req.Branch); err != nil {
		return err
	}
	return CheckCheckout(ctx, plan.targetDir, CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func reconcileInterruptedWorktreeAdd(ctx context.Context, plan workflowResetPlan, req WorkflowResetRequest, removePartialDir bool) error {
	reg, err := inspectWorktreeRegistration(ctx, plan.repoPath, plan.targetDir)
	if err != nil {
		return err
	}
	if err := validateOwnedInterruptedWorktreeRegistration(reg, plan.targetDir, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := verifyResetBranchAtTarget(ctx, plan.repoPath, req.Branch, req.Target.Commit); err != nil {
		return err
	}
	if err := retainWorkflowResetRefs(ctx, plan.repoPath, req); err != nil {
		return err
	}
	if removePartialDir {
		if err := os.RemoveAll(plan.targetDir); err != nil {
			return fmt.Errorf("remove partially created reset worktree %q: %w", plan.targetDir, err)
		}
	}
	if err := removeOwnedWorktreeRegistration(plan.commonDir, plan.targetDir); err != nil {
		return err
	}
	if err := addWorktree(ctx, plan.repoPath, plan.targetDir, req.Branch); err != nil {
		return err
	}
	return CheckCheckout(ctx, plan.targetDir, CheckoutIdentity{Commit: req.Target.Commit, Ref: "refs/heads/" + req.Branch})
}

func retainWorkflowResetRefs(ctx context.Context, dir string, req WorkflowResetRequest) error {
	if err := createRevisionRef(ctx, dir, req.Target.RetainedRef, req.Target.Commit); err != nil {
		return err
	}
	if err := VerifyRetainedRevision(ctx, dir, req.Target); err != nil {
		return err
	}
	for _, commit := range req.RetainCommits {
		if err := createRevisionRef(ctx, dir, req.Ref+"-history/"+commit, commit); err != nil {
			return err
		}
	}
	return nil
}

func resetAndCleanCheckout(ctx context.Context, dir, branch, commit string) error {
	if _, err := runGitContext(ctx, dir, "reset", "--hard", commit); err != nil {
		return fmt.Errorf("reset task checkout: %w", err)
	}
	if _, err := runGitContext(ctx, dir, "clean", "-fd"); err != nil {
		return fmt.Errorf("clean task checkout: %w", err)
	}
	return CheckCheckout(ctx, dir, CheckoutIdentity{Commit: commit, Ref: "refs/heads/" + branch})
}

func validateRepoRootCleanOnBranch(ctx context.Context, repoPath, defaultBranch string) error {
	if err := requireCleanRepoRootFor(ctx, repoPath, "workflow reset migration to repository root"); err != nil {
		return err
	}
	current, err := currentBranchAt(ctx, repoPath)
	if err != nil {
		return fmt.Errorf("repository root checkout must be on default branch %q: %w", defaultBranch, err)
	}
	if current != defaultBranch {
		return fmt.Errorf("repo root is on unrelated branch %q; expected default branch %q", current, defaultBranch)
	}
	return nil
}

func checkWorktreeUnlockedForReset(ctx context.Context, repoPath, worktreePath string) error {
	locked, reason, err := closedTaskWorktreeLock(ctx, repoPath, worktreePath)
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

func checkWorktreeTargetAbsent(ctx context.Context, repoPath, targetDir string) error {
	exists, err := deterministicPathExists(targetDir)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("deterministic worktree path %q already exists; remove or repair it before migrating from repository root", targetDir)
	}
	registered, _, _, err := closedTaskWorktreeRegistration(ctx, repoPath, targetDir)
	if err != nil {
		return err
	}
	if registered {
		return fmt.Errorf("git still registers deterministic worktree %q; inspect and repair the Git worktree registration before migrating from repository root", targetDir)
	}
	return nil
}

func verifyResetBranchAtTarget(ctx context.Context, repoPath, branch, commit string) error {
	branchCommit, err := gitRefCommit(ctx, repoPath, "refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("inspect reset task branch %q: %w", branch, err)
	}
	if branchCommit != commit {
		return fmt.Errorf("reset task branch %q is at %s, expected recorded reset target %s", branch, branchCommit, commit)
	}
	return nil
}

func checkoutTaskBranchNoOverwriteIgnore(ctx context.Context, repoRoot, branch string) error {
	output, err := runGitContext(ctx, repoRoot, "checkout", "--no-overwrite-ignore", branch)
	if err != nil {
		return fmt.Errorf("checkout task branch %q without overwriting ignored files: %w%s", branch, err, gitOutputSuffix(output))
	}
	return nil
}

func checkoutDefaultBranchNoOverwriteIgnore(ctx context.Context, repoRoot, defaultBranch string) error {
	branchExists, err := localBranchExists(ctx, repoRoot, defaultBranch)
	if err != nil {
		return err
	}
	if branchExists {
		output, err := runGitContext(ctx, repoRoot, "checkout", "--no-overwrite-ignore", "--no-guess", defaultBranch)
		if err != nil {
			return fmt.Errorf("checkout default branch %q without overwriting ignored files: %w%s", defaultBranch, err, gitOutputSuffix(output))
		}
		return nil
	}
	remoteBranch := "origin/" + defaultBranch
	output, err := runGitContext(ctx, repoRoot, "checkout", "--no-overwrite-ignore", "--track", "-b", defaultBranch, remoteBranch)
	if err != nil {
		return fmt.Errorf("checkout default branch %q from %s without overwriting ignored files: %w%s", defaultBranch, remoteBranch, err, gitOutputSuffix(output))
	}
	return nil
}

// checkRepoRootIgnoredObstructions refuses destination-root migration when an
// ignored file or directory in repoPath collides with any path tracked by targetCommit.
func checkRepoRootIgnoredObstructions(ctx context.Context, repoPath, targetCommit string) error {
	ignoredFilesOutput, err := runGitContext(ctx, repoPath, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return fmt.Errorf("inspect ignored files in repository root: %w%s", err, gitOutputSuffix(ignoredFilesOutput))
	}
	ignoredDirsOutput, err := runGitContext(ctx, repoPath, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return fmt.Errorf("inspect ignored directories in repository root: %w%s", err, gitOutputSuffix(ignoredDirsOutput))
	}
	ignoredFiles := splitNULPaths(ignoredFilesOutput)
	ignoredEntries := splitNULPaths(ignoredDirsOutput)
	if len(ignoredFiles) == 0 && len(ignoredEntries) == 0 {
		return nil
	}
	targetFiles, targetDirs, err := targetTreePaths(ctx, repoPath, targetCommit)
	if err != nil {
		return err
	}
	obstructed := findIgnoredObstructions(ignoredFiles, ignoredEntries, targetFiles, targetDirs)
	if len(obstructed) == 0 {
		return nil
	}
	return fmt.Errorf("cannot migrate workflow reset to repository root: ignored path(s) in repository root would be overwritten by reset baseline: %s", strings.Join(obstructed, ", "))
}

func targetTreePaths(ctx context.Context, repoPath, targetCommit string) (map[string]bool, map[string]bool, error) {
	output, err := runGitContext(ctx, repoPath, "ls-tree", "-r", "-z", "--name-only", targetCommit)
	if err != nil {
		return nil, nil, fmt.Errorf("inspect reset baseline paths at %s: %w%s", targetCommit, err, gitOutputSuffix(output))
	}
	files := make(map[string]bool)
	dirs := make(map[string]bool)
	for _, entry := range splitNULPaths(output) {
		files[entry] = true
		for dir := path.Dir(entry); dir != "." && dir != "/"; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	return files, dirs, nil
}

func findIgnoredObstructions(ignoredFiles, ignoredEntries []string, targetFiles, targetDirs map[string]bool) []string {
	obstructed := make(map[string]bool)
	for _, file := range ignoredFiles {
		if targetFiles[file] || targetDirs[file] || hasTrackedAncestor(file, targetFiles) {
			obstructed[file] = true
		}
	}
	for _, entry := range ignoredEntries {
		if dir, isDir := strings.CutSuffix(entry, "/"); isDir && targetFiles[dir] {
			obstructed[entry] = true
		}
	}
	if len(obstructed) == 0 {
		return nil
	}
	paths := make([]string, 0, len(obstructed))
	for p := range obstructed {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

func hasTrackedAncestor(file string, targetFiles map[string]bool) bool {
	for dir := path.Dir(file); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if targetFiles[dir] {
			return true
		}
	}
	return false
}

type worktreeRegistration struct {
	registered bool
	head       string
	branch     string
	locked     bool
	lockReason string
}

func inspectWorktreeRegistration(ctx context.Context, repoRoot, worktreePath string) (worktreeRegistration, error) {
	output, err := runGitContext(ctx, repoRoot, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return worktreeRegistration{}, fmt.Errorf("list registered worktrees: %w%s", err, gitOutputSuffix(output))
	}
	return parseWorktreeRegistration(output, worktreePath), nil
}

func parseWorktreeRegistration(output, worktreePath string) worktreeRegistration {
	want := pathutil.CleanPath(worktreePath, pathutil.CanonicalAbs)
	for _, record := range strings.Split(output, "\x00\x00") {
		var currentPath string
		reg := worktreeRegistration{}
		for _, field := range strings.Split(record, "\x00") {
			switch {
			case strings.HasPrefix(field, "worktree "):
				currentPath = strings.TrimPrefix(field, "worktree ")
			case strings.HasPrefix(field, "HEAD "):
				reg.head = strings.TrimSpace(strings.TrimPrefix(field, "HEAD "))
			case strings.HasPrefix(field, "branch refs/heads/"):
				reg.branch = strings.TrimPrefix(field, "branch refs/heads/")
			case field == "locked":
				reg.locked = true
			case strings.HasPrefix(field, "locked "):
				reg.locked = true
				reg.lockReason = strings.TrimSpace(strings.TrimPrefix(field, "locked "))
			}
		}
		if currentPath != "" && pathutil.CleanPath(currentPath, pathutil.CanonicalAbs) == want {
			reg.registered = true
			return reg
		}
	}
	return worktreeRegistration{}
}

func validateOwnedInterruptedWorktreeRegistration(reg worktreeRegistration, worktreePath, branch, targetCommit string) error {
	if !reg.registered {
		return fmt.Errorf("deterministic worktree %q is not registered in Git", worktreePath)
	}
	if reg.locked {
		if reg.lockReason != "" {
			return fmt.Errorf("task worktree %q is locked (%s); unlock it before retrying reset migration", worktreePath, reg.lockReason)
		}
		return fmt.Errorf("task worktree %q is locked; unlock it before retrying reset migration", worktreePath)
	}
	if reg.branch != branch {
		return fmt.Errorf("registered worktree %q is on branch %q, expected %q", worktreePath, reg.branch, branch)
	}
	if reg.head != targetCommit {
		return fmt.Errorf("registered worktree %q is at %s, expected recorded reset target %s", worktreePath, reg.head, targetCommit)
	}
	return nil
}

// removeOwnedWorktreeRegistration removes only the Git administrative metadata
// directory under <commonDir>/worktrees whose gitdir file points to worktreePath/.git.
// It never prunes unrelated worktree registrations.
func removeOwnedWorktreeRegistration(commonDir, worktreePath string) error {
	worktreesDir := filepath.Join(commonDir, "worktrees")
	entries, err := os.ReadDir(worktreesDir)
	if err != nil {
		return fmt.Errorf("inspect Git worktree registrations in %q: %w", worktreesDir, err)
	}
	want := pathutil.CleanPath(worktreePath, pathutil.CanonicalAbs)
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		adminDir := filepath.Join(worktreesDir, entry.Name())
		matched, err := worktreeAdminMatchesPath(adminDir, want)
		if err != nil || !matched {
			continue
		}
		if _, err := os.Lstat(filepath.Join(adminDir, "locked")); err == nil {
			return fmt.Errorf("task worktree %q is locked; refusing to remove its Git registration", worktreePath)
		}
		if err := os.RemoveAll(adminDir); err != nil {
			return fmt.Errorf("remove stale Git worktree registration %q: %w", adminDir, err)
		}
		removed++
	}
	if removed == 0 {
		return fmt.Errorf("could not locate Git administrative registration for worktree %q", worktreePath)
	}
	return nil
}

func worktreeAdminMatchesPath(adminDir, wantPath string) (bool, error) {
	raw, err := os.ReadFile(filepath.Join(adminDir, "gitdir"))
	if err != nil {
		return false, err
	}
	gitdir := strings.TrimSpace(string(raw))
	if gitdir == "" {
		return false, nil
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(adminDir, gitdir)
	}
	if filepath.Base(gitdir) != ".git" {
		return false, nil
	}
	return pathutil.CleanPath(filepath.Dir(gitdir), pathutil.CanonicalAbs) == wantPath, nil
}
