package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

type recoveryTarget uint8

const (
	recoveryNone recoveryTarget = iota
	recoveryPackaging
	recoveryDirectSync
	recoveryDirectIntegration
)

func activeRecoveryTarget(p *work.PublicationPhase) recoveryTarget {
	if p == nil {
		return recoveryNone
	}
	if integ := p.LatestIntegration(); integ != nil && integ.NeedsRecovery() {
		return recoveryDirectIntegration
	}
	if sync := p.LatestSync(); sync != nil && !sync.Settled() {
		return recoveryDirectSync
	}
	if p.Packaging != nil && p.Packaging.Public == nil {
		return recoveryPackaging
	}
	return recoveryNone
}

func recoveryRequest(w *work.Workflow, p *work.PublicationPhase, repo task.Repository) PublicCommitRequest {
	switch activeRecoveryTarget(p) {
	case recoveryDirectIntegration:
		integ := p.LatestIntegration()
		dest := p.DirectSyncs[integ.Sync].Destination
		return PublicCommitRequest{Directory: repo.Path, Branch: dest.Branch, Input: revisions.Record{Commit: dest.Commit}}
	case recoveryDirectSync:
		sync := p.LatestSync()
		return PublicCommitRequest{Directory: w.Context().Directory, Branch: w.Context().TaskBranch, Input: revisions.Record{Commit: sync.Source.Commit}}
	default:
		return publicationRequest(w, p)
	}
}

func (s *Service) verifyDirectRecoveryExecution(p *work.PublicationPhase) error {
	if activeRecoveryTarget(p) != recoveryDirectSync {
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
	inspection := phaseexec.InspectAttachedExecution(taskstate.AgentExecution{Status: taskstate.RunStatusRunning, SupervisorPID: e.SupervisorPID, ChildPID: e.ChildPID}, s.ProcessProbe)
	if inspection.Condition != phaseexec.AttachedExecutionRecoverable {
		return fmt.Errorf("direct resolver prevents recovery: %s", inspection.Reason)
	}
	return nil
}

// Recheck the task's claim after the prompt, before any checkout mutation.
func (s *Service) validateRecoveryAnswer(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase) error {
	item, err := s.Backend.Get(ctx, owner.TaskID)
	if err != nil {
		return fmt.Errorf("verify task before publication recovery: %w", err)
	}
	if item.ID != owner.TaskID || item.Status != task.StatusInProgress {
		return fmt.Errorf("publication recovery requires task %s to be in progress and own the checkout", owner.TaskID)
	}
	s.Task = item
	_, direct := p.Target.(*work.DirectMergeTarget)
	return s.verifyPublicationOwnership(ctx, w, direct)
}

func (s *Service) recordDirectSyncRecovery(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase, kind work.DirectRecoveryKind) phaseexec.Result {
	syncIndex := len(p.DirectSyncs) - 1
	sync := &p.DirectSyncs[syncIndex]
	current, err := InspectPublicationCheckout(ctx, s.Git, w.Context().Directory, w.Context().TaskBranch)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	resultCode := work.CodeIdentity{Commit: current.Commit, Tree: current.Tree}
	now := time.Now().UTC()
	var interrupted *work.InterruptedProcess
	if sync.Execution != nil {
		if _, running := sync.Execution.Process.(*work.RunningProcess); running {
			interrupted = &work.InterruptedProcess{At: now, Reason: "Operator recovered abandoned direct-sync checkout", Trigger: "publication_recovery"}
		}
	}
	if kind == work.DirectRecoveryManualRepair {
		commit := resultCode.Commit
		s.afterExecute = func(err error) {
			if err == nil {
				s.reportSelectedRepairedInput(commit)
			}
		}
	}
	rec := &work.DirectRecovery{At: now, Kind: kind, Result: resultCode}
	return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		if syncIndex < 0 || syncIndex >= len(p.DirectSyncs) {
			return false, phaseexec.ErrStaleInput
		}
		if interrupted != nil && p.DirectSyncs[syncIndex].Execution != nil {
			p.DirectSyncs[syncIndex].Execution.Process = interrupted
		}
		p.DirectSyncs[syncIndex].Recovery = rec
		return true, nil
	})}
}

func (s *Service) recordDirectIntegrationRecovery(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase, kind work.DirectRecoveryKind) phaseexec.Result {
	integIndex := len(p.Integrations) - 1
	integ := &p.Integrations[integIndex]
	sync := &p.DirectSyncs[integ.Sync]
	if w.Context().Directory == s.Source.Repository.Path {
		if err := ResumeDirectTaskCheckout(ctx, s.DirectGit, w.Context().Directory, w.Context().TaskBranch); err != nil {
			return phaseexec.Result{Err: err}
		}
	}
	current, err := InspectPublicationCheckout(ctx, s.Git, w.Context().Directory, w.Context().TaskBranch)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	remoteDest, err := revisions.ObserveDestination(ctx, s.Git, w.Context().Directory, sync.Destination.Branch)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	checkpoints, err := InspectDirectIntegrationCheckpoints(ctx, s.DirectGit, directIntegrationRequest(s.Source.Repository, w, p, integ.Sync))
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	if checkpoints.Destination.Commit != sync.Destination.Commit && checkpoints.Destination.Commit != remoteDest.Commit {
		return phaseexec.Result{Err: fmt.Errorf("local destination %s in %s still needs repair; restore recorded checkpoint %s or the observed destination %s before continuing the selected task input", sync.Destination.Branch, s.Source.Repository.Path, sync.Destination.Commit, remoteDest.Commit)}
	}
	resultCode := work.CodeIdentity{Commit: current.Commit, Tree: current.Tree}
	now := time.Now().UTC()
	if kind == work.DirectRecoveryManualRepair {
		commit := resultCode.Commit
		s.afterExecute = func(err error) {
			if err == nil {
				s.reportSelectedRepairedInput(commit)
			}
		}
	}
	rec := &work.DirectRecovery{At: now, Kind: kind, Result: resultCode}
	return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		if integIndex < 0 || integIndex >= len(p.Integrations) {
			return false, phaseexec.ErrStaleInput
		}
		p.Integrations[integIndex].Recovery = rec
		return true, nil
	})}
}
