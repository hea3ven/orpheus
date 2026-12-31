package delivery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// Only a conflict started by this invocation can reach the resolver.
func (s *Service) nextResolver(owner work.AttemptRef, syncIndex int) phaseexec.Operation {
	if s.resolverObserved {
		return s.completeConflictMerge(owner, syncIndex)
	}
	if s.resolverLaunch != nil {
		return s.runResolver(owner, syncIndex)
	}
	return s.prepareResolver(owner, syncIndex)
}

func syncAttemptRef(owner work.AttemptRef, syncIndex int) work.AttemptRef {
	ref := owner
	index := syncIndex
	ref.BranchSync = &index
	return ref
}

func (s *Service) prepareResolver(owner work.AttemptRef, syncIndex int) phaseexec.Operation {
	return operation("prepare direct conflict resolver", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		if syncIndex < 0 || syncIndex >= len(p.DirectSyncs) {
			return phaseexec.Prepared{}, phaseexec.ErrStaleInput
		}
		sync := &p.DirectSyncs[syncIndex]
		opts := branchsync.ConflictResolutionOptions{
			Address:       syncAttemptRef(owner, syncIndex),
			Repository:    s.Source.Repository,
			Task:          s.Task,
			Branch:        w.Context().TaskBranch,
			Worktree:      w.Context().Directory,
			DefaultBranch: sync.Destination.Branch,
			ConflictFiles: append([]string(nil), sync.ConflictFiles...),
		}
		opts.RecordChildPID = func(pid int) error {
			_, err := s.Runner.Commit(context.Background(), change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
				if syncIndex < 0 || syncIndex >= len(p.DirectSyncs) || p.DirectSyncs[syncIndex].Execution == nil || pid <= 0 || p.DirectSyncs[syncIndex].Execution.ChildPID != 0 {
					return false, errors.New("direct resolver child identity changed")
				}
				p.DirectSyncs[syncIndex].Execution.ChildPID = pid
				return true, nil
			}))
			return err
		}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			launch, err := s.ConflictResolver.PrepareSyncConflictResolution(ctx, opts)
			if err == nil {
				s.resolverLaunch = &launch
			}
			return phaseexec.Result{Err: err}
		}}, nil
	})
}

func (s *Service) runResolver(owner work.AttemptRef, syncIndex int) phaseexec.Operation {
	return operation("run direct conflict resolver", owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		if syncIndex < 0 || syncIndex >= len(p.DirectSyncs) {
			return phaseexec.Prepared{}, phaseexec.ErrStaleInput
		}
		launch := *s.resolverLaunch
		execution := launch.Execution
		execution.StartedAt, execution.SupervisorPID, execution.Address = time.Now().UTC(), os.Getpid(), syncAttemptRef(owner, syncIndex)
		observed, err := taskstate.ObservedExecution(execution)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		p.DirectSyncs[syncIndex].Execution = &observed
		return phaseexec.Prepared{Changed: true, ReloadAfterEffect: true, Run: func(ctx context.Context) phaseexec.Result {
			return s.executeDirectResolver(ctx, owner, syncIndex, launch, execution)
		}}, nil
	})
}

func (s *Service) executeDirectResolver(
	ctx context.Context,
	owner work.AttemptRef,
	syncIndex int,
	launch branchsync.PreparedConflictResolution,
	execution taskstate.AgentExecution,
) phaseexec.Result {
	exec := launch.Execute(ctx, execution)
	result := exec.Result
	s.pendingResolver.Retain(ctx, branchsync.PendingConflictResolutionOptions{
		TaskID:        s.Task.ID,
		StartedAt:     execution.StartedAt,
		Execution:     exec,
		Reporter:      s.reporter(),
		DefaultAdvice: s.resolverRetryAdvice(),
	})
	updateApplied := false
	s.afterResolverRun = func(saved work.State, err error) {
		s.settleDirectResolverRun(updateApplied, saved, err)
	}
	if result.Started && result.Exit == nil {
		return phaseexec.Result{Err: errors.Join(result.Err, errors.New("direct resolver has no safe observed exit; publication remains unresolved"))}
	}
	effectErr := directResolverEffectError(result)
	if effectErr == nil {
		s.resolverObserved = true
	}
	return phaseexec.Result{Err: effectErr, Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		if syncIndex < 0 || syncIndex >= len(p.DirectSyncs) || p.DirectSyncs[syncIndex].Execution == nil {
			return false, phaseexec.ErrStaleInput
		}
		err := observeDirectResolverResult(p.DirectSyncs[syncIndex].Execution, result)
		if err == nil {
			updateApplied = true
		}
		return err == nil, err
	})}
}

