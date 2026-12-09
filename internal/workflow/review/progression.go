package review

import (
	"errors"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

// Progression describes Review's own next boundary, not a workflow route.
// A completed pipeline that cannot request repair stops this invocation rather
// than immediately starting a fresh assessment of the same output.
type Progression uint8

const (
	ReviewFresh Progression = iota
	ReviewContinue
	ReviewActive
	ReviewRecoverCheckout
	ReviewRequestRepair
	ReviewHandoff
	ReviewPassed
	ReviewBlocked
)

// NextProgress derives review work from the active occurrence. An outstanding
// assessment takes precedence over aggregate findings, including the forced
// manual assessment appended by repair admission.
func NextProgress(current work.State, completed bool) (taskstate.ReviewAttempt, Progression, error) {
	view, err := taskstate.Project(current)
	if err != nil {
		return taskstate.ReviewAttempt{}, 0, err
	}
	latest, ok := taskstate.LatestReview(view)
	if !ok {
		return latest, 0, errors.New("active review is missing")
	}
	return latest, ProgressFor(view, latest, completed), nil
}

// ProgressFor also supplies the underlying review facts for read-only advice.
func ProgressFor(view taskstate.TaskState, latest taskstate.ReviewAttempt, completed bool) Progression {
	phase := view.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	if phase.CheckoutRecovery != nil && phase.CheckoutRecovery.RestoredAt == nil {
		return ReviewRecoverCheckout
	}
	switch latest.Status {
	case taskstate.ReviewStatusRunning:
		if taskstate.HasUnkeptAutomatedBlockingFindingsInState(view, latest) {
			return ReviewFresh
		}
		if len(phase.Steps) != 0 {
			switch last := phase.Steps[len(phase.Steps)-1].(type) {
			case *work.CheckStep:
				if last.Result == nil && last.StartFailure == nil {
					return ReviewActive
				}
			case *work.AgentReviewStep:
				if _, running := last.Execution.Process.(*work.RunningProcess); running {
					return ReviewActive
				}
			}
		}
		return ReviewContinue
	case taskstate.ReviewStatusWaitingForManual, taskstate.ReviewStatusWaitingForAutomatedDecision:
		return ReviewContinue
	case taskstate.ReviewStatusBlocked:
		if savedAgentCapStop(latest) {
			return ReviewHandoff
		}
		if _, ok := RepairTargets(view, latest); ok {
			return ReviewRequestRepair
		}
		if completed {
			return ReviewBlocked
		}
	case taskstate.ReviewStatusPassed:
		return ReviewPassed
	}
	return ReviewFresh
}
