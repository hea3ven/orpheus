package branchsync

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/workflow/revision"
)

// TaskBranchUpdatePolicy controls whether a clean integration-branch merge is applied.
type TaskBranchUpdatePolicy string

const (
	// TaskBranchUpdateAlways applies and pushes clean integration-branch merges.
	TaskBranchUpdateAlways TaskBranchUpdatePolicy = "always"

	// TaskBranchUpdateConflictsOnly leaves conflict-free task branches unchanged.
	TaskBranchUpdateConflictsOnly TaskBranchUpdatePolicy = "conflicts_only"
)

// TaskBranchSyncStatus describes whether a PR branch changed during sync.
type TaskBranchSyncStatus string

const (
	// TaskBranchSyncAlreadyCurrent means the task branch already contains origin/default.
	TaskBranchSyncAlreadyCurrent TaskBranchSyncStatus = "already_current"

	// TaskBranchSyncUpdated means origin/default was merged and the task branch was pushed.
	TaskBranchSyncUpdated TaskBranchSyncStatus = "updated"

	// TaskBranchSyncConflicted means origin/default was merged into the task branch
	// and left conflicts for an agent to resolve.
	TaskBranchSyncConflicted TaskBranchSyncStatus = "conflicted"

	// TaskBranchSyncConflictFree means origin/default would merge without conflicts,
	// so the conflicts-only policy left the task branch unchanged.
	TaskBranchSyncConflictFree TaskBranchSyncStatus = "conflict_free"
)

// TaskBranchSyncOptions describes a PR branch update from the registered default branch.
type TaskBranchSyncOptions struct {
	RepoPath      string
	DefaultBranch string
	Branch        string
	Worktree      string
	UpdatePolicy  TaskBranchUpdatePolicy
}

// TaskBranchSyncResult reports the local branch state after sync.
type TaskBranchSyncResult struct {
	Status        TaskBranchSyncStatus
	Branch        string
	DefaultBranch string
	PreviousHead  string
	Head          string
	ConflictFiles []string
}

// HasUnresolvedConflicts reports whether merge verification left unresolved
// conflict files in the checkout.
func (r TaskBranchSyncResult) HasUnresolvedConflicts() bool {
	return r.Status == TaskBranchSyncConflicted && len(r.ConflictFiles) > 0
}

// TaskBranchConflictCheckpoint identifies the exact local and remote state
// before a merge that may leave a conflicted worktree.
type TaskBranchConflictCheckpoint struct {
	LocalHead   string
	RemoteHead  string
	MergeSource string
}

// InspectTaskBranchConflictCheckpoint fetches and observes the heads required
// for a durable conflict-recovery checkpoint without starting a merge.
func InspectTaskBranchConflictCheckpoint(ctx context.Context, git Git, opts TaskBranchSyncOptions) (TaskBranchConflictCheckpoint, error) {
	plan, err := newTaskBranchSyncPlan(git, opts)
	if err != nil {
		return TaskBranchConflictCheckpoint{}, err
	}
	if err := prepareTaskBranchSync(ctx, git, plan); err != nil {
		return TaskBranchConflictCheckpoint{}, err
	}
	if _, err := tasktarget.FetchDefaultBranchRef(ctx, git, plan.Worktree, plan.DefaultBranch); err != nil {
		return TaskBranchConflictCheckpoint{}, err
	}

	local, err := git.HeadCommit(ctx, plan.Worktree)
	if err != nil {
		return TaskBranchConflictCheckpoint{}, err
	}
	remote, err := git.ResolveRef(ctx, plan.Worktree, "refs/remotes/origin/"+plan.Branch)
	if err != nil {
		return TaskBranchConflictCheckpoint{}, fmt.Errorf("inspect remote task branch: %w", err)
	}
	mergeSource, err := git.ResolveRef(ctx, plan.Worktree, "refs/remotes/origin/"+plan.DefaultBranch)
	if err != nil {
		return TaskBranchConflictCheckpoint{}, fmt.Errorf("inspect default merge source: %w", err)
	}
	return TaskBranchConflictCheckpoint{LocalHead: local, RemoteHead: remote, MergeSource: mergeSource}, nil
}

