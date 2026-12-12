package preparation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/readiness"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskbranch"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// Backend is the task-source capability set needed to plan and activate a checkout.
type Backend interface {
	task.DispatchBackend
	task.Lister
}

func (s *Service) planOperation() phaseexec.Operation {
	return phaseexec.Operation{Name: "plan task checkout", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		snapshot := *current
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			intent, err := s.planCheckoutPhase(ctx, snapshot)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			s.intent = &intent
			return phaseexec.Result{}
		}}, nil
	}}
}

func (s *Service) planCheckoutPhase(ctx context.Context, current work.State) (Intent, error) {
	span := logging.Start(ctx, s.Logger, "dispatch setup",
		slog.String("component", "workflow"),
		slog.String("operation", "task_dispatch"),
		slog.String("repo_id", s.Repository.ID),
		slog.String("task_id", s.Task.ID),
	)
	intent, err := s.planCheckout(ctx, current)
	if err != nil {
		span.FinishError(ctx, err)
		return Intent{}, err
	}
	span.Finish(ctx, logging.StatusSuccess,
		slog.String("target_kind", string(intent.TargetKind)),
		slog.Bool("review_follow_up", s.FollowUp != nil),
	)
	return intent, nil
}

func (s *Service) planCheckout(ctx context.Context, current work.State) (Intent, error) {
	if s.Backend == nil {
		return Intent{}, errors.New("task dispatch backend is required")
	}
	w := current.ActiveWorkflow()
	if w == nil {
		return Intent{}, errors.New("preparation requires an active workflow")
	}
	view, err := taskstate.Project(current)
	if err != nil {
		return Intent{}, err
	}
	if active, ok := taskstate.ActiveRun(view); ok {
		return Intent{}, s.activeDispatchRunError(active)
	}
	if _, hasRun := taskstate.LatestRun(view); hasRun && strings.TrimSpace(view.BaselineCommit) == "" {
		return Intent{}, fmt.Errorf("task %s has prior run history but no recorded task baseline; preserve the checkout and explicitly repair the baseline before retrying", s.Task.ID)
	}
	if err := s.validateInitialParent(ctx, s.Task); err != nil {
		return Intent{}, err
	}
	if s.FollowUp == nil {
		if err := validateExternalReference(s.Repository, s.Task); err != nil {
			return Intent{}, err
		}
	}

	repoRootMode := w.Config.IsRepoRoot()
	lockedTarget, hasLockedTarget, err := resolveLockedTarget(s.Repository, s.Task, view, s.Paths, repoRootMode)
	if err != nil {
		return Intent{}, err
	}
	if s.FollowUp != nil && !hasLockedTarget {
		return Intent{}, fmt.Errorf("task %s follow-up cannot preserve target: taskstate target is missing", s.Task.ID)
	}

	expected, targetKind, err := expectedSetup(s.Paths, s.Repository, s.Task, lockedTarget, hasLockedTarget, repoRootMode)
	if err != nil {
		return Intent{}, err
	}
	if targetKind == tasktarget.TargetMainSolo {
		return Intent{}, errors.New("recorded repository-root context is on the default branch; preserve its files and repair the task context before dispatching on a task branch")
	}
	continuing := s.continuingRepoRootRun(view, s.Task, expected, targetKind)
	restarted := w.ResetRequestedAt != nil || (view.CurrentWorkflow > 0 && w.Context() != nil)
	metadataSyncPending := pendingCrossModeMetadataSync(s.Paths, current, s.Task, expected)
	if err := ensureEligible(s.Paths, s.Task, expected, s.Repository, repoRootMode, s.FollowUp != nil || continuing || restarted, metadataSyncPending); err != nil {
		return Intent{}, err
	}
	if err := s.checkCheckoutOwnership(ctx, targetKind, expected); err != nil {
		return Intent{}, err
	}
	return Intent{
		Expected:     expected,
		TargetKind:   targetKind,
		AllowDirty:   s.FollowUp != nil || continuing,
		OwnedContext: metadataMatches(s.Paths, s.Task.OrpheusMetadata(), expected) || metadataSyncPending,
	}, nil
}

