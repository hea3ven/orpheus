package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

// ResetOptions specifies workflow reconfiguration overrides for a scheduled restart.
// Nil fields preserve the previous workflow's setting; empty strings clear overrides.
type ResetOptions struct {
	TaskID         string
	RepoRoot       *bool
	Implementer    *string
	Interactive    *bool
	ReviewPipeline *string
	Delivery       DeliveryOverrides
}

// ResetDisclosure describes authorization for deferred effects, not a baseline preview.
type ResetDisclosure struct {
	TaskID          string
	Title           string
	Directory       string
	TargetDirectory string
	Branch          string
	Changes         string
	PreviousConfig  work.WorkflowConfig
	NextConfig      work.WorkflowConfig
}

// Reset owns confirmation and state-only scheduling. The frontend supplies the
// explicit operator decision; unavailable input never authorizes a restart.
func (s Controller) Reset(ctx context.Context, opts ResetOptions, confirm func(ResetDisclosure) (bool, error)) (bool, error) {
	base, err := s.resolveTask(ctx, opts.TaskID, "task reset", true)
	if err != nil {
		return false, err
	}
	if err := s.validateResetOverrides(base.Source.Repository, base.TaskID(), opts); err != nil {
		return false, err
	}
	disclosure, err := s.inspectResetDisclosure(ctx, base, opts)
	if err != nil {
		return false, err
	}
	if confirm == nil {
		return false, errors.New("workflow reset requires explicit confirmation")
	}
	approved, err := confirm(disclosure)
	if err != nil || !approved {
		return false, err
	}
	return s.scheduleReset(ctx, base, disclosure.NextConfig)
}

func (s Controller) inspectResetDisclosure(ctx context.Context, base resolvedTask, opts ResetOptions) (ResetDisclosure, error) {
	snapshot, err := s.Store.Load(base.RepoID(), base.TaskID())
	if err != nil {
		return ResetDisclosure{}, err
	}
	previous, prevConfig, ok := resetPreviousContext(snapshot.Work)
	if !ok {
		return ResetDisclosure{}, errors.New("workflow reset requires an established task checkout")
	}
	prevConfig = normalizeResetConfig(prevConfig, *previous, base.Source.Repository, s.Paths)
	nextConfig := applyResetOptions(prevConfig, opts)
	if err := opts.Delivery.apply(&nextConfig); err != nil {
		return ResetDisclosure{}, fmt.Errorf("task reset %s: %w", base.TaskID(), err)
	}
	targetDir, err := preparation.ResetTargetDirectory(s.Paths, base.Source.Repository, base.TaskID(), *previous, nextConfig)
	if err != nil {
		return ResetDisclosure{}, err
	}
	if err := s.checkResetRepoRootOwnership(ctx, base, previous.Directory, targetDir, previous.TaskBranch); err != nil {
		return ResetDisclosure{}, err
	}
	git, ok := s.DispatchGit.(preparation.ResetGit)
	if !ok {
		return ResetDisclosure{}, errors.New("git adapter does not support workflow reset")
	}
	changes, err := preparation.InspectWorkflowReset(ctx, git, preparation.WorkflowResetRequest{
		RepoPath:        base.Source.Repository.Path,
		Directory:       previous.Directory,
		TargetDirectory: targetDir,
		Branch:          previous.TaskBranch,
		DefaultBranch:   base.Source.Repository.DefaultBranch,
	})
	if err != nil {
		return ResetDisclosure{}, err
	}
	return ResetDisclosure{
		TaskID:          base.TaskID(),
		Title:           base.Task.Title,
		Directory:       previous.Directory,
		TargetDirectory: targetDir,
		Branch:          previous.TaskBranch,
		Changes:         changes,
		PreviousConfig:  prevConfig,
		NextConfig:      nextConfig,
	}, nil
}

func resetPreviousContext(state *work.State) (*work.WorkContext, work.WorkflowConfig, bool) {
	if state == nil || len(state.Workflows) == 0 {
		return nil, work.WorkflowConfig{}, false
	}
	last := state.Workflows[len(state.Workflows)-1]
	previous := last.Context()
	if previous == nil {
		previous = state.ResetContext()
	}
	if previous == nil {
		return nil, work.WorkflowConfig{}, false
	}
	return previous, last.Config, true
}

func (s Controller) checkResetRepoRootOwnership(ctx context.Context, base resolvedTask, sourceDir, targetDir, branch string) error {
	if !preparation.IsWorktreeToRepoRootReset(s.Paths, base.Source.Repository, sourceDir, targetDir) {
		return nil
	}
	backend, err := s.BackendFactory(base.Source)
	if err != nil {
		return fmt.Errorf("task reset %s: create backend for repo %s: %w", base.TaskID(), base.RepoID(), err)
	}
	return tasktarget.CheckRepoRootAvailable(ctx, s.Paths, backend, base.Source.Repository, base.TaskID(), tasktarget.Target{
		Branch:   branch,
		Worktree: targetDir,
	})
}