// InspectRemoteTaskBranchHead fetches and returns the current remote task
// branch head without changing the local checkout.
func InspectRemoteTaskBranchHead(ctx context.Context, git RemoteGit, opts TaskBranchSyncOptions) (string, error) {
	plan, err := newTaskBranchSyncPlan(git, opts)
	if err != nil {
		return "", err
	}
	return git.RemoteHead(ctx, plan.Worktree, plan.Branch)
}

// InspectTaskBranchConflictRollbackEligibility proves the current checkout is
// the recorded merge operation before any destructive rollback.
func InspectTaskBranchConflictRollbackEligibility(ctx context.Context, git RecoveryGit, opts TaskBranchSyncOptions, checkpoint TaskBranchConflictCheckpoint, localCompletedHead string) error {
	plan, err := newTaskBranchSyncPlan(git, opts)
	if err != nil {
		return err
	}
	if err := validateTaskBranchSyncCheckout(ctx, git, plan); err != nil {
		return err
	}
	head, err := git.HeadCommit(ctx, plan.Worktree)
	if err != nil {
		return err
	}
	if strings.TrimSpace(localCompletedHead) != "" {
		if head != strings.TrimSpace(localCompletedHead) {
			return fmt.Errorf("local completed head is %s, got %s", localCompletedHead, head)
		}
		return revision.RequireClean(ctx, git, plan.Worktree, "inspect sync conflict recovery")
	}
	if head != strings.TrimSpace(checkpoint.LocalHead) {
		return fmt.Errorf("merge head parent is %s, got %s", checkpoint.LocalHead, head)
	}
	mergeHead, err := git.ResolveRef(ctx, plan.Worktree, "MERGE_HEAD")
	if err != nil {
		return errors.New("recorded merge state is not in progress")
	}
	if mergeHead != strings.TrimSpace(checkpoint.MergeSource) {
		return fmt.Errorf("merge source is %s, expected recorded source %s", mergeHead, checkpoint.MergeSource)
	}
	return nil
}

// RollbackTaskBranchConflictResolution restores a clean pre-resolution
// checkout. Callers must prove ownership and unchanged remote state first.
func RollbackTaskBranchConflictResolution(ctx context.Context, git RecoveryGit, opts TaskBranchSyncOptions, checkpoint TaskBranchConflictCheckpoint) error {
	plan, err := newTaskBranchSyncPlan(git, opts)
	if err != nil {
		return err
	}
	if err := validateTaskBranchSyncCheckout(ctx, git, plan); err != nil {
		return err
	}
	if err := git.AbortMerge(ctx, plan.Worktree); err != nil {
		// A resolver can have completed the merge locally. Resetting is still
		// safe only because the workflow verified the recorded operation first.
		if resetErr := git.ResetHard(ctx, plan.Worktree, checkpoint.LocalHead); resetErr != nil {
			return fmt.Errorf("abort merge and reset checkpoint: %w", errors.Join(err, resetErr))
		}
	} else if err := git.ResetHard(ctx, plan.Worktree, checkpoint.LocalHead); err != nil {
		return fmt.Errorf("reset checkpoint: %w", err)
	}
	if err := git.CleanFiles(ctx, plan.Worktree); err != nil {
		return fmt.Errorf("clean checkpoint worktree: %w", err)
	}
	return VerifyTaskBranchConflictRollback(ctx, git, opts, checkpoint)
}

// VerifyTaskBranchConflictRollback checks the exact safe rollback postcondition.
func VerifyTaskBranchConflictRollback(ctx context.Context, git RecoveryGit, opts TaskBranchSyncOptions, checkpoint TaskBranchConflictCheckpoint) error {
	plan, err := newTaskBranchSyncPlan(git, opts)
	if err != nil {
		return err
	}
	if err := validateTaskBranchSyncCheckout(ctx, git, plan); err != nil {
		return err
	}
	if err := git.FetchBranch(ctx, plan.Worktree, plan.Branch); err != nil {
		return fmt.Errorf("inspect remote task branch: %w", err)
	}
	head, err := git.HeadCommit(ctx, plan.Worktree)
	if err != nil {
		return err
	}
	if head != strings.TrimSpace(checkpoint.LocalHead) {
		return fmt.Errorf("checkpoint head is %s, got %s", checkpoint.LocalHead, head)
	}
	if git.MergeActive(ctx, plan.Worktree) {
		return errors.New("merge state remains after rollback")
	}
	if err := revision.RequireClean(ctx, git, plan.Worktree, "verify sync conflict rollback"); err != nil {
		return err
	}
	remote, err := git.ResolveRef(ctx, plan.Worktree, "refs/remotes/origin/"+plan.Branch)
	if err != nil {
		return fmt.Errorf("verify remote task branch: %w", err)
	}
	if remote != strings.TrimSpace(checkpoint.RemoteHead) {
		return fmt.Errorf("remote task branch changed from checkpoint %s to %s", checkpoint.RemoteHead, remote)
	}
	return nil
}

