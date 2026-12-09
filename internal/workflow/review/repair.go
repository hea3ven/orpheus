package review

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// RepairNeeded authorizes a targeted implementation transition from Review.
type RepairNeeded struct {
	Review   taskstate.ReviewAttempt
	FollowUp taskstate.ReviewFollowUp
}

// RepairAdmission drives the boundary where a blocked Review would otherwise
// request another repair. It does not own retries of an entered Implementation.
type RepairAdmission struct {
	Paths        state.Paths
	Repository   task.Repository
	PipelineName string
}

// Next presents an existing manual assessment before considering another repair.
// A new required assessment is saved before Next can return its input request.
func (s RepairAdmission) Next(current work.State) (phaseexec.Selection[DecisionRequest, RepairNeeded], error) {
	var none phaseexec.Selection[DecisionRequest, RepairNeeded]
	w := current.ActiveWorkflow()
	if _, ok := w.LastPhase().(*work.ReviewPhase); !ok {
		return none, errors.New("repair admission requires the active review")
	}
	pending, err := PendingDecision(current)
	if err != nil {
		return none, err
	}
	if pending != nil && pending.ID.Kind == ManualInputKind {
		return phaseexec.Await[DecisionRequest, RepairNeeded](*pending), nil
	}
	view, err := taskstate.Project(current)
	if err != nil {
		return none, err
	}
	latest, ok := taskstate.LatestReview(view)
	if !ok {
		return none, errors.New("repair admission requires the active review")
	}
	followUp, ok := RepairTargets(view, latest)
	if !ok {
		return none, errors.New("active review is not ready to request repair")
	}
	config, err := LoadConfig(s.Paths)
	if err != nil {
		return none, err
	}
	streak := autonomousRepairStreak(view)
	threaded := threadedReturn(current, latest)
	atCap := streak >= config.MaxAutonomousReviewAttempts
	if threaded && atCap && agentSendBack(current) {
		return phaseexec.Run[DecisionRequest, RepairNeeded](stopAtRepairCap(latest.Address, streak, config.MaxAutonomousReviewAttempts)), nil
	}
	needsAssessment := !threaded && atCap
	// The built-in assessment needs no live pipeline, but an explicit override
	// must still be valid before advancing the review.
	if !needsAssessment || s.PipelineName != "" {
		if _, err := ResolvePausedTaskReviewPipeline(s.Paths, s.Repository, latest, s.PipelineName); err != nil {
			return none, err
		}
	}
	if needsAssessment {
		return phaseexec.Run[DecisionRequest, RepairNeeded](requireRepairAssessment(latest.Address)), nil
	}
	return phaseexec.Return[DecisionRequest](RepairNeeded{Review: latest, FollowUp: followUp}), nil
}

// RepairTargets describes a blocked review's eligible findings. It is also
// used for read-only routing advice, which does not authorize implementation.
func RepairTargets(view taskstate.TaskState, latest taskstate.ReviewAttempt) (taskstate.ReviewFollowUp, bool) {
	if latest.Status != taskstate.ReviewStatusBlocked || latest.AutomatedBlockerDecisionInterrupted {
		return taskstate.ReviewFollowUp{}, false
	}
	if view.Work != nil && threadedReturn(*view.Work, latest) {
		if latest.AutonomousBudgetExhausted {
			return taskstate.ReviewFollowUp{}, false
		}
		return taskstate.ReviewFollowUp{ReviewAttempt: latest.Attempt}, true
	}
	indexes, eligible := taskstate.UntargetedBlockingFindingIndexesForFollowUpInState(view, latest)
	if !eligible || len(indexes) == 0 {
		return taskstate.ReviewFollowUp{}, false
	}
	return taskstate.ReviewFollowUp{
		ReviewAttempt:          latest.Attempt,
		FindingIndexes:         indexes,
		AdvisoryFindingIndexes: taskstate.EligibleAdvisoryFindingIndexes(latest),
	}, true
}