// pendingCrossModeMetadataSync reports whether a cross-mode reset already
// established the new checkout context in local workflow state, but task-source
// metadata still records the pre-migration checkout because MarkInProgress
// failed or was interrupted before completing.
func pendingCrossModeMetadataSync(paths state.Paths, current work.State, item task.Task, expected gitmeta.TaskWorktreeSetupResult) bool {
	w := current.ActiveWorkflow()
	if w == nil || len(current.Workflows) < 2 {
		return false
	}
	prep, ok := w.LastPhase().(*work.PreparationPhase)
	if !ok || prep == nil || prep.ResetTarget == nil || prep.Context == nil || prep.EstablishedAt == nil {
		return false
	}
	if strings.TrimSpace(prep.Context.TaskBranch) != expected.Branch ||
		pathutil.CleanPath(prep.Context.Directory, paths.CanonicalPath) != pathutil.CleanPath(expected.WorktreePath, paths.CanonicalPath) {
		return false
	}
	var prev *work.WorkContext
	for i := len(current.Workflows) - 2; i >= 0; i-- {
		if c := current.Workflows[i].Context(); c != nil {
			prev = c
			break
		}
	}
	if prev == nil {
		return false
	}
	if pathutil.CleanPath(prev.Directory, paths.CanonicalPath) == pathutil.CleanPath(expected.WorktreePath, paths.CanonicalPath) {
		return false
	}
	return metadataMatches(paths, item.OrpheusMetadata(), gitmeta.TaskWorktreeSetupResult{
		Branch:       prev.TaskBranch,
		WorktreePath: prev.Directory,
	})
}

func (s *Service) checkCheckoutOwnership(ctx context.Context, targetKind tasktarget.TargetKind, expected gitmeta.TaskWorktreeSetupResult) error {
	if targetKind == tasktarget.TargetWorktreeTeam || targetKind == tasktarget.TargetRepoRootTeam {
		if err := tasktarget.CheckBranchOwnership(ctx, s.Backend, s.Task.ID, expected.Branch); err != nil {
			return err
		}
	}
	if targetKind == tasktarget.TargetMainSolo || targetKind == tasktarget.TargetRepoRootTeam {
		if err := tasktarget.CheckRepoRootAvailable(ctx, s.Paths, s.Backend, s.Repository, s.Task.ID, expected); err != nil {
			return err
		}
	}
	return nil
}

// Initial eligibility may have been read before another command blocked the
// parent. Recheck under the dispatch mutation lock, never using related rows
// from the preloaded task. Existing in-progress retries retain their policy.
func (s *Service) validateInitialParent(ctx context.Context, item task.Task) error {
	parentID := strings.TrimSpace(item.Relations.ParentID)
	if item.Status != task.StatusOpen || parentID == "" {
		return nil
	}
	reader := s.Parents
	if reader == nil {
		reader = s.Backend
	}
	parent, err := reader.Get(ctx, parentID)
	if err != nil {
		return fmt.Errorf("cannot inspect immediate parent epic %s before dispatching %s: %w", parentID, item.ID, err)
	}
	gate := readiness.EvaluateParentEpicGate(item, []task.Task{parent})
	if gate.State != readiness.ParentEpicGateAllowed {
		return fmt.Errorf("task %s is not eligible for dispatch: %s", item.ID, gate.Detail())
	}
	return nil
}

// Continuing an unfinished implementation reuses the files, not the agent session.
// Backend metadata alone cannot authorize dirty reuse without local run history.
func (s *Service) continuingRepoRootRun(history taskstate.TaskState, taskItem task.Task, expected gitmeta.TaskWorktreeSetupResult, targetKind tasktarget.TargetKind) bool {
	if targetKind != tasktarget.TargetMainSolo && targetKind != tasktarget.TargetRepoRootTeam {
		return false
	}
	latest, ok := taskstate.LatestRun(history)
	if !ok || latest.Status == taskstate.RunStatusSucceeded && latest.Completion != nil {
		return false
	}
	switch latest.Status {
	case taskstate.RunStatusSucceeded, taskstate.RunStatusFailed, taskstate.RunStatusInterrupted:
	default:
		return false
	}
	facts, hasFacts := taskstate.GitFactsFor(s.Paths, history)
	directory, hasDirectory := taskstate.WorkDirectoryFor(s.Paths, history)
	clean := s.Paths.CanonicalPath
	return hasFacts && hasDirectory && strings.TrimSpace(facts.Branch) == expected.Branch &&
		pathutil.CleanPath(facts.Worktree, clean) == pathutil.CleanPath(expected.WorktreePath, clean) &&
		pathutil.CleanPath(directory.Path, clean) == pathutil.CleanPath(expected.WorktreePath, clean) &&
		metadataMatches(s.Paths, taskItem.OrpheusMetadata(), expected)
}

