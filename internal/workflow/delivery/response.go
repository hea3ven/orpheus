package delivery

import (
	"context"
	"errors"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// RecoveryPrompt returns only a choice. Publication binds restoration to the
// exact checkout and target it disclosed, never to a replacement from the UI.
type RecoveryPrompt func(taskID string, disclosure PublicationRecovery) (Answer, error)

type Answer interface{ deliveryAnswer() }
type PauseAnswer struct{}
type LeaveUntouchedAnswer struct{}
type RestoreAnswer struct{}
type ManualRepairAnswer struct{}

func (PauseAnswer) deliveryAnswer()          {}
func (LeaveUntouchedAnswer) deliveryAnswer() {}
func (RestoreAnswer) deliveryAnswer()        {}
func (ManualRepairAnswer) deliveryAnswer()   {}

// Pending reconstructs the typed unanswered decision from committed facts.
func Pending(current work.State) *Request {
	w := current.ActiveWorkflow()
	if w == nil {
		return nil
	}
	p, ok := w.LastPhase().(*work.PublicationPhase)
	if !ok || !p.NeedsPublicationRecovery() {
		return nil
	}
	owner := work.AttemptRef{RepositoryID: current.RepositoryID, TaskID: current.TaskID, Workflow: len(current.Workflows) - 1, Phase: len(w.Phases) - 1}
	return &Request{ID: phaseexec.InputID{Owner: owner, Version: current.Version, Kind: RecoveryInput}}
}

func (s *Service) recoverPublication(ctx context.Context, current work.State, selected committedPublication) (PhaseSelection, error) {
	w, p := selected.workflow, selected.publication
	if err := s.verifyDirectRecoveryExecution(p); err != nil {
		return PhaseSelection{}, err
	}
	disclosure, err := InspectPublicationRecovery(ctx, s.Git, recoveryRequest(w, p, s.Source.Repository))
	if err != nil {
		return PhaseSelection{}, err
	}
	if s.PromptRecovery == nil {
		return PhaseSelection{}, errors.New("publication recovery requires an interactive task run")
	}
	if err := ctx.Err(); err != nil {
		return PhaseSelection{}, err
	}
	answer, err := s.PromptRecovery(s.Task.ID, disclosure)
	if err != nil {
		return PhaseSelection{}, err
	}
	if err := ctx.Err(); err != nil {
		return PhaseSelection{}, err
	}
	owner := selected.owner(current)
	switch answer.(type) {
	case LeaveUntouchedAnswer:
		s.reporter().Outcome(progress.Paused("Left checkout untouched for manual repair").WithDetails(
			progress.Fieldf("Resume with", "orpheus task run %s", s.Task.ID),
		))
		return finish(Stopped{}), nil
	case PauseAnswer:
		s.reporter().Outcome(progress.Paused("Publication recovery paused").WithDetails(
			progress.Fieldf("Resume with", "orpheus task run %s", s.Task.ID),
		))
		return finish(Stopped{}), nil
	case RestoreAnswer, ManualRepairAnswer:
		return run(s.responseOperation(owner, p, disclosure, answer)), nil
	default:
		return PhaseSelection{}, errors.New("response does not match pending publication interaction")
	}
}

func (s *Service) responseOperation(owner work.AttemptRef, publication *work.PublicationPhase, disclosure PublicationRecovery, answer Answer) phaseexec.Operation {
	op := operation("respond to publication interaction", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			if err := s.validateRecoveryAnswer(ctx, owner, w, p); err != nil {
				return phaseexec.Result{Err: err}
			}
			if _, restore := answer.(RestoreAnswer); restore {
				return s.restore(ctx, w, p, owner, disclosure)
			}
			return s.manualRepair(ctx, w, p, owner)
		}}, nil
	})
	op.SharedMutation = activeRecoveryTarget(publication) == recoveryDirectIntegration
	return op
}

func (s *Service) restore(ctx context.Context, w *work.Workflow, p *work.PublicationPhase, owner work.AttemptRef, disclosure PublicationRecovery) phaseexec.Result {
	target := activeRecoveryTarget(p)
	req := recoveryRequest(w, p, s.Source.Repository)
	if err := RestorePublicationInput(ctx, s.Git, req, disclosure); err != nil {
		return phaseexec.Result{Err: err}
	}
	if target == recoveryDirectIntegration {
		s.reporter().Outcome(progress.Success("Restored destination %s to %.7s", req.Branch, req.Input.Commit))
		return s.recordDirectIntegrationRecovery(ctx, owner, w, p, work.DirectRecoveryRestored)
	}
	s.reporter().Outcome(progress.Success("Restored publication input %.7s", req.Input.Commit))
	if target == recoveryDirectSync {
		return s.recordDirectSyncRecovery(ctx, owner, w, p, work.DirectRecoveryRestored)
	}
	public, err := PackagePublicCommit(ctx, s.Git, req)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	actual := work.CodeIdentity{Commit: public.Commit, Tree: public.Tree}
	s.afterExecute = func(err error) {
		if err == nil {
			s.reportPublicCommitSquashed(actual.Commit)
		}
	}
	return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		p.Packaging.Public = &actual
		return true, nil
	})}
}

func (s *Service) manualRepair(ctx context.Context, w *work.Workflow, p *work.PublicationPhase, owner work.AttemptRef) phaseexec.Result {
	switch activeRecoveryTarget(p) {
	case recoveryDirectIntegration:
		return s.recordDirectIntegrationRecovery(ctx, owner, w, p, work.DirectRecoveryManualRepair)
	case recoveryDirectSync:
		return s.recordDirectSyncRecovery(ctx, owner, w, p, work.DirectRecoveryManualRepair)
	default:
		reviewRef, _, err := w.PublicationReview(owner.Phase)
		if err != nil {
			return phaseexec.Result{Err: err}
		}
		code, err := s.observePublicationInput(ctx, w, owner, reviewRef, p.Input)
		if err != nil {
			return phaseexec.Result{Err: err}
		}
		s.preflight = nil
		commit := code.Commit
		s.afterExecute = func(err error) {
			if err == nil {
				s.reportSelectedRepairedInput(commit)
			}
		}
		return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
			p.Input = code
			p.Packaging = nil
			return true, nil
		})}
	}
}
