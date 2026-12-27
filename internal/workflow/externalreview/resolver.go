package externalreview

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
	pending.ReportVerificationFailure(ctx, s.reporter(), false, cause, s.resolverRecoveryAdvice(nil))
}

func (s *Service) resolverSelectionOperation(ref work.AttemptRef, opts branchsync.TaskBranchSyncOptions, url string) phaseexec.Operation {
	return phaseexec.Operation{Name: "select branch conflict resolver", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		sync, err := syncAt(current, ref)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		recovery := syncRecovery{ref: ref, opts: opts, checkpoint: sync.Checkpoint}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			if s.ConflictResolver == nil {
				s.reportConflictResolverMissing()
				cause := fmt.Errorf("update open PR branch for task %s: merge conflicts require a configured conflict resolver", s.Task.ID)
				return s.recoverFailure(ctx, recovery, cause)
			}
			prepared, err := s.ConflictResolver.PrepareSyncConflictResolution(ctx, phaseexec.ConflictResolutionOptions{
				Address: ref, Repository: s.Repository, Task: s.Task.Clone(), Branch: opts.Branch, Worktree: opts.Worktree, DefaultBranch: opts.DefaultBranch, PRURL: url, ConflictFiles: append([]string(nil), s.branchResult.ConflictFiles...),
				RecordChildPID: func(pid int) error {
					_, err := s.Checkpoint(context.Background(), branchChange(ref, func(sync *work.BranchSync) error {
						if sync.ConflictResolution == nil {
							return errors.New("resolver execution is not recorded")
						}
						sync.ConflictResolution.Execution.ChildPID = pid
						return nil
					}))
					return err
				},
			})
			if err != nil {
				return s.recoverFailure(ctx, recovery, fmt.Errorf("prepare merge conflict agent for task %s: %w", s.Task.ID, err))
			}
			prepared.Execution.Address = ref
			prepared.Execution.SupervisorPID = os.Getpid()
			if prepared.Execution.StartedAt.IsZero() {
				prepared.Execution.StartedAt = time.Now().UTC()
			}
			s.resolver = &prepared
			return phaseexec.Result{}
		}}, nil
	}}
}

func (s *Service) resolverOperation(ref work.AttemptRef, opts branchsync.TaskBranchSyncOptions) phaseexec.Operation {
	return phaseexec.Operation{Name: "resolve PR branch conflicts", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		sync, err := syncAt(current, ref)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		recovery := syncRecovery{ref: ref, opts: opts, checkpoint: sync.Checkpoint}
		execution, err := taskstate.ObservedExecution(s.resolver.Execution)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		files := append([]string(nil), s.branchResult.ConflictFiles...)
		return phaseexec.Prepared{ReloadAfterEffect: true, Run: func(ctx context.Context) phaseexec.Result {
			_, err := s.Checkpoint(ctx, branchChange(ref, func(sync *work.BranchSync) error {
				sync.ConflictResolution = &work.ConflictResolution{Files: files, Execution: execution}
				return nil
			}))
			if err != nil {
				if errors.Is(err, ctx.Err()) {
					// No resolver started. The existing sync checkpoint guards
					// the conflicted merge for recovery on the next invocation.
					s.reportInterruptedBeforeResolver()
					return phaseexec.BeforeEffect(nil, err)
				}
				return s.recoverFailure(ctx, recovery, err)
			}
			exec := s.resolver.Execute(ctx, s.resolver.Execution)
			result := exec.Result
			pending := phaseexec.NewPendingConflictResolution(ctx, s.resolver.Execution.StartedAt, exec)
			usageRecorded, processErr, usageErr := s.recordResolverResult(ctx, ref, result)
			pending.ProcessSaveFailed = processErr != nil
			pending.UsageSaveFailed = usageErr != nil
			if usageRecorded {
				pending.RecordUsageSaved(result.Usage)
			}
			cause := errors.Join(result.Err, processErr, usageErr)
			if result.Exit != nil && result.Exit.Code != 0 && cause == nil {
				cause = fmt.Errorf("resolver exited with code %d", result.Exit.Code)
			}
			if cause != nil {
				pending.Finish(phaseexec.OutputExpanded)
				// Checkpoint recording is independent of this result update. Reconciliation
				// records only the verified native rollback/push and preserves those writes.
				recovery.resolver = true
				res, rollbackErr := s.recoverFailureWithStatus(ctx, recovery, fmt.Errorf("resolve merge conflicts for task %s with agent: %w", s.Task.ID, cause))
				pending.ReportExecutionFailure(s.reporter(), s.Task.ID, s.resolverRecoveryAdvice(rollbackErr))
				return res
			}
			s.pendingResolver = pending
			return phaseexec.Result{}
		}}, nil
	}}
}

func (s *Service) recordResolverResult(ctx context.Context, ref work.AttemptRef, result agent.ExecutionResult) (usageRecorded bool, processErr, usageErr error) {
	if result.Started && result.Exit == nil {
		return false, errors.New("resolver has no safe observed process exit; leave its workflow effort unresolved"), nil
	}
	if !result.Started && result.Err == nil {
		return false, errors.New("resolver reported neither a started process nor a startup failure"), nil
	}
	process := branchChange(ref, func(sync *work.BranchSync) error {
		execution := &sync.ConflictResolution.Execution
		if !result.Started {
			execution.Process = &work.StartFailedProcess{At: time.Now().UTC(), Reason: result.Err.Error()}
		} else {
			execution.Process = &work.ExitedProcess{At: result.Exit.At, Code: &result.Exit.Code}
			execution.ChildPID = result.Exit.PID
		}
		return nil
	})
	usage := func(current *work.State) (bool, error) {
		if ref.Workflow < 0 || ref.Workflow >= len(current.Workflows) {
			return false, errors.New("usage has no owning workflow")
		}
		execution, err := current.Workflows[ref.Workflow].Execution(work.ExecutionRef{Phase: ref.Phase, BranchSync: ref.BranchSync})
		if err != nil {
			return false, err
		}
		taskstate.ApplyObservedUsage(execution, result.Usage, time.Now().UTC())
		return true, nil
	}
	_, processErr, usageErr = (phaseexec.AgentResults{Commit: s.Checkpoint}).ProcessThenUsage(ctx, process, usage)
	return usageErr == nil, processErr, usageErr
}
