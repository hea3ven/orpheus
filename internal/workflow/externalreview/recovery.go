package externalreview

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

type syncRecovery struct {
	ref        work.AttemptRef
	opts       branchsync.TaskBranchSyncOptions
	checkpoint work.BranchSyncCheckpoint
	local      string
	resolver   bool
	sharedHeld bool
}

func (r syncRecovery) retryPush() bool {
	return r.local != "" && !r.resolver
}

func (s *Service) recoveryOperation(ref work.AttemptRef) phaseexec.Operation {
	return phaseexec.Operation{Name: "reconcile branch synchronization", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		sync, err := syncAt(current, ref)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		view, err := taskstate.Project(*current)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		operation := view.ActiveSyncConflict
		if operation == nil {
			return phaseexec.Prepared{}, errors.New("branch synchronization has no recovery observation")
		}
		metadata := s.Task.OrpheusMetadata()
		if strings.TrimSpace(metadata.Branch) != operation.Branch || strings.TrimSpace(metadata.Worktree) != operation.Worktree {
			const reason = "task target no longer matches the recorded conflict operation"
			s.reportSyncUnresolved(reason, true)
			return phaseexec.Prepared{}, s.unresolved(reason)
		}
		inspection, err := s.inspectResolver(operation.Execution)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		w, external, _, err := externalAt(current)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		reviewRef, _, err := w.PublicationReview(external.Publication.Phase)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		destination, err := w.ReviewDestination(reviewRef)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		opts := branchsync.TaskBranchSyncOptions{RepoPath: s.Repository.Path, Branch: operation.Branch, Worktree: operation.Worktree, DefaultBranch: destination.Branch}
		recovery := syncRecovery{ref: ref, opts: opts, checkpoint: sync.Checkpoint, resolver: sync.ConflictResolution != nil}
		if sync.LocalCommit != nil {
			recovery.local = sync.LocalCommit.Head
		}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			result := s.reconcileCheckpoint(ctx, recovery, inspection.Reason, nil)
			if result.Err == nil {
				s.reconciled = true
			}
			return result
		}}, nil
	}}
}

func (s *Service) unresolved(reason string) error {
	return fmt.Errorf("task %s has unresolved sync conflict recovery: %s", s.Task.ID, reason)
}

func (s *Service) recoverFailure(ctx context.Context, recovery syncRecovery, cause error) phaseexec.Result {
	result, _ := s.recoverFailureWithStatus(ctx, recovery, cause)
	return result
}

func (s *Service) recoverFailureWithStatus(ctx context.Context, recovery syncRecovery, cause error) (phaseexec.Result, error) {
	// Result/PID writes may have succeeded independently. In particular, a
	// failed terminal save must not turn a still-supervised resolver into an
	// abandoned checkout eligible for rollback.
	if recovery.resolver {
		if err := s.checkResolverRecovery(ctx); err != nil {
			return phaseexec.Result{Err: errors.Join(cause, err)}, err
		}
	}
	result := s.reconcileCheckpoint(ctx, recovery, cause.Error(), cause)
	recoveryErr := result.Err
	result.Err = errors.Join(cause, recoveryErr)
	return result, recoveryErr
}

func (s *Service) checkResolverRecovery(ctx context.Context) error {
	load := s.Load
	if load == nil {
		load = func(loadCtx context.Context) (work.State, error) {
			return s.Checkpoint(loadCtx, nil)
		}
	}
	current, err := load(context.WithoutCancel(ctx))
	if err != nil {
		s.reportSyncUnresolved("could not inspect resolver state", true)
		return err
	}
	view, err := taskstate.Project(current)
	if err != nil {
		s.reportSyncUnresolved("could not inspect resolver state", true)
		return err
	}
	if view.ActiveSyncConflict == nil {
		return nil
	}
	_, err = s.inspectResolver(view.ActiveSyncConflict.Execution)
	return err
}

func (s *Service) inspectResolver(execution *taskstate.AgentExecution) (phaseexec.AttachedExecutionInspection, error) {
	inspection := executionInspection(execution, s.ProcessProbe)
	if inspection.Condition == phaseexec.AttachedExecutionLive {
		s.reportResolverLive(inspection.Reason)
		return inspection, fmt.Errorf("task %s sync conflict resolver is still live: %s", s.Task.ID, inspection.Reason)
	}
	if inspection.Condition == phaseexec.AttachedExecutionUnverifiable {
		s.reportSyncUnresolved(inspection.Reason, true)
		return inspection, s.unresolved(inspection.Reason)
	}
	return inspection, nil
}

func (s *Service) reconcileCheckpoint(ctx context.Context, r syncRecovery, reason string, cause error) phaseexec.Result {
	var remote string
	var err error
	if push, ok := errors.AsType[gitmeta.UnconfirmedPushError](cause); ok {
		remote, err = push.Resolve(ctx, r.checkpoint.RemoteHead, r.local)
	} else {
		remote, err = branchsync.InspectRemoteTaskBranchHead(ctx, s.Git, r.opts)
	}
	if err != nil {
		s.reportSyncUnresolved("remote inspection failed", false)
		return phaseexec.Result{Err: s.unresolved("remote inspection failed: " + err.Error())}
	}
	if r.local != "" && remote == r.local {
		s.afterExecute = func(saved work.State, _ error) {
			if syncSettledWithPush(saved, r.ref) {
				s.reportBranchConfirmedDuringRecovery(r.opts.Branch, remote)
				return
			}
			s.reportBranchConfirmSaveFailure(r.opts.Branch, remote)
		}
		return phaseexec.Result{Update: pushed(r.ref, remote, false)}
	}
	if remote != r.checkpoint.RemoteHead {
		const msg = "remote task branch changed from the recorded checkpoint"
		s.reportSyncUnresolved(msg, true)
		return phaseexec.Result{Err: s.unresolved(msg)}
	}
	failureRecovery := cause != nil
	// Only an unconfirmed checkpoint can need a root rollback or a clean
	// merge retry (destination fetch and upstream configuration). Merge and
	// push failure handlers already run inside their shared operation.
	if r.sharedHeld || (!r.retryPush() && r.opts.Worktree != r.opts.RepoPath) {
		return s.reconcileLocal(ctx, r, reason, failureRecovery)
	}
	var result phaseexec.Result
	err = state.WithGlobalMutationLockLogger(ctx, s.Paths, "recover branch synchronization", s.Logger, func() error {
		result = s.reconcileLocal(ctx, r, reason, failureRecovery)
		return result.Err
	})
	result.Err = err
	return result
}

