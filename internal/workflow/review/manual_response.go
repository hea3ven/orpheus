package review

import (
	"context"
	"fmt"
	"slices"
	"time"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

const ManualInputKind = "manual_review"

// Assessments owns typed Review decisions. CLI supplies terminal editing and
// the shared runner supplies persistence; neither interprets the answer.
type Assessments struct {
	Paths      state.Paths
	Repository task.Repository
	Git        interface {
		VerifyRevision(context.Context, string, gitmeta.CheckoutIdentity, gitmeta.Revision) error
	}
}

func manualActions(phase *work.ReviewPhase, slot work.ReviewSlot) []DecisionAction {
	actions := []DecisionAction{DecisionPause, DecisionAbort}
	switch {
	case phase.AgentHandoff != nil && phase.AgentHandoff.ManualStep == len(phase.Steps)-1:
		actions = append(actions, DecisionContinue)
	case !slot.RepairAssessment:
		actions = append(actions, DecisionApprove)
	}
	return append(actions, DecisionRequestChanges)
}

func (s Assessments) manualResponse(pending DecisionRequest, answer ManualSubmission) (phaseexec.Operation, error) {
	action := DecisionAction(answer.Decision)
	if action == DecisionPause || !slices.Contains(pending.Actions, action) {
		return phaseexec.Operation{}, fmt.Errorf("manual decision %q is not available for this assessment; choose from %v", action, pending.Actions)
	}
	return s.decisionOperation(pending.ID, "submit manual assessment", false, func(current *work.State, request DecisionRequest, at time.Time) (bool, error) {
		return applyManualSubmission(current, request.ID.Owner, answer, at)
	}), nil
}