func threadedReturn(current work.State, latest taskstate.ReviewAttempt) bool {
	if len(latest.Steps) == 0 || current.ActiveWorkflow() == nil {
		return false
	}
	phase := current.ActiveWorkflow().Phases[latest.Address.Phase].(*work.ReviewPhase)
	switch step := phase.Steps[len(phase.Steps)-1].(type) {
	case *work.AgentReviewStep:
		return step.Verdict != nil && step.Verdict.Decision == work.VerdictSendBack
	case *work.ManualReviewStep:
		decision, ok := step.Decision.(*work.RequestedChanges)
		return ok && len(decision.Targets) == 0 && len(step.Findings) == 0
	}
	return false
}

func agentSendBack(current work.State) bool {
	phase := current.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	step, ok := phase.Steps[len(phase.Steps)-1].(*work.AgentReviewStep)
	return ok && step.Verdict != nil && step.Verdict.Decision == work.VerdictSendBack
}

const repairCapOperation = "stop at autonomous review limit"

func stopAtRepairCap(owner work.AttemptRef, used, maximum int) phaseexec.Operation {
	return phaseexec.Operation{Name: repairCapOperation, Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		_, phase, err := currentReview(current, owner)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		phase.RepairBudgetStops = append(phase.RepairBudgetStops, work.RepairBudgetStop{At: time.Now().UTC(), Used: used, Maximum: maximum})
		return phaseexec.Prepared{Changed: true}, nil
	}}
}

func autonomousRepairStreak(view taskstate.TaskState) int {
	w := view.Work.ActiveWorkflow()
	streak := 0
	assessed := make(map[int]bool)
	for _, review := range view.Reviews {
		if review.Address.Workflow != view.CurrentWorkflow {
			continue
		}
		phase := w.Phases[review.Address.Phase].(*work.ReviewPhase)
		output := phase.Scope.Output.Phase
		if slices.ContainsFunc(phase.Steps, isManualAssessment) {
			streak = 0
			assessed[output] = true
		}
		// Fresh attempts may re-review the same repair output. Failed repairs
		// never own an output, and an unfinished review is not a completed loop.
		if assessed[output] || (review.Status != taskstate.ReviewStatusBlocked && review.Status != taskstate.ReviewStatusPassed) {
			continue
		}
		if effort := w.Phases[output].(*work.ImplementationPhase); effort.FollowUp != nil || len(effort.TargetFindings) > 0 {
			streak++
			assessed[output] = true
		}
	}
	return streak
}

func isManualAssessment(step work.ReviewStep) bool {
	if manual, ok := step.(*work.ManualReviewStep); ok {
		switch manual.Decision.(type) {
		case *work.ApprovedReview, *work.RequestedChanges:
			return true
		}
	}
	return false
}

// repairAssessmentStep rebuilds the command-free step from the captured slot,
// rather than requiring it to exist in live pipeline configuration.
func repairAssessmentStep(attempt taskstate.ReviewAttempt) (Step, bool) {
	if attempt.Status == taskstate.ReviewStatusWaitingForManual && len(attempt.Steps) > 0 {
		last := attempt.Steps[len(attempt.Steps)-1]
		if last.RepairAssessment {
			return Step{Kind: KindManual, Name: last.Name}, true
		}
	}
	return Step{}, false
}

func requireRepairAssessment(owner work.AttemptRef) phaseexec.Operation {
	return phaseexec.Operation{Name: "require manual assessment before repair", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		w, phase, err := currentReview(current, owner)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		contract := w.ReviewContracts[phase.Contract]
		name := "repair-assessment"
		for suffix := 2; slices.ContainsFunc(contract.Slots, func(slot work.ReviewSlot) bool { return slot.ConfigKey == name }); suffix++ {
			name = fmt.Sprintf("repair-assessment-%d", suffix)
		}
		slot := len(contract.Slots)
		contract.Slots = append(slices.Clone(contract.Slots), work.ReviewSlot{Kind: work.ReviewManual, ConfigKey: name, RepairAssessment: true})
		phase.Contract = len(w.ReviewContracts)
		w.ReviewContracts = append(w.ReviewContracts, contract)
		phase.Steps = append(phase.Steps, &work.ManualReviewStep{Slot: slot, InspectionPending: new(false)})
		return phaseexec.Prepared{Changed: true}, nil
	}}
}