func lockedTargetFromState(paths state.Paths, repo task.Repository, history taskstate.TaskState) (tasktarget.Target, bool, error) {
	locked, ok := taskstate.GitFactsFor(paths, history)
	if !ok {
		return tasktarget.Target{}, false, nil
	}
	branch := strings.TrimSpace(locked.Branch)
	worktree := pathutil.CleanPath(locked.Worktree, paths.CanonicalPath)
	kind := tasktarget.ClassifyRunTarget(paths, repo, branch, worktree)
	if kind == tasktarget.TargetUnknown {
		return tasktarget.Target{}, false, fmt.Errorf(
			"task %s has unsupported taskstate target branch %q and worktree %q",
			history.TaskID,
			locked.Branch,
			locked.Worktree,
		)
	}
	return tasktarget.Target{
		Kind:     kind,
		Branch:   branch,
		Worktree: worktree,
	}, true, nil
}

func resolveLockedTarget(
	repo task.Repository,
	taskItem task.Task,
	history taskstate.TaskState,
	paths state.Paths,
	repoRootMode bool,
) (tasktarget.Target, bool, error) {
	locked, ok, err := lockedTargetFromState(paths, repo, history)
	if err != nil || ok {
		return locked, ok, err
	}

	recorded, ok, err := RecordedMetadataTarget(repo, taskItem, paths)
	if err != nil || !ok {
		return recorded, ok, err
	}
	if recorded.Kind == tasktarget.TargetMainSolo {
		return recorded, true, nil
	}
	if recorded.Kind == tasktarget.TargetRepoRootTeam && !repoRootMode {
		return tasktarget.Target{}, false, repoRootMetadataError(taskItem.ID, taskItem.OrpheusMetadata())
	}
	if recorded.Kind == tasktarget.TargetWorktreeTeam && repoRootMode {
		return tasktarget.Target{}, false, fmt.Errorf(
			"task %s already has recorded worktree target (%s=%q, %s=%q) that conflicts with repo-root workflow configuration; preserve the checkout and repair task metadata or workflow state before retrying",
			taskItem.ID,
			task.MetadataBranch,
			recorded.Branch,
			task.MetadataWorktree,
			recorded.Worktree,
		)
	}
	return recorded, true, nil
}

// RecordedMetadataTarget recovers the target persisted by the backend when Git
// setup and MarkInProgress completed before local workflow state persistence.
// It never renders current configuration, so recorded targets remain
// authoritative after a template change.
func RecordedMetadataTarget(repo task.Repository, taskItem task.Task, paths state.Paths) (tasktarget.Target, bool, error) {
	metadata := taskItem.OrpheusMetadata()
	if !metadata.HasBranch && !metadata.HasWorktree {
		return tasktarget.Target{}, false, nil
	}
	if !metadata.HasBranch || strings.TrimSpace(metadata.Branch) == "" {
		return tasktarget.Target{}, false, fmt.Errorf("task %s has incomplete recorded metadata: %s is missing", taskItem.ID, task.MetadataBranch)
	}
	if !metadata.HasWorktree || strings.TrimSpace(metadata.Worktree) == "" {
		return tasktarget.Target{}, false, fmt.Errorf("task %s has incomplete recorded metadata: %s is missing", taskItem.ID, task.MetadataWorktree)
	}

	targets, err := tasktarget.ExpectedTargetsForTaskBranch(repo, taskItem.ID, metadata.Branch, paths)
	if err != nil {
		return tasktarget.Target{}, false, fmt.Errorf("task %s has invalid recorded metadata target: %w", taskItem.ID, err)
	}
	if strings.TrimSpace(metadata.Branch) == targets.MainSolo.Branch &&
		pathutil.CleanPath(metadata.Worktree, paths.CanonicalPath) == targets.MainSolo.Worktree {
		return targets.MainSolo, true, nil
	}
	target, err := tasktarget.ClassifyMetadataTarget(metadata, targets)
	if err != nil {
		return tasktarget.Target{}, false, fmt.Errorf("task %s has invalid recorded metadata target: %w", taskItem.ID, err)
	}
	return target, true, nil
}

