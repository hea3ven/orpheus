package preparation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// ResetTargetDirectory computes the destination checkout directory for a reset
// workflow from the previous established checkout and desired WorkflowConfig.
// The task branch never changes during a reset.
func ResetTargetDirectory(paths state.Paths, repo task.Repository, taskID string, previous work.WorkContext, cfg work.WorkflowConfig) (string, error) {
	prevDir := pathutil.CleanPath(previous.Directory, paths.CanonicalPath)
	repoRoot := pathutil.CleanPath(repo.Path, paths.CanonicalPath)
	desiredRepoRoot := cfg.IsRepoRoot()
	if cfg.WorkDirectory == "" {
		// Pre-config format-3 workflows without an explicit mode keep their existing checkout mode.
		desiredRepoRoot = prevDir == repoRoot
	}
	if desiredRepoRoot {
		return repoRoot, nil
	}
	if strings.TrimSpace(previous.TaskBranch) == strings.TrimSpace(repo.DefaultBranch) {
		return "", fmt.Errorf("task %s is on registered default branch %q and cannot migrate to a dedicated worktree during reset", taskID, repo.DefaultBranch)
	}
	targets, err := tasktarget.ExpectedTargetsForTaskBranch(repo, taskID, previous.TaskBranch, paths)
	if err != nil {
		return "", err
	}
	return targets.WorktreeTeam.Worktree, nil
}

// IsWorktreeToRepoRootReset reports whether migrating from sourceDir to targetDir
// moves a dedicated worktree into the registered repository root.
func IsWorktreeToRepoRootReset(paths state.Paths, repo task.Repository, sourceDir, targetDir string) bool {
	repoRoot := pathutil.CleanPath(repo.Path, paths.CanonicalPath)
	src := pathutil.CleanPath(sourceDir, paths.CanonicalPath)
	dst := pathutil.CleanPath(targetDir, paths.CanonicalPath)
	return repoRoot != "" && src != repoRoot && dst == repoRoot
}

func (s *Service) nextReset(ctx context.Context, current work.State) (phaseexec.Selection[Request, ContextEstablished], error) {
	previous := current.ResetContext()
	if previous == nil {
		return phaseexec.Selection[Request, ContextEstablished]{}, errors.New("pending reset has no established checkout")
	}
	git, ok := s.Git.(ResetGit)
	if !ok {
		return phaseexec.Selection[Request, ContextEstablished]{}, errors.New("git adapter does not support workflow reset")
	}
	owner := len(current.Workflows) - 1
	p, _ := current.ActiveWorkflow().LastPhase().(*work.PreparationPhase)
	if p == nil || p.ResetTarget == nil {
		return s.resolveResetSelection(git, owner, *previous, current.ActiveWorkflow().Config)
	}
	return s.applyResetSelection(ctx, git, owner, current, *previous, *p.ResetTarget), nil
}

func (s *Service) resolveResetSelection(git ResetGit, owner int, previous work.WorkContext, cfg work.WorkflowConfig) (phaseexec.Selection[Request, ContextEstablished], error) {
	targetDir, err := ResetTargetDirectory(s.Paths, s.Repository, s.Task.ID, previous, cfg)
	if err != nil {
		return phaseexec.Selection[Request, ContextEstablished]{}, err
	}
	req := WorkflowResetRequest{
		RepoPath:        s.Repository.Path,
		Directory:       previous.Directory,
		TargetDirectory: targetDir,
		Branch:          previous.TaskBranch,
		DefaultBranch:   s.Repository.DefaultBranch,
		Ref:             BaselineRef(s.Repository.ID, s.Task.ID, owner),
	}
	return phaseexec.Run[Request, ContextEstablished](phaseexec.Operation{Name: "resolve workflow reset target", SharedMutation: true, Prepare: func(snapshot *work.State) (phaseexec.Prepared, error) {
		if err := pendingReset(snapshot, owner); err != nil {
			return phaseexec.Prepared{}, err
		}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			return s.runResolveReset(ctx, git, owner, previous, targetDir, req)
		}}, nil
	}}), nil
}

func (s *Service) runResolveReset(ctx context.Context, git ResetGit, owner int, previous work.WorkContext, targetDir string, req WorkflowResetRequest) phaseexec.Result {
	if err := s.checkResetMigrationOwnership(ctx, previous.Directory, targetDir, previous.TaskBranch); err != nil {
		return phaseexec.Result{Err: err}
	}
	resolved, err := ResolveWorkflowReset(ctx, git, req)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	target := work.WorkContext{Directory: targetDir, TaskBranch: previous.TaskBranch, CheckpointRef: resolved.RetainedRef, Baseline: work.CodeIdentity{Commit: resolved.Commit, Tree: resolved.Tree}}
	return phaseexec.Result{Update: func(snapshot *work.State) (bool, error) {
		if err := pendingReset(snapshot, owner); err != nil {
			return false, err
		}
		w := snapshot.ActiveWorkflow()
		if len(w.Phases) != 0 {
			return false, errors.New("reset target requires pending, unresolved Preparation")
		}
		w.Phases = append(w.Phases, &work.PreparationPhase{ResetTarget: &target})
		return true, nil
	}}
}