type taskBranchSyncPlan struct {
	RepoPath      string
	DefaultBranch string
	Branch        string
	Worktree      string
	UpdatePolicy  TaskBranchUpdatePolicy
}

// BeginTaskBranchConflictResolution fetches origin branches and attempts to
// merge origin/default into a task branch, leaving merge conflicts in the
// worktree when the merge cannot be completed automatically.
func BeginTaskBranchConflictResolution(ctx context.Context, git Git,
	opts TaskBranchSyncOptions,
) (TaskBranchSyncResult, error) {
	plan, err := newTaskBranchSyncPlan(git, opts)
	if err != nil {
		return TaskBranchSyncResult{}, err
	}
	result := newTaskBranchSyncResult(plan)

	if err := prepareTaskBranchSync(ctx, git, plan); err != nil {
		return TaskBranchSyncResult{}, err
	}
	if _, err := tasktarget.FetchDefaultBranchRef(ctx, git, plan.Worktree, plan.DefaultBranch); err != nil {
		return TaskBranchSyncResult{}, err
	}
	return beginFetchedTaskBranchConflictResolution(ctx, git, plan, result)
}

// CommitTaskBranchConflictResolution verifies and commits a resolved merge
// without a remote side effect. It is the durable boundary before push intent.
func CommitTaskBranchConflictResolution(ctx context.Context, git ResolutionGit, opts TaskBranchSyncOptions, conflictFiles []string) (TaskBranchSyncResult, error) {
	plan, err := newTaskBranchSyncPlan(git, opts)
	if err != nil {
		return TaskBranchSyncResult{}, err
	}
	result := newTaskBranchSyncResult(plan)
	if err := validateTaskBranchSyncCheckout(ctx, git, plan); err != nil {
		return TaskBranchSyncResult{}, err
	}
	head, unresolved, err := git.CommitResolution(ctx, plan.Worktree, plan.Branch, conflictFiles)
	if err != nil {
		return TaskBranchSyncResult{}, err
	}
	if len(unresolved) > 0 {
		result.Status = TaskBranchSyncConflicted
		result.ConflictFiles = unresolved
		return result, fmt.Errorf("complete conflict resolution for task branch %q: unresolved merge conflicts remain: %s", plan.Branch, strings.Join(unresolved, ", "))
	}
	result.Status, result.Head = TaskBranchSyncUpdated, head
	return result, nil
}

// PushCommittedTaskBranchConflictResolution pushes a previously committed
// resolved merge and records the post-push local head for workflow verification.
func PushCommittedTaskBranchConflictResolution(ctx context.Context, git Git, opts TaskBranchSyncOptions) (TaskBranchSyncResult, error) {
	plan, err := newTaskBranchSyncPlan(git, opts)
	if err != nil {
		return TaskBranchSyncResult{}, err
	}
	if err := validateTaskBranchSyncCheckout(ctx, git, plan); err != nil {
		return TaskBranchSyncResult{}, err
	}
	if err := revision.RequireClean(ctx, git, plan.Worktree, "resolved task branch merge push"); err != nil {
		return TaskBranchSyncResult{}, err
	}
	if err := git.PushTaskBranch(ctx, plan.Worktree, plan.Branch); err != nil {
		return TaskBranchSyncResult{}, err
	}
	head, err := git.HeadCommit(ctx, plan.Worktree)
	if err != nil {
		return TaskBranchSyncResult{}, err
	}
	result := newTaskBranchSyncResult(plan)
	result.Status, result.Head = TaskBranchSyncUpdated, head
	return result, nil
}

func newTaskBranchSyncResult(plan taskBranchSyncPlan) TaskBranchSyncResult {
	return TaskBranchSyncResult{
		Branch:        plan.Branch,
		DefaultBranch: plan.DefaultBranch,
		ConflictFiles: []string{},
	}
}

