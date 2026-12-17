package delivery

import (
	"context"
	"errors"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

type Answer interface{ deliveryAnswer() }
type PauseAnswer struct{}
type RestoreAnswer struct{ Checkout PublicationRecovery }
type ManualRepairAnswer struct{}

func (PauseAnswer) deliveryAnswer()        {}
func (RestoreAnswer) deliveryAnswer()      {}
func (ManualRepairAnswer) deliveryAnswer() {}

// Pending reconstructs the typed unanswered decision from committed facts.
func Pending(current work.State) *Request {
	w := current.ActiveWorkflow()
	if w == nil {
		return nil
	}
	p, ok := w.LastPhase().(*work.PublicationPhase)
	if !ok {
		return nil
	}
	id := phaseexec.InputID{Owner: work.AttemptRef{RepositoryID: current.RepositoryID, TaskID: current.TaskID, Workflow: len(current.Workflows) - 1, Phase: len(w.Phases) - 1}, Version: current.Version}
	if p.NeedsPublicationRecovery() {
		id.Kind = RecoveryInput
		return &Request{ID: id}
	}
	return nil
}

func validateInput(current work.State, id phaseexec.InputID) error {
	request := Pending(current)
	if request == nil {
		return phaseexec.ErrStaleInput
	}
	actual := request.ID
	if actual.Version != id.Version || actual.Kind != id.Kind || !actual.Owner.Equal(id.Owner) {
		return phaseexec.ErrStaleInput
	}
	return nil
}

// Respond validates a phase-specific answer and returns its operation. No answer
// writes state or executes an external effect until the runner accepts it.
func (s *Service) Respond(current work.State, id phaseexec.InputID, answer Answer) (phaseexec.Operation, error) {
	if err := validateInput(current, id); err != nil {
		return phaseexec.Operation{}, err
	}
	switch answer.(type) {
	case PauseAnswer, RestoreAnswer, ManualRepairAnswer:
	default:
		return phaseexec.Operation{}, errors.New("response does not match pending publication interaction")
	}
	_, pause := answer.(PauseAnswer)
	op := operation("respond to publication interaction", id.Owner, func(snapshot *work.State, _ *work.Workflow, _ *work.PublicationPhase) (phaseexec.Prepared, error) {
		if err := validateInput(*snapshot, id); err != nil {
			return phaseexec.Prepared{}, err
		}
		if pause {
			return phaseexec.Prepared{}, nil
		}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			return s.applyAnswer(ctx, *snapshot, id, answer)
		}}, nil
	})
	op.SharedMutation = !pause && current.ActiveWorkflow().LastPhase().(*work.PublicationPhase).Integration != nil
	return op, nil
}

func (s *Service) applyAnswer(ctx context.Context, snapshot work.State, id phaseexec.InputID, answer Answer) phaseexec.Result {
	switch response := answer.(type) {
	case RestoreAnswer:
		return s.restore(ctx, snapshot, id.Owner, response)
	case ManualRepairAnswer:
		return s.manualRepair(ctx, snapshot, id.Owner)
	}
	return phaseexec.Result{Err: errors.New("unsupported publication answer")}
}

func (s *Service) restore(ctx context.Context, snapshot work.State, owner work.AttemptRef, response RestoreAnswer) phaseexec.Result {
	w := snapshot.ActiveWorkflow()
	p := w.LastPhase().(*work.PublicationPhase)
	if err := s.validateRecovery(ctx, w, p); err != nil {
		return phaseexec.Result{Err: err}
	}
	req := recoveryRequest(w, p, s.Source.Repository)
	if err := RestorePublicationInput(ctx, s.Git, req, response.Checkout); err != nil {
		return phaseexec.Result{Err: err}
	}
	if p.DirectSync != nil || p.Integration != nil {
		return s.repairedPublicHistory(ctx, owner, w, p)
	}
	public, err := PackagePublicCommit(ctx, s.Git, req)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	actual := work.CodeIdentity{Commit: public.Commit, Tree: public.Tree}
	return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		p.Operation.Public = &actual
		return true, nil
	})}
}

func (s *Service) manualRepair(ctx context.Context, snapshot work.State, owner work.AttemptRef) phaseexec.Result {
	w := snapshot.ActiveWorkflow()
	p := w.LastPhase().(*work.PublicationPhase)
	if err := s.validateRecovery(ctx, w, p); err != nil {
		return phaseexec.Result{Err: err}
	}
	if p.DirectSync != nil || p.Integration != nil {
		return s.repairedPublicHistory(ctx, owner, w, p)
	}
	plan := publicationContinuation(p)
	nextOwner := owner
	nextOwner.Phase++
	if err := s.observePublicationInput(ctx, w, nextOwner, &plan, nil); err != nil {
		return phaseexec.Result{Err: err}
	}
	return phaseexec.Result{Update: appendPublication(owner, &plan)}
}