func (s Controller) validateResetOverrides(repo task.Repository, taskID string, opts ResetOptions) error {
	if opts.Implementer != nil {
		if trimmed := strings.TrimSpace(*opts.Implementer); trimmed != "" {
			if err := validateWorkflowImplementer(s.Paths, trimmed); err != nil {
				return fmt.Errorf("task reset %s: %w", taskID, err)
			}
		}
	}
	if opts.ReviewPipeline != nil {
		if trimmed := strings.TrimSpace(*opts.ReviewPipeline); trimmed != "" {
			if err := validateWorkflowPipeline(s.Paths, repo, trimmed); err != nil {
				return fmt.Errorf("task reset %s: %w", taskID, err)
			}
		}
	}
	return nil
}

func normalizeResetConfig(cfg work.WorkflowConfig, previous work.WorkContext, repo task.Repository, paths state.Paths) work.WorkflowConfig {
	if cfg.WorkDirectory == "" {
		if pathutil.CleanPath(previous.Directory, paths.CanonicalPath) == pathutil.CleanPath(repo.Path, paths.CanonicalPath) {
			cfg.WorkDirectory = work.WorkDirectoryRepoRoot
		} else {
			cfg.WorkDirectory = work.WorkDirectoryWorktree
		}
	}
	return cfg
}

func applyResetOptions(prev work.WorkflowConfig, opts ResetOptions) work.WorkflowConfig {
	next := prev
	if opts.RepoRoot != nil {
		if *opts.RepoRoot {
			next.WorkDirectory = work.WorkDirectoryRepoRoot
		} else {
			next.WorkDirectory = work.WorkDirectoryWorktree
		}
	}
	if opts.Implementer != nil {
		next.Implementer = strings.TrimSpace(*opts.Implementer)
	}
	if opts.Interactive != nil {
		next.Interactive = *opts.Interactive
	}
	if opts.ReviewPipeline != nil {
		next.ReviewPipeline = strings.TrimSpace(*opts.ReviewPipeline)
	}
	return next
}

func (s Controller) scheduleReset(ctx context.Context, base resolvedTask, config work.WorkflowConfig) (bool, error) {
	selections, err := s.captureExperiments()
	if err != nil {
		return false, err
	}
	// Reuse T12 reconciliation, rather than inventing reset process ownership.
	prepared, err := PrepareTaskRun(ctx, PrepareTaskRunOptions{Runner: s.runner(base.RepoID(), base.TaskID()), Task: base.Task, Probe: s.ProcessProbe, Trigger: "task_reset"})
	if err != nil {
		return false, err
	}
	if _, active := taskstate.ActiveRun(prepared.State); active {
		return false, fmt.Errorf("cannot reset workflow: %s", prepared.Inspection.Advice(base.TaskID(), "implementation", prepared.Route.Attempt))
	}
	if _, active := review.ActiveExecution(prepared.State); active {
		return false, fmt.Errorf("cannot reset workflow: %s", prepared.ReviewInspection.Advice(base.TaskID(), "review", prepared.Route.Attempt))
	}
	if err := s.checkResetResolver(prepared.State); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	err = s.Store.ScheduleReset(base.RepoID(), base.TaskID(), config, selections)
	return err == nil, err
}

func (s Controller) checkResetResolver(snapshot taskstate.TaskState) error {
	execution := activeResetResolverExecution(snapshot)
	if execution == nil || execution.Status != taskstate.RunStatusRunning {
		return nil
	}
	inspection := phaseexec.InspectAttachedExecution(*execution, s.ProcessProbe)
	if inspection.Condition == phaseexec.AttachedExecutionLive || inspection.Condition == phaseexec.AttachedExecutionUnverifiable {
		return fmt.Errorf("cannot reset workflow: %s", inspection.Advice(snapshot.TaskID, "sync resolver", 0))
	}
	return nil
}

func activeResetResolverExecution(snapshot taskstate.TaskState) *taskstate.AgentExecution {
	if exec := activeDirectSyncResolverExecution(snapshot.Work); exec != nil {
		return exec
	}
	if sync := snapshot.ActiveSyncConflict; sync != nil {
		return sync.Execution
	}
	return nil
}

func activeDirectSyncResolverExecution(state *work.State) *taskstate.AgentExecution {
	if state == nil || state.ActiveWorkflow() == nil {
		return nil
	}
	p, ok := state.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	if !ok {
		return nil
	}
	sync := p.LatestSync()
	if sync == nil || sync.Execution == nil {
		return nil
	}
	e := sync.Execution
	if _, running := e.Process.(*work.RunningProcess); !running {
		return nil
	}
	return &taskstate.AgentExecution{Status: taskstate.RunStatusRunning, SupervisorPID: e.SupervisorPID, ChildPID: e.ChildPID}
}