func prepareTaskBranchSync(ctx context.Context, git Git, plan taskBranchSyncPlan) error {
	if err := validateTaskBranchSyncCheckout(ctx, git, plan); err != nil {
		return err
	}
	if err := revision.RequireClean(ctx, git, plan.Worktree, "task sync branch update"); err != nil {
		return err
	}
	taskBranchFetched, err := git.FetchTaskBranch(ctx, plan.Worktree, plan.Branch)
	if err != nil {
		return err
	}
	if !taskBranchFetched {
		return nil
	}
	if err := git.FastForwardFromOrigin(ctx, plan.Worktree, plan.Branch); err != nil {
		return err
	}
	return revision.RequireClean(ctx, git, plan.Worktree, "task sync branch update")
}

func beginFetchedTaskBranchConflictResolution(ctx context.Context, git MergeGit,
	plan taskBranchSyncPlan,
	result TaskBranchSyncResult,
) (TaskBranchSyncResult, error) {

	previousHead, err := git.HeadCommit(ctx, plan.Worktree)
	if err != nil {
		return TaskBranchSyncResult{}, err
	}
	result.PreviousHead = previousHead

	remoteRef := "refs/remotes/origin/" + plan.DefaultBranch
	containsDefault, err := git.Contains(ctx, plan.Worktree, "HEAD", remoteRef)
	if err != nil {
		return TaskBranchSyncResult{}, err
	}
	if containsDefault {
		result.Status = TaskBranchSyncAlreadyCurrent
		result.Head = previousHead
		return result, nil
	}

	if plan.UpdatePolicy == TaskBranchUpdateConflictsOnly {
		err := git.CheckMerge(ctx, plan.Worktree, remoteRef)
		if err == nil {
			result.Status = TaskBranchSyncConflictFree
			result.Head = previousHead
			return result, nil
		}
		if !errors.Is(err, gitmeta.ErrMergeConflict) {
			return TaskBranchSyncResult{}, err
		}
	}
	return mergeTaskBranchFromDefault(ctx, git, plan, result)
}

func mergeTaskBranchFromDefault(ctx context.Context, git MergeGit,
	plan taskBranchSyncPlan,
	result TaskBranchSyncResult,
) (TaskBranchSyncResult, error) {
	before := gitmeta.CheckoutIdentity{Ref: "refs/heads/" + plan.Branch, Commit: result.PreviousHead}
	head, err := git.Merge(ctx, plan.Worktree, plan.DefaultBranch, before)
	if err != nil {
		if errors.Is(err, gitmeta.ErrMergeConflict) {
			conflictFiles, filesErr := git.UnmergedFiles(ctx, plan.Worktree)
			if filesErr != nil {
				return TaskBranchSyncResult{}, filesErr
			}
			result.Status = TaskBranchSyncConflicted
			result.Head = result.PreviousHead
			result.ConflictFiles = conflictFiles
			return result, nil
		}
		return TaskBranchSyncResult{}, err
	}
	if err := revision.RequireClean(ctx, git, plan.Worktree, "task sync branch update"); err != nil {
		return TaskBranchSyncResult{}, err
	}
	result.Status = TaskBranchSyncUpdated
	result.Head = head
	return result, nil
}

func newTaskBranchSyncPlan(git interface{ CanonicalPath(string) (string, error) }, opts TaskBranchSyncOptions) (taskBranchSyncPlan, error) {
	policy := opts.UpdatePolicy
	if policy == "" {
		policy = TaskBranchUpdateAlways
	}

	repoPath, err := tasktarget.CanonicalRepoPath(opts.RepoPath, git.CanonicalPath)
	if err != nil {
		return taskBranchSyncPlan{}, err
	}
	worktree, err := tasktarget.CanonicalRepoPath(opts.Worktree, git.CanonicalPath)
	if err != nil {
		return taskBranchSyncPlan{}, fmt.Errorf("task branch worktree: %w", err)
	}

	return taskBranchSyncPlan{
		RepoPath:      repoPath,
		DefaultBranch: strings.TrimSpace(opts.DefaultBranch),
		Branch:        strings.TrimSpace(opts.Branch),
		Worktree:      worktree,
		UpdatePolicy:  policy,
	}, nil
}

