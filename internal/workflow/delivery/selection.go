package delivery

import (
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
)

type committedPublication struct {
	workflowIndex, phaseIndex int
	workflow                  *work.Workflow
	publication               *work.PublicationPhase
	reviewRef                 work.ReviewRef
	review                    *work.ReviewPhase
	prepared                  *work.WorkContext
	destination               *work.Destination
}

func selectCommittedPublication(snapshot *work.State, item task.Task) (committedPublication, error) {
	if err := snapshot.Validate(); err != nil {
		return committedPublication{}, err
	}
	if len(snapshot.Workflows) == 0 {
		return committedPublication{}, errors.New("publication requires a workflow")
	}
	wi := len(snapshot.Workflows) - 1
	w := &snapshot.Workflows[wi]
	pi, err := publicationPhaseIndex(w)
	if err != nil {
		return committedPublication{}, err
	}
	p := w.Phases[pi].(*work.PublicationPhase)
	reviewRef, review, err := w.PublicationReview(pi)
	if err != nil {
		return committedPublication{}, err
	}
	latest, exists := w.LatestOutput()
	if !exists || latest != review.Scope.RevisionRef(reviewRef.Phase) {
		return committedPublication{}, errors.New("newer local output requires its own review before publication")
	}
	prepared := w.Context()
	metadata := item.OrpheusMetadata()
	if !metadata.HasBranch || !metadata.HasWorktree || metadata.Branch != prepared.TaskBranch || metadata.Worktree != prepared.Directory {
		return committedPublication{}, errors.New("task-source execution target differs from the workflow")
	}
	if item.Status != task.StatusInProgress {
		return committedPublication{}, fmt.Errorf("task %s is %s, expected in_progress for publication", item.ID, item.Status)
	}
	destination := w.FixedDestination()
	if destination == nil || destination.Branch == prepared.TaskBranch {
		return committedPublication{}, errors.New("publication destination cannot be the task branch")
	}

	return committedPublication{
		workflowIndex: wi,
		phaseIndex:    pi,
		workflow:      w,
		publication:   p,
		reviewRef:     reviewRef,
		review:        review,
		prepared:      prepared,
		destination:   destination,
	}, nil
}
