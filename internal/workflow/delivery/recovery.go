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

func recoveryRequest(w *work.Workflow, p *work.PublicationPhase, repo task.Repository) PublicCommitRequest {
	if p.Integration != nil {
		return PublicCommitRequest{Directory: repo.Path, Branch: p.Destination.Branch, Input: revisions.Record{Commit: p.Destination.Commit}}
	}
	if p.DirectSync != nil {
		return PublicCommitRequest{Directory: w.Context().Directory, Branch: w.Context().TaskBranch, Input: revisions.Record{Commit: p.DirectSync.Source.Commit}}
	}
	return publicationRequest(w, p)
}

func (s *Service) verifyDirectRecoveryExecution(p *work.PublicationPhase) error {
	if p.DirectSync == nil || p.DirectSync.Execution == nil {
		return nil
	}
	e := p.DirectSync.Execution
	if _, running := e.Process.(*work.RunningProcess); !running {
		return nil
	}
	inspection := phaseexec.InspectAttachedExecution(taskstate.AgentExecution{Status: taskstate.RunStatusRunning, SupervisorPID: e.SupervisorPID, ChildPID: e.ChildPID}, s.ProcessProbe)
	if inspection.Condition != phaseexec.AttachedExecutionRecoverable {
		return fmt.Errorf("direct resolver prevents recovery: %s", inspection.Reason)
	}
	return nil
}

func (s *Service) validateRecovery(ctx context.Context, w *work.Workflow, p *work.PublicationPhase) error {
	if err := s.verifyPublicationOwnership(ctx, s.Source, s.Task, s.Backend, w); err != nil {
		return err
	}
	return s.verifyDirectRecoveryExecution(p)
}

// InspectRecovery discloses restoration without changing Git or work state.
func (s *Service) InspectRecovery(ctx context.Context, current work.State, id phaseexec.InputID) (PublicationRecovery, error) {
	if id.Kind != RecoveryInput {
		return PublicationRecovery{}, phaseexec.ErrStaleInput
	}
	if err := validateInput(current, id); err != nil {
		return PublicationRecovery{}, err
	}
	w, p, err := publicationAt(&current, id.Owner)
	if err != nil {
		return PublicationRecovery{}, err
	}
	if err := s.validateRecovery(ctx, w, p); err != nil {
		return PublicationRecovery{}, err
	}
	return InspectPublicationRecovery(ctx, s.Git, recoveryRequest(w, p, s.Source.Repository))
}

func (s *Service) repairedPublicHistory(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase) phaseexec.Result {
	if p.Integration != nil && w.Context().Directory == s.Source.Repository.Path {
		if err := ResumeDirectTaskCheckout(ctx, s.DirectGit, w.Context().Directory, w.Context().TaskBranch); err != nil {
			return phaseexec.Result{Err: err}
		}
	}
	current, err := InspectPublicationCheckout(ctx, s.Git, w.Context().Directory, w.Context().TaskBranch)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	destination, err := revisions.ObserveDestination(ctx, s.Git, w.Context().Directory, w.FixedDestination().Branch)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	if p.Integration != nil {
		checkpoints, err := InspectDirectIntegrationCheckpoints(ctx, s.DirectGit, directIntegrationRequest(s.Source.Repository, w, p))
		if err != nil {
			return phaseexec.Result{Err: err}
		}
		if checkpoints.Destination.Commit != p.Destination.Commit && checkpoints.Destination.Commit != destination.Commit {
			return phaseexec.Result{Err: fmt.Errorf("local destination %s in %s still needs repair; restore recorded checkpoint %s or the observed destination %s before continuing the selected task input", p.Destination.Branch, s.Source.Repository.Path, p.Destination.Commit, destination.Commit)}
		}
	}
	var interrupted *work.InterruptedProcess
	if p.DirectSync != nil && p.DirectSync.Execution != nil {
		if _, running := p.DirectSync.Execution.Process.(*work.RunningProcess); running {
			interrupted = &work.InterruptedProcess{At: time.Now().UTC(), Reason: "Operator recovered abandoned direct-sync checkout", Trigger: "publication_recovery"}
		}
	}
	selected := committedPublication{workflowIndex: owner.Workflow, phaseIndex: owner.Phase, workflow: w, publication: p, prepared: w.Context()}
	plan, err := s.renewedDirectPlan(ctx, selected, work.CodeIdentity{Commit: current.Commit, Tree: current.Tree}, destination, "Operator restored or manually repaired public history; result was not separately task reviewed", false)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	return phaseexec.Result{Update: change(owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (bool, error) {
		if interrupted != nil {
			p.DirectSync.Execution.Process = interrupted
		}
		w.Phases = append(w.Phases, plan)
		return true, nil
	})}
}
