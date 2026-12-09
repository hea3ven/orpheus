package review

import (
	"fmt"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

type ManualDecision string

const (
	ManualApprove        ManualDecision = ManualDecision(DecisionApprove)
	ManualContinue       ManualDecision = ManualDecision(DecisionContinue)
	ManualRequestChanges ManualDecision = ManualDecision(DecisionRequestChanges)
	ManualAbort          ManualDecision = ManualDecision(DecisionAbort)
)

type ManualSubmission struct {
	Decision ManualDecision
	Threads  ThreadEdits
}

// applyManualSubmission changes only the candidate already validated by Respond.
// The runner discards it on any validation or persistence failure.
func applyManualSubmission(snapshot *work.State, owner work.AttemptRef, submission ManualSubmission, at time.Time) (bool, error) {
	w := snapshot.ActiveWorkflow()
	phase := w.LastPhase().(*work.ReviewPhase)
	step := phase.Steps[*owner.Step].(*work.ManualReviewStep)
	decision, err := manualDecision(snapshot, owner, w.ReviewContracts[phase.Contract].Slots[step.Slot], submission.Decision, at)
	if err != nil {
		return false, err
	}
	if submission.Decision != ManualAbort {
		actor := work.ThreadActor{Phase: owner.Phase, Step: owner.Step}
		if err := applyThreadEdits(w, actor, submission.Threads, at); err != nil {
			return false, err
		}
	}
	step.Decision = decision
	return true, nil
}

func manualDecision(snapshot *work.State, owner work.AttemptRef, slot work.ReviewSlot, choice ManualDecision, at time.Time) (work.ManualAssessment, error) {
	switch choice {
	case ManualApprove, ManualContinue:
		// The handoff relationship supplies the scope of the override.
		return &work.ApprovedReview{At: at}, nil
	case ManualAbort:
		return &work.AbortedReview{At: at, Reason: "Operator stopped manual review"}, nil
	case ManualRequestChanges:
		result := &work.RequestedChanges{At: at}
		if slot.RepairAssessment {
			// Only the existing failed-check gate links required check dispositions.
			projected, err := taskstate.Project(*snapshot)
			if err != nil {
				return nil, err
			}
			latest, _ := taskstate.LatestReview(projected)
			for _, f := range latest.Findings {
				if f.Address != nil && f.Address.Step != *owner.Step && taskstate.IsOpenBlockingReviewFinding(f) {
					result.Targets = append(result.Targets, *f.Address)
				}
			}
		}
		return result, nil
	default:
		return nil, fmt.Errorf("invalid manual decision %q", choice)
	}
}

func manualCommandFailed(result work.ProcessResult) bool {
	if result == nil {
		return false
	}
	exit, ok := result.(*work.ExitedProcess)
	return !ok || exit.Code == nil || *exit.Code != 0
}