func expectedSetup(
	paths state.Paths,
	repo task.Repository,
	taskItem task.Task,
	lockedTarget tasktarget.Target,
	hasLockedTarget bool,
	repoRootMode bool,
) (gitmeta.TaskWorktreeSetupResult, tasktarget.TargetKind, error) {
	targetKind := tasktarget.TargetWorktreeTeam
	branch := ""
	switch {
	case hasLockedTarget:
		targetKind = lockedTarget.Kind
		branch = lockedTarget.Branch
	case repoRootMode:
		targetKind = tasktarget.TargetRepoRootTeam
	}

	if branch == "" {
		targets, err := tasktarget.ExpectedTargetsForTaskItem(repo, taskItem, paths)
		if err != nil {
			return gitmeta.TaskWorktreeSetupResult{}, tasktarget.TargetUnknown, err
		}
		return selectTargetSetup(targets, targetKind, taskItem.ID)
	}
	targets, err := tasktarget.ExpectedTargetsForTaskBranch(repo, taskItem.ID, branch, paths)
	if err != nil {
		return gitmeta.TaskWorktreeSetupResult{}, tasktarget.TargetUnknown, err
	}
	return selectTargetSetup(targets, targetKind, taskItem.ID)
}

func selectTargetSetup(targets tasktarget.ExpectedTargets, targetKind tasktarget.TargetKind, taskID string) (gitmeta.TaskWorktreeSetupResult, tasktarget.TargetKind, error) {
	var target tasktarget.Target
	switch targetKind {
	case tasktarget.TargetMainSolo:
		target = targets.MainSolo
	case tasktarget.TargetRepoRootTeam:
		target = targets.RepoRootTeam
	case tasktarget.TargetWorktreeTeam:
		target = targets.WorktreeTeam
	default:
		return gitmeta.TaskWorktreeSetupResult{}, tasktarget.TargetUnknown, fmt.Errorf("task %s has unsupported target %q", taskID, targetKind)
	}
	return gitmeta.TaskWorktreeSetupResult{Branch: target.Branch, WorktreePath: target.Worktree}, targetKind, nil
}

func ensureEligible(
	paths state.Paths,
	taskItem task.Task,
	expected gitmeta.TaskWorktreeSetupResult,
	repo task.Repository,
	repoRootMode bool,
	preserveCurrentTarget bool,
	allowPendingCrossModeMetadata bool,
) error {
	metadata := taskItem.OrpheusMetadata()
	if metadata.HasPRURL && strings.TrimSpace(metadata.PRURL) != "" && !preserveCurrentTarget {
		return fmt.Errorf("task %s is not eligible for dispatch: %s is already set", taskItem.ID, task.MetadataPRURL)
	}

	switch taskItem.Status {
	case task.StatusOpen:
		if !preserveCurrentTarget && !repoRootMode && (metadataMatchesRepoRoot(paths, metadata, repo) || metadataMatchesRepoRootTaskBranch(paths, metadata, repo)) {
			return repoRootMetadataError(taskItem.ID, metadata)
		}
		return nil
	case task.StatusInProgress:
		if metadataMatches(paths, metadata, expected) || allowPendingCrossModeMetadata {
			return nil
		}
		if !preserveCurrentTarget && !repoRootMode && (metadataMatchesRepoRoot(paths, metadata, repo) || metadataMatchesRepoRootTaskBranch(paths, metadata, repo)) {
			return repoRootMetadataError(taskItem.ID, metadata)
		}
		target := "the deterministic Orpheus branch/worktree"
		if repoRootMode {
			target = "the task branch/repo root"
		}
		return fmt.Errorf(
			"task %s is in_progress but is not tied to %s: %s",
			taskItem.ID,
			target,
			metadataMismatchDetail(metadata, expected),
		)
	case task.StatusClosed:
		return fmt.Errorf("task %s is not eligible for dispatch: task is closed", taskItem.ID)
	default:
		return fmt.Errorf(
			"task %s is not eligible for dispatch: status %s is not open or Orpheus-owned in_progress",
			taskItem.ID,
			formatField(string(taskItem.Status)),
		)
	}
}

