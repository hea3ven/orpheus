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

func (s *Service) resolverSelectionOperation(ref work.AttemptRef, opts branchsync.TaskBranchSyncOptions) phaseexec.Operation {
	return phaseexec.Operation{Name: "select branch conflict resolver", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		sync, err := syncAt(current, ref)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		recovery := syncRecovery{ref: ref, opts: opts, checkpoint: sync.Checkpoint}
		prep := branchsync.ConflictResolutionPreparation{
			RepoID:        s.Repository.ID,
			TaskID:        s.Task.ID,
			Branch:        opts.Branch,
			Worktree:      opts.Worktree,
			ConflictFiles: append([]string(nil), s.branchResult.ConflictFiles...),
		}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			prepared, err := s.ConflictResolver.Prepare(prep)
			if err != nil {
				return s.recoverFailure(ctx, recovery, fmt.Errorf("prepare merge conflict agent for task %s: %w", s.Task.ID, err))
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
		prepared := *s.resolver
		execution := prepared.Execution()
		execution.Address = ref
		execution.SupervisorPID = os.Getpid()
		execution.StartedAt = time.Now().UTC()
		observed, err := taskstate.ObservedExecution(execution)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		files := append([]string(nil), s.branchResult.ConflictFiles...)
		return phaseexec.Prepared{ReloadAfterEffect: true, Run: func(ctx context.Context) phaseexec.Result {
			return s.executeResolver(ctx, ref, recovery, files, prepared, execution, observed)
		}}, nil
	}}
}

func (s *Service) executeResolver(
	ctx context.Context,
	ref work.AttemptRef,
	recovery syncRecovery,
	files []string,
	prepared branchsync.PreparedConflictResolution,
	execution taskstate.AgentExecution,
	observed work.AgentExecution,
) phaseexec.Result {
	_, err := s.Runner.Commit(ctx, branchChange(ref, func(sync *work.BranchSync) error {
		sync.ConflictResolution = &work.ConflictResolution{Files: files, Execution: observed}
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
	exec := s.ConflictResolver.Execute(ctx, prepared, execution, func(pid int) error {
		return s.recordResolverChildPID(execution.Address, pid)
	})
	result := exec.Result
	s.pendingResolver.Retain(ctx, branchsync.PendingConflictResolutionOptions{
		TaskID:        s.Task.ID,
		StartedAt:     execution.StartedAt,
		Execution:     exec,
		Reporter:      s.reporter(),
		DefaultAdvice: s.resolverRecoveryAdvice(nil),
	})
	usageRecorded, processErr, usageErr := s.recordResolverResult(ctx, ref, result)
	s.pendingResolver.RecordPersistence(branchsync.ConflictResolutionPersistence{
		ProcessSaved: processErr == nil,
		UsageSaved:   usageRecorded,
	})
	cause := errors.Join(result.Err, processErr, usageErr)
	if result.Exit != nil && result.Exit.Code != 0 && cause == nil {
		cause = fmt.Errorf("resolver exited with code %d", result.Exit.Code)
	}
	if cause != nil {
		s.pendingResolver.ExpandOutput()
		// Checkpoint recording is independent of this result update. Reconciliation
		// records only the verified native rollback/push and preserves those writes.
		recovery.resolver = true
		res, rollbackErr := s.recoverFailureWithStatus(ctx, recovery, fmt.Errorf("resolve merge conflicts for task %s with agent: %w", s.Task.ID, cause))
		s.pendingResolver.CompleteExecutionFailure(s.resolverRecoveryAdvice(rollbackErr))
		return res
	}
	return phaseexec.Result{}
}

func (s *Service) recordResolverChildPID(owner work.AttemptRef, pid int) error {
	_, err := s.Runner.Commit(context.Background(), branchChange(owner, func(sync *work.BranchSync) error {
		if sync.ConflictResolution == nil || pid <= 0 || sync.ConflictResolution.Execution.ChildPID != 0 {
			return errors.New("resolver execution is not recorded")
		}
		sync.ConflictResolution.Execution.ChildPID = pid
		return nil
	}))
	return err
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
	_, processErr, usageErr = s.Runner.CommitPair(ctx, process, usage)
	return usageErr == nil, processErr, usageErr
}