func validateTaskBranchSyncCheckout(ctx context.Context, git CheckoutGit, plan taskBranchSyncPlan) error {
	repoCommonDir, err := validateTaskBranchSyncRegisteredRepo(ctx, git, plan)
	if err != nil {
		return err
	}
	if err := validateTaskBranchSyncWorktree(ctx, git, plan, repoCommonDir); err != nil {
		return err
	}
	current, err := git.CurrentBranch(ctx, plan.Worktree)
	if err != nil {
		return fmt.Errorf("sync task branch %q: inspect current branch: %w", plan.Branch, err)
	}
	if current != plan.Branch {
		return fmt.Errorf("sync task branch %q: worktree %q is on branch %q", plan.Branch, plan.Worktree, current)
	}
	return nil
}

func validateTaskBranchSyncRegisteredRepo(ctx context.Context, git CheckoutGit, plan taskBranchSyncPlan) (string, error) {
	repoRoot, err := git.WorktreeRoot(ctx, plan.RepoPath)
	if err != nil {
		return "", fmt.Errorf("sync task branch %q: inspect registered repo root %q: %w", plan.Branch, plan.RepoPath, err)
	}
	if repoRoot != plan.RepoPath {
		return "", fmt.Errorf(
			"sync task branch %q: registered repo path %q resolves to Git root %q; register the repository root before syncing PR branches",
			plan.Branch,
			plan.RepoPath,
			repoRoot,
		)
	}
	if err := gitmeta.CheckBranchRef(ctx, git, repoRoot, "task branch", plan.Branch); err != nil {
		return "", fmt.Errorf("sync task branch %q: %w", plan.Branch, err)
	}
	if err := gitmeta.CheckBranchRef(ctx, git, repoRoot, "default branch", plan.DefaultBranch); err != nil {
		return "", fmt.Errorf("sync task branch %q: %w", plan.Branch, err)
	}
	if err := tasktarget.CheckOrigin(ctx, git, repoRoot, "task sync branch updates"); err != nil {
		return "", fmt.Errorf("sync task branch %q: %w", plan.Branch, err)
	}
	repoCommonDir, err := git.CommonDir(ctx, repoRoot)
	if err != nil {
		return "", fmt.Errorf("sync task branch %q: inspect registered repo common Git dir: %w", plan.Branch, err)
	}
	return repoCommonDir, nil
}

func validateTaskBranchSyncWorktree(ctx context.Context, git CheckoutGit, plan taskBranchSyncPlan, repoCommonDir string) error {
	worktreeRootPath, err := git.WorktreeRoot(ctx, plan.Worktree)
	if err != nil {
		return fmt.Errorf("sync task branch %q: inspect worktree %q: %w", plan.Branch, plan.Worktree, err)
	}
	if worktreeRootPath != plan.Worktree {
		return fmt.Errorf(
			"sync task branch %q: worktree %q resolves to Git root %q; expected the worktree root itself",
			plan.Branch,
			plan.Worktree,
			worktreeRootPath,
		)
	}
	worktreeCommonDir, err := git.CommonDir(ctx, plan.Worktree)
	if err != nil {
		return fmt.Errorf("sync task branch %q: inspect worktree common Git dir: %w", plan.Branch, err)
	}
	if worktreeCommonDir != repoCommonDir {
		return fmt.Errorf(
			"sync task branch %q: worktree %q points at Git common dir %q; expected %q",
			plan.Branch,
			plan.Worktree,
			worktreeCommonDir,
			repoCommonDir,
		)
	}
	return nil
}

// LocalSyncPreconditionKind classifies a direct-sync failure detected before
// any checkout mutation is attempted.
type LocalSyncPreconditionKind uint8

const (
	LocalSyncDirtyRepoCheckout LocalSyncPreconditionKind = iota + 1
	LocalSyncDirtyWorktree
	LocalSyncFetchFailed
	LocalSyncDestinationAdvanced
)

// LocalSyncPreconditionError identifies a direct-sync failure that occurred
// before checkout mutation so callers can report actionable retry guidance
// without entering publication recovery.
type LocalSyncPreconditionError struct {
	Kind        LocalSyncPreconditionKind
	Directory   string
	Destination string
	Err         error
}

func (e *LocalSyncPreconditionError) Error() string { return e.Err.Error() }

func (e *LocalSyncPreconditionError) Unwrap() error { return e.Err }

// PreparedLocalTaskBranchSync carries validated, non-mutating direct-sync
// preconditions so callers can record recovery intent only before a checkout
// mutation is actually attempted.
type PreparedLocalTaskBranchSync struct {
	plan           taskBranchSyncPlan
	previousHead   string
	alreadyCurrent bool
}