func repoRootMetadataError(taskID string, metadata task.OrpheusMetadata) error {
	return fmt.Errorf(
		"task %s is tied to repository-root metadata (%s=%q, %s=%q) that conflicts with worktree workflow configuration; preserve the checkout and repair task metadata or workflow state before retrying",
		taskID,
		task.MetadataBranch,
		metadata.Branch,
		task.MetadataWorktree,
		metadata.Worktree,
	)
}

func metadataMatches(paths state.Paths, metadata task.OrpheusMetadata, expected gitmeta.TaskWorktreeSetupResult) bool {
	return metadata.HasBranch && strings.TrimSpace(metadata.Branch) == expected.Branch &&
		metadata.HasWorktree && pathutil.CleanPath(metadata.Worktree, paths.CanonicalPath) == pathutil.CleanPath(expected.WorktreePath, paths.CanonicalPath)
}

func metadataMatchesRepoRoot(paths state.Paths, metadata task.OrpheusMetadata, repo task.Repository) bool {
	defaultBranch := strings.TrimSpace(repo.DefaultBranch)
	repoPath := pathutil.CleanPath(repo.Path, paths.CanonicalPath)
	if defaultBranch == "" || repoPath == "" {
		return false
	}
	return metadata.HasBranch && strings.TrimSpace(metadata.Branch) == defaultBranch &&
		metadata.HasWorktree && pathutil.CleanPath(metadata.Worktree, paths.CanonicalPath) == repoPath
}

func metadataMatchesRepoRootTaskBranch(paths state.Paths, metadata task.OrpheusMetadata, repo task.Repository) bool {
	defaultBranch := strings.TrimSpace(repo.DefaultBranch)
	repoPath := pathutil.CleanPath(repo.Path, paths.CanonicalPath)
	branch := strings.TrimSpace(metadata.Branch)
	if defaultBranch == "" || repoPath == "" || branch == "" {
		return false
	}
	return metadata.HasBranch && branch != defaultBranch &&
		metadata.HasWorktree && pathutil.CleanPath(metadata.Worktree, paths.CanonicalPath) == repoPath
}

func (s *Service) activeDispatchRunError(active taskstate.RunAttempt) error {
	statePath, pathErr := taskstate.NewStore(s.Paths).Path(s.Repository.ID, s.Task.ID)
	if pathErr != nil {
		statePath = "the per-task Orpheus state file"
	}
	return fmt.Errorf(
		"latest run attempt %d is still running; "+
			"attached supervision has not recorded a terminal boundary; "+
			"wait for the attached agent to finish or repair %s manually",
		active.Attempt,
		statePath,
	)
}

func metadataMismatchDetail(metadata task.OrpheusMetadata, expected gitmeta.TaskWorktreeSetupResult) string {
	problems := make([]string, 0, 2)
	if !metadata.HasBranch {
		problems = append(problems, task.MetadataBranch+" is missing")
	} else if strings.TrimSpace(metadata.Branch) != expected.Branch {
		problems = append(problems, fmt.Sprintf("%s is %q, expected %q", task.MetadataBranch, metadata.Branch, expected.Branch))
	}
	if !metadata.HasWorktree {
		problems = append(problems, task.MetadataWorktree+" is missing")
	} else if strings.TrimSpace(metadata.Worktree) != expected.WorktreePath {
		problems = append(problems, fmt.Sprintf("%s is %q, expected %q", task.MetadataWorktree, metadata.Worktree, expected.WorktreePath))
	}
	if len(problems) == 0 {
		return "metadata does not match"
	}
	return strings.Join(problems, "; ")
}

func validateExternalReference(repo task.Repository, item task.Task) error {
	title := publication.RequiresExternalRef(repo.TitleTemplate)
	branch := taskbranch.RequiresExternalRef(repo.BranchTemplate)
	if (!title && !branch) || strings.TrimSpace(item.ExternalRef) != "" {
		return nil
	}
	requirement := "publication title template"
	if branch && title {
		requirement = "publication title and task branch templates"
	} else if branch {
		requirement = "task branch template"
	}
	return fmt.Errorf("task run %s: %s requires a task external reference; set it with `orpheus task edit %s --external-ref <reference>`", item.ID, requirement, item.ID)
}

func formatField(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "-"
	}
	return value
}
