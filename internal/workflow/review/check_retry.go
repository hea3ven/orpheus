package review

import (
	"context"
	"fmt"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

// pausedCheckCommitChanged classifies the branch tip without admitting it.
// Admission still verifies and retains the selected Revision.
func pausedCheckCommitChanged(ctx context.Context, current work.State, owner work.AttemptRef, git ReviewCandidateGit) (bool, error) {
	w := current.ActiveWorkflow()
	if !endedWithFailedCheck(w) {
		return false, nil
	}
	waiting, err := waitingForAutomatedDecision(current, owner)
	if err != nil || !waiting {
		return false, err
	}
	candidate, err := CommittedInput(taskstate.TaskState{Work: &current}, owner)
	if err != nil {
		return false, err
	}
	head, err := git.CheckoutIdentity(ctx, w.Context().Directory)
	if err != nil {
		return false, fmt.Errorf("task run %s: inspect paused check checkout: %w", current.TaskID, err)
	}
	return head.Ref == candidate.Identity.Ref && head.Commit != candidate.Identity.Commit, nil
}

func waitingForAutomatedDecision(current work.State, owner work.AttemptRef) (bool, error) {
	latest, err := reviewAt(current, owner)
	return latest.Status == taskstate.ReviewStatusWaitingForAutomatedDecision, err
}

func endedWithFailedCheck(w *work.Workflow) bool {
	p, ok := w.LastPhase().(*work.ReviewPhase)
	if !ok || len(p.Steps) == 0 {
		return false
	}
	step, ok := p.Steps[len(p.Steps)-1].(*work.CheckStep)
	return ok && (step.StartFailure != nil || step.Result != nil && *step.Result.ExitCode != 0)
}