// AlreadyCurrent reports whether the task branch already contains origin/default,
// meaning no merge or checkout mutation is needed.
func (p PreparedLocalTaskBranchSync) AlreadyCurrent() bool {
	return p.alreadyCurrent
}

// PreviousHead returns the task branch HEAD observed before any merge.
func (p PreparedLocalTaskBranchSync) PreviousHead() string {
	return p.previousHead
}

// PrepareLocalTaskBranchSync validates all non-mutating direct-sync
// preconditions without modifying any checkout. Only the destination ref is
// fetched; the remote task branch is never fetched, fast-forwarded, or pushed.
func PrepareLocalTaskBranchSync(ctx context.Context, git LocalGit, opts TaskBranchSyncOptions, destinationCommit string) (PreparedLocalTaskBranchSync, error) {
	plan, err := newTaskBranchSyncPlan(git, opts)
	if err != nil {
		return PreparedLocalTaskBranchSync{}, err
	}
	if err := validateTaskBranchSyncCheckout(ctx, git, plan); err != nil {
		return PreparedLocalTaskBranchSync{}, err
	}
	if err := requireCleanForLocalSync(ctx, git, plan.Worktree, plan.Worktree == plan.RepoPath); err != nil {
		return PreparedLocalTaskBranchSync{}, err
	}
	if plan.RepoPath != plan.Worktree {
		if err := requireCleanForLocalSync(ctx, git, plan.RepoPath, true); err != nil {
			return PreparedLocalTaskBranchSync{}, err
		}
	}
	destination := "origin/" + plan.DefaultBranch
	if _, err := tasktarget.FetchDefaultBranchRef(ctx, git, plan.Worktree, plan.DefaultBranch); err != nil {
		return PreparedLocalTaskBranchSync{}, &LocalSyncPreconditionError{
			Kind:        LocalSyncFetchFailed,
			Directory:   plan.Worktree,
			Destination: destination,
			Err:         err,
		}
	}
	actual, err := git.Resolve(ctx, plan.Worktree, "refs/remotes/origin/"+plan.DefaultBranch)
	if err != nil {
		return PreparedLocalTaskBranchSync{}, err
	}
	if actual != destinationCommit {
		return PreparedLocalTaskBranchSync{}, &LocalSyncPreconditionError{
			Kind:        LocalSyncDestinationAdvanced,
			Directory:   plan.RepoPath,
			Destination: destination,
			Err:         errors.New("destination advanced; retry task run to synchronize before delivery"),
		}
	}
	previousHead, err := git.HeadCommit(ctx, plan.Worktree)
	if err != nil {
		return PreparedLocalTaskBranchSync{}, err
	}
	remoteRef := "refs/remotes/origin/" + plan.DefaultBranch
	containsDefault, err := git.Contains(ctx, plan.Worktree, "HEAD", remoteRef)
	if err != nil {
		return PreparedLocalTaskBranchSync{}, err
	}
	return PreparedLocalTaskBranchSync{
		plan:           plan,
		previousHead:   previousHead,
		alreadyCurrent: containsDefault,
	}, nil
}

func requireCleanForLocalSync(ctx context.Context, git revision.Changes, dir string, isRepoCheckout bool) error {
	err := revision.RequireClean(ctx, git, dir, "direct publication sync")
	if err == nil {
		return nil
	}
	if !errors.Is(err, revision.ErrCheckoutDirty) {
		return err
	}
	kind := LocalSyncDirtyWorktree
	if isRepoCheckout {
		kind = LocalSyncDirtyRepoCheckout
	}
	return &LocalSyncPreconditionError{
		Kind:      kind,
		Directory: dir,
		Err:       err,
	}
}

// ExecuteLocalTaskBranchSync performs the local merge for a prepared direct
// sync. Callers must persist recovery intent before invoking this function
// when !prepared.AlreadyCurrent().
func ExecuteLocalTaskBranchSync(ctx context.Context, git MergeGit, prepared PreparedLocalTaskBranchSync) (TaskBranchSyncResult, error) {
	result := newTaskBranchSyncResult(prepared.plan)
	result.PreviousHead = prepared.previousHead
	if prepared.alreadyCurrent {
		result.Status = TaskBranchSyncAlreadyCurrent
		result.Head = prepared.previousHead
		return result, nil
	}
	return mergeTaskBranchFromDefault(ctx, git, prepared.plan, result)
}
