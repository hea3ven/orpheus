package agent

import (
	"fmt"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

func resolveFollowUpContext(snapshot taskstate.TaskState, owner *work.Workflow, ref work.AttemptRef) (*ContextFollowUp, error) {
	effort := owner.Phases[ref.Phase].(*work.ImplementationPhase)
	var origin int
	switch {
	case effort.FollowUp != nil:
		origin = effort.FollowUp.Phase
	case len(effort.TargetFindings) != 0:
		origin = effort.TargetFindings[0].Phase
	default:
		return nil, nil
	}
	for _, review := range snapshot.Reviews {
		if review.Address.Workflow == ref.Workflow && review.Address.Phase == origin {
			return &ContextFollowUp{ReviewAttempt: review.Attempt}, nil
		}
	}
	return nil, fmt.Errorf("cannot locate originating review for follow-up")
}
