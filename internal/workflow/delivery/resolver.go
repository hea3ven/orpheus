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

func (s *Service) takePendingResolver() *phaseexec.PendingConflictResolution {
	pending := s.pendingResolver
	s.pendingResolver = nil
	return pending
}

func (s *Service) finishUnverifiedResolver(ctx context.Context, cause error) {
	pending := s.takePendingResolver()
	if pending == nil {
		return
	}
	pending.Finish(phaseexec.OutputExpanded)
	pending.ReportVerificationFailure(ctx, s.reporter(), false, cause, s.resolverRetryAdvice())
}

// Only a conflict started by this invocation can reach the resolver.
func (s *Service) nextResolver(owner work.AttemptRef) phaseexec.Operation {
	if s.resolverObserved {
		return s.completeConflictMerge(owner)
	}
	if s.resolverLaunch != nil {
		return s.runResolver(owner)
	}
	return s.prepareResolver(owner)
}

func (s *Service) prepareResolver(owner work.AttemptRef) phaseexec.Operation {
	return operation("prepare direct conflict resolver", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		opts := phaseexec.ConflictResolutionOptions{Address: owner, Repository: s.Source.Repository, Task: s.Task, Branch: w.Context().TaskBranch, Worktree: w.Context().Directory, DefaultBranch: p.DirectSync.Destination.Branch, ConflictFiles: append([]string(nil), p.DirectSync.ConflictFiles...)}
		opts.RecordChildPID = func(pid int) error {
			_, err := s.Commit(context.Background(), change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
				if p.DirectSync == nil || p.DirectSync.Execution == nil || pid <= 0 || p.DirectSync.Execution.ChildPID != 0 {
					return false, errors.New("direct resolver child identity changed")
				}
				p.DirectSync.Execution.ChildPID = pid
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

func (s *Service) runResolver(owner work.AttemptRef) phaseexec.Operation {
	return operation("run direct conflict resolver", owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		launch := *s.resolverLaunch
		execution := launch.Execution
		execution.StartedAt, execution.SupervisorPID, execution.Address = time.Now().UTC(), os.Getpid(), owner
		observed, err := taskstate.ObservedExecution(execution)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		p.DirectSync.Execution = &observed
		return phaseexec.Prepared{Changed: true, ReloadAfterEffect: true, Run: func(ctx context.Context) phaseexec.Result {
			return s.executeDirectResolver(ctx, owner, launch, execution)
		}}, nil
	})
}

func (s *Service) executeDirectResolver(
	ctx context.Context,
	owner work.AttemptRef,
	launch phaseexec.PreparedConflictResolution,
	execution taskstate.AgentExecution,
) phaseexec.Result {
	exec := launch.Execute(ctx, execution)
	result := exec.Result
	pending := phaseexec.NewPendingConflictResolution(ctx, execution.StartedAt, exec)
	s.pendingResolver = pending
	updateApplied := false
	s.afterResolverRun = func(saved work.State, err error) {
		s.settleDirectResolverRun(pending, updateApplied, saved, err)
	}
	if result.Started && result.Exit == nil {
		return phaseexec.Result{Err: errors.Join(result.Err, errors.New("direct resolver has no safe observed exit; publication remains unresolved"))}
	}
	effectErr := directResolverEffectError(result)
	if effectErr == nil {
		s.resolverObserved = true
	}
	return phaseexec.Result{Err: effectErr, Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		if p.DirectSync == nil || p.DirectSync.Execution == nil {
			return false, phaseexec.ErrStaleInput
		}
		err := observeDirectResolverResult(p.DirectSync.Execution, result)
		if err == nil {
			updateApplied = true
		}
		return err == nil, err
	})}
}

func (s *Service) settleDirectResolverRun(pending *phaseexec.PendingConflictResolution, updateApplied bool, saved work.State, err error) {
	resultSaved := updateApplied && saved.RepositoryID != ""
	pending.ProcessSaveFailed = !resultSaved
	if resultSaved {
		pending.RecordUsageSaved(pending.Result.Usage)
	}
	if err != nil {
		s.pendingResolver = nil
		pending.Finish(phaseexec.OutputExpanded)
		pending.ReportExecutionFailure(s.reporter(), s.Task.ID, s.resolverRetryAdvice())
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

func (s *Service) completeConflictMerge(owner work.AttemptRef) phaseexec.Operation {
	return operation("complete direct conflict merge", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		opts := directSyncOptions(s.Source.Repository, committedPublication{prepared: w.Context(), destination: &p.Destination})
		files := append([]string(nil), p.DirectSync.ConflictFiles...)
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			resolved, err := branchsync.CommitTaskBranchConflictResolution(ctx, s.DirectGit, opts, files)
			if err != nil {
				if pending := s.takePendingResolver(); pending != nil {
					pending.Finish(phaseexec.OutputExpanded)
					unresolved := resolved.Status == branchsync.TaskBranchSyncConflicted && len(resolved.ConflictFiles) > 0
					pending.ReportVerificationFailure(ctx, s.reporter(), unresolved, err, s.resolverRetryAdvice())
				}
				return phaseexec.Result{Err: err}
			}
			current, err := InspectPublicationCheckout(ctx, s.Git, opts.Worktree, opts.Branch)
			if err != nil {
				if pending := s.takePendingResolver(); pending != nil {
					pending.Finish(phaseexec.OutputExpanded)
					pending.ReportVerificationFailure(ctx, s.reporter(), false, err, s.resolverRetryAdvice())
				}
				return phaseexec.Result{Err: err}
			}
			if pending := s.takePendingResolver(); pending != nil {
				pending.Finish(phaseexec.OutputClear)
				pending.ReportVerified(s.reporter())
			}
			observed := work.CodeIdentity{Commit: current.Commit, Tree: current.Tree}
			s.afterExecute = func(err error) {
				if err != nil {
					s.reportDirectConflictResolutionSaveFailure(observed.Commit)
					return
				}
				s.reportDirectConflictResolved(observed.Commit)
			}
			return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
				p.DirectSync.Result = &observed
				return true, nil
			})}
		}}, nil
	})
}