func (s *Service) reconcileLocal(ctx context.Context, r syncRecovery, reason string, failureRecovery bool) phaseexec.Result {
	native := branchsync.TaskBranchConflictCheckpoint(r.checkpoint)
	if err := branchsync.VerifyTaskBranchConflictRollback(ctx, s.Git, r.opts, native); err == nil {
		s.afterExecute = func(saved work.State, _ error) {
			if syncSettledWithRollback(saved, r.ref) {
				s.reportCheckpointUnchanged(r.checkpoint.LocalHead, failureRecovery)
				return
			}
			s.reportCheckpointUnchangedSaveFailure(r.checkpoint.LocalHead)
		}
		return phaseexec.Result{Update: RollbackChange(r.ref, reason)}
	}
	if err := branchsync.InspectTaskBranchConflictRollbackEligibility(ctx, s.Git, r.opts, native, r.local); err != nil {
		s.reportSyncUnresolved("local recovery state is incompatible", true)
		return phaseexec.Result{Err: s.unresolved("local recovery state is incompatible: " + err.Error())}
	}
	if r.retryPush() {
		return s.reconcileRetryPush(ctx, r)
	}
	return s.reconcileActiveRollback(ctx, r, reason, native, failureRecovery)
}

func (s *Service) reconcileRetryPush(ctx context.Context, r syncRecovery) phaseexec.Result {
	observed, err := branchsync.InspectTaskBranchConflictCheckpoint(ctx, s.Git, r.opts)
	if err != nil || observed.LocalHead != r.local {
		const msg = "completed local merge no longer matches its recorded head"
		s.reportSyncUnresolved(msg, true)
		return phaseexec.Result{Err: s.unresolved(msg)}
	}
	if _, err := branchsync.PushCommittedTaskBranchConflictResolution(ctx, s.Git, r.opts); err != nil {
		s.reportBranchPushUnconfirmed(r.opts.Branch, r.local)
		return phaseexec.Result{Err: err}
	}
	remote, err := branchsync.InspectRemoteTaskBranchHead(ctx, s.Git, r.opts)
	if err != nil {
		s.reportBranchPushUnconfirmed(r.opts.Branch, r.local)
		return phaseexec.Result{Err: err}
	}
	if remote != r.local {
		s.reportBranchPushUnconfirmed(r.opts.Branch, r.local)
		return phaseexec.Result{Err: fmt.Errorf("remote head %s does not match local head %s", remote, r.local)}
	}
	s.afterExecute = func(saved work.State, _ error) {
		if syncSettledWithPush(saved, r.ref) {
			s.reportBranchPushed(r.opts.Branch, remote)
			return
		}
		s.reportBranchPushSaveFailure(r.opts.Branch, remote)
	}
	return phaseexec.Result{Update: pushed(r.ref, remote, false)}
}

func (s *Service) reconcileActiveRollback(
	ctx context.Context,
	r syncRecovery,
	reason string,
	native branchsync.TaskBranchConflictCheckpoint,
	failureRecovery bool,
) phaseexec.Result {
	if err := branchsync.RollbackTaskBranchConflictResolution(ctx, s.Git, r.opts, native); err != nil {
		s.reportSyncUnresolved("safe rollback failed", true)
		return phaseexec.Result{Err: s.unresolved("safe rollback failed: " + err.Error())}
	}
	if err := branchsync.VerifyTaskBranchConflictRollback(ctx, s.Git, r.opts, native); err != nil {
		s.reportSyncUnresolved("rollback could not be independently verified", true)
		return phaseexec.Result{Err: s.unresolved("rollback could not be independently verified: " + err.Error())}
	}
	s.afterExecute = func(saved work.State, _ error) {
		if failureRecovery && r.local != "" && r.resolver {
			s.reportBranchPushFailed(r.opts.Branch)
		}
		if syncSettledWithRollback(saved, r.ref) {
			s.reportCheckpointRestored(r.checkpoint.LocalHead, failureRecovery)
			return
		}
		s.reportCheckpointRestoreSaveFailure(r.checkpoint.LocalHead)
	}
	return phaseexec.Result{Update: RollbackChange(r.ref, reason)}
}

// executionInspection keeps actual process supervision distinct from native Git recovery.
func executionInspection(execution *taskstate.AgentExecution, probe phaseexec.ProcessProbe) phaseexec.AttachedExecutionInspection {
	if execution == nil {
		return phaseexec.AttachedExecutionInspection{Condition: phaseexec.AttachedExecutionRecoverable, Reason: "resolver_not_started"}
	}
	if execution.Status != taskstate.RunStatusRunning {
		return phaseexec.AttachedExecutionInspection{Condition: phaseexec.AttachedExecutionRecoverable, Reason: "resolver_process_outcome_observed"}
	}
	return phaseexec.InspectAttachedExecution(*execution, probe)
}