func (s *Service) applyResetSelection(ctx context.Context, git ResetGit, owner int, current work.State, previous, target work.WorkContext) phaseexec.Selection[Request, ContextEstablished] {
	req := WorkflowResetRequest{
		RepoPath:        s.Repository.Path,
		Directory:       previous.Directory,
		TargetDirectory: target.Directory,
		Branch:          previous.TaskBranch,
		DefaultBranch:   s.Repository.DefaultBranch,
		Ref:             BaselineRef(s.Repository.ID, s.Task.ID, owner),
		Target:          revisions.Record{Commit: target.Baseline.Commit, Tree: target.Baseline.Tree, RetainedRef: target.CheckpointRef},
		RetainCommits:   resetPublicHistory(&current),
	}
	reuse := previous.Directory == target.Directory && s.reusingWorktree(&target)
	return phaseexec.Run[Request, ContextEstablished](phaseexec.Operation{Name: "apply authorized workflow reset", SharedMutation: !reuse, Prepare: func(snapshot *work.State) (phaseexec.Prepared, error) {
		if err := pendingReset(snapshot, owner); err != nil {
			return phaseexec.Prepared{}, err
		}
		if err := s.checkResetMigrationOwnership(ctx, previous.Directory, target.Directory, target.TaskBranch); err != nil {
			return phaseexec.Prepared{}, err
		}
		// The target is already durable. Consume its authorization after Git
		// succeeds, then let the runner save before claiming the source. Keep
		// the migration lock until other tasks can see the new checkout owner.
		if err := ApplyWorkflowReset(ctx, git, req); err != nil {
			return phaseexec.Prepared{}, err
		}
		changed, err := establish(snapshot, &target, time.Now().UTC())
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		return phaseexec.Prepared{Changed: changed, Run: func(ctx context.Context) phaseexec.Result {
			s.reporter().Outcome(progress.Success("Reset checkout to %.7s in %s", target.Baseline.Commit, target.Directory))
			setup := SetupFromContext(target, s.resetSetupLifecycle(previous.Directory, target.Directory))
			return phaseexec.Result{Err: s.activate(ctx, *snapshot, setup, reuse)}
		}}, nil
	}})
}

func (s *Service) resetSetupLifecycle(sourceDir, targetDir string) TaskWorktreeLifecycle {
	cleanTarget := pathutil.CleanPath(targetDir, s.Paths.CanonicalPath)
	if cleanTarget != pathutil.CleanPath(sourceDir, s.Paths.CanonicalPath) &&
		cleanTarget != pathutil.CleanPath(s.Repository.Path, s.Paths.CanonicalPath) {
		return TaskWorktreeLifecycleCreated
	}
	return TaskWorktreeLifecycleReused
}

func (s *Service) checkResetMigrationOwnership(ctx context.Context, sourceDir, targetDir, branch string) error {
	if !IsWorktreeToRepoRootReset(s.Paths, s.Repository, sourceDir, targetDir) {
		return nil
	}
	if s.Backend == nil {
		return errors.New("task dispatch backend is required")
	}
	return tasktarget.CheckRepoRootAvailable(ctx, s.Paths, s.Backend, s.Repository, s.Task.ID, tasktarget.Target{
		Branch:   branch,
		Worktree: targetDir,
	})
}

func pendingReset(snapshot *work.State, owner int) error {
	w := snapshot.ActiveWorkflow()
	if w == nil || owner != len(snapshot.Workflows)-1 || w.ResetRequestedAt == nil || w.Context() != nil {
		return errors.New("workflow reset no longer owns pending Preparation")
	}
	return nil
}

func resetPublicHistory(snapshot *work.State) []string {
	commits := map[string]bool{}
	for _, w := range snapshot.Workflows {
		for _, phase := range w.Phases {
			collectPhasePublicCommits(commits, phase)
		}
	}
	result := make([]string, 0, len(commits))
	for commit := range commits {
		result = append(result, commit)
	}
	slices.Sort(result)
	return result
}

func collectPhasePublicCommits(commits map[string]bool, phase work.Phase) {
	keep := func(code *work.CodeIdentity) {
		if code != nil {
			commits[code.Commit] = true
		}
	}
	switch p := phase.(type) {
	case *work.PublicationPhase:
		if p.Packaging != nil {
			keep(p.Packaging.Public)
		}
		for i := range p.DirectSyncs {
			keep(p.DirectSyncs[i].Result)
			if p.DirectSyncs[i].Recovery != nil {
				keep(&p.DirectSyncs[i].Recovery.Result)
			}
		}
		for i := range p.Integrations {
			keep(p.Integrations[i].Result)
			if p.Integrations[i].Recovery != nil {
				keep(&p.Integrations[i].Recovery.Result)
			}
		}
	case *work.ExternalReviewPhase:
		for _, sync := range p.BranchSyncs {
			if sync.LocalCommit != nil {
				commits[sync.LocalCommit.Head] = true
			}
			commits[sync.Checkpoint.LocalHead] = true
		}
	}
}