func (s *Service) settleDirectResolverRun(updateApplied bool, saved work.State, err error) {
	resultSaved := updateApplied && saved.RepositoryID != ""
	s.pendingResolver.RecordPersistence(branchsync.ConflictResolutionPersistence{
		ProcessSaved: resultSaved,
		UsageSaved:   resultSaved,
	})
	if err != nil {
		s.pendingResolver.CompleteExecutionFailure(s.resolverRetryAdvice())
	}
}

func directResolverEffectError(result agent.ExecutionResult) error {
	if result.Err != nil {
		return result.Err
	}
	if result.Exit == nil || result.Exit.Code != 0 {
		return fmt.Errorf("direct resolver did not exit successfully; continue task run for operator recovery")
	}
	return nil
}

func observeDirectResolverResult(e *work.AgentExecution, result agent.ExecutionResult) error {
	if !result.Started {
		if result.Err == nil {
			return errors.New("direct resolver reported neither startup failure nor started process")
		}
		e.Process = &work.StartFailedProcess{At: time.Now().UTC(), Reason: result.Err.Error()}
	} else {
		e.Process = &work.ExitedProcess{At: result.Exit.At, Code: &result.Exit.Code}
		if e.ChildPID != 0 && result.Exit.PID != e.ChildPID {
			return errors.New("direct resolver exit identity differs from recorded child")
		}
		e.ChildPID = result.Exit.PID
	}
	taskstate.ApplyObservedUsage(e, result.Usage, time.Now().UTC())
	return nil
}

func (s *Service) completeConflictMerge(owner work.AttemptRef, syncIndex int) phaseexec.Operation {
	return operation("complete direct conflict merge", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		if syncIndex < 0 || syncIndex >= len(p.DirectSyncs) {
			return phaseexec.Prepared{}, phaseexec.ErrStaleInput
		}
		sync := &p.DirectSyncs[syncIndex]
		opts := directSyncOptions(s.Source.Repository, w.Context(), sync.Destination.Branch)
		files := append([]string(nil), sync.ConflictFiles...)
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			resolved, err := branchsync.CommitTaskBranchConflictResolution(ctx, s.DirectGit, opts, files)
			if err != nil {
				s.pendingResolver.CompleteVerificationFailure(ctx, resolved.HasUnresolvedConflicts(), err, s.resolverRetryAdvice())
				return phaseexec.Result{Err: err}
			}
			current, err := InspectPublicationCheckout(ctx, s.Git, opts.Worktree, opts.Branch)
			if err != nil {
				s.pendingResolver.CompleteVerificationFailure(ctx, false, err, s.resolverRetryAdvice())
				return phaseexec.Result{Err: err}
			}
			s.pendingResolver.CompleteVerified()
			s.freshConflict = false
			s.resolverLaunch = nil
			s.resolverObserved = false
			observed := work.CodeIdentity{Commit: current.Commit, Tree: current.Tree}
			s.afterExecute = func(err error) {
				if err != nil {
					s.reportDirectConflictResolutionSaveFailure(observed.Commit)
					return
				}
				s.reportDirectConflictResolved(observed.Commit)
			}
			return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
				if syncIndex < 0 || syncIndex >= len(p.DirectSyncs) {
					return false, phaseexec.ErrStaleInput
				}
				p.DirectSyncs[syncIndex].Result = &observed
				return true, nil
			})}
		}}, nil
	})
}
