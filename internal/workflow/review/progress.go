package review

import (
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// Notice identifies a semantic stopping boundary; frontends supply prose.
type Notice string

const (
	NoticeManualPending       Notice = "manual_pending"
	NoticeLimitPending        Notice = "limit_pending"
	NoticeBlocked             Notice = "blocked"
	NoticeDecisionPaused      Notice = "decision_paused"
	NoticeDecisionInterrupted Notice = "decision_interrupted"
)

func reportNotice(opts PipelineRunOptions, notice Notice, step Step) error {
	if opts.Report != nil {
		if err := opts.Report(notice, step); err != nil {
			return fmt.Errorf("%w: %w", ErrPresentationUnavailable, err)
		}
	}
	return nil
}

func announceStep(opts PipelineRunOptions, step progress.Step) error {
	if opts.Reporter != nil {
		if err := opts.Reporter.Step(step); err != nil {
			return fmt.Errorf("%w: %w", ErrPresentationUnavailable, err)
		}
	}
	return nil
}

func announceStepStarted(opts PipelineRunOptions, step Step, heading progress.Step) error {
	if err := announceStep(opts, heading); err != nil {
		return err
	}
	return notifyStepStarted(opts, step)
}

func selectionDisclosureFields(notice RevisionSelectionNotice) []progress.Field {
	label := "Implementation"
	addedHeader := "Commits not in the implementation history:"
	if notice.AfterFailedCheck {
		label = "Previous review"
		addedHeader = "Commits not in the previous review history:"
	}
	fields := make([]progress.Field, 0, 3)
	fields = append(fields,
		progress.Disclosure("Selected review commit: %s (%s)", notice.Selection.Revision.Commit, notice.Selection.Relationship),
		progress.Fieldf(label+" commit", "%s", notice.ComparedTo),
	)
	if len(notice.Selection.AddedCommits) > 0 {
		details := make([]progress.Field, 0, len(notice.Selection.AddedCommits))
		for _, commit := range notice.Selection.AddedCommits {
			details = append(details, progress.Fieldf("", "%s", commit))
		}
		fields = append(fields, progress.Fieldf("", addedHeader).WithDetails(details...))
	}
	return fields
}

func reviewScopeFields(current work.State, owner work.AttemptRef) ([]progress.Field, error) {
	w, p, err := currentReview(&current, owner)
	if err != nil {
		return nil, err
	}
	attempt := 0
	for i := 0; i <= owner.Phase; i++ {
		if _, ok := w.Phases[i].(*work.ReviewPhase); ok {
			attempt++
		}
	}
	fields := make([]progress.Field, 0, 4)
	if attempt > 1 {
		fields = append(fields, progress.Fieldf("Attempt", "%d", attempt))
	}
	if name := w.ReviewContracts[p.Contract].PipelineKey; name != "" {
		fields = append(fields, progress.Fieldf("Pipeline", "%s", name))
	}
	fields = append(fields, reviewRevisionScopeFields(w, p, owner.Phase)...)
	return fields, nil
}

func reviewRevisionScopeFields(w *work.Workflow, p *work.ReviewPhase, reviewPhase int) []progress.Field {
	ctx := w.Context()
	if ctx == nil || ctx.Baseline.Commit == "" {
		return nil
	}
	selected, err := w.Revision(p.Scope.RevisionRef(reviewPhase))
	if err != nil {
		return nil
	}
	fields := []progress.Field{
		progress.Fieldf("Full task", "base → %s (%.7s)", formatRevisionNumber(selected.Number), selected.Code.Commit),
	}
	if p.Scope.DeltaFrom == nil {
		return fields
	}
	deltaFrom, err := w.Revision(*p.Scope.DeltaFrom)
	if err != nil || deltaFrom.Code.Commit == selected.Code.Commit {
		return fields
	}
	return append(fields, progress.Fieldf("Repair delta", "%s → %s", formatRevisionNumber(deltaFrom.Number), formatRevisionNumber(selected.Number)))
}

func formatRevisionNumber(number int) string {
	return fmt.Sprintf("R%d", number)
}

func progressStep(current work.State, owner work.AttemptRef) (progress.Step, error) {
	w, p, err := currentReview(&current, owner)
	if err != nil {
		return progress.Step{}, err
	}
	if owner.Step == nil {
		return progress.Step{}, errors.New("review step progress requires a recorded step")
	}
	stepIndex := *owner.Step
	slot, attempt, ok := p.StepSlotAttempt(stepIndex)
	if !ok {
		return progress.Step{}, errors.New("review step progress requires a recorded step")
	}
	reviewer := ""
	if agent, ok := p.Steps[stepIndex].(*work.AgentReviewStep); ok {
		reviewer = agent.Execution.Profile
	}
	slots := w.ReviewContracts[p.Contract].Slots
	required := slots[slot]
	return progress.Step{
		Name:     required.ConfigKey,
		Kind:     required.Kind,
		Position: slot + 1,
		Total:    len(slots),
		Attempt:  attempt,
		Reviewer: reviewer,
	}, nil
}

type answeredFinding struct {
	Number int
	Action DecisionAction
	Reason string
}

func answeredFindingsFromReview(req AutomatedAssessmentRequest, decisions []AutomatedBlockerDecision) []answeredFinding {
	numbersByIndex := make(map[int]int, len(req.Review.Blockers))
	for _, blocker := range req.Review.Blockers {
		number := blocker.Number
		if number <= 0 {
			number = blocker.Index + 1
		}
		numbersByIndex[blocker.Index] = number
	}
	answered := make([]answeredFinding, 0, len(decisions))
	for _, decision := range decisions {
		number := numbersByIndex[decision.FindingIndex]
		if number <= 0 {
			number = decision.FindingIndex + 1
		}
		answered = append(answered, answeredFinding{
			Number: number,
			Action: DecisionAction(decision.Action),
			Reason: decision.Reason,
		})
	}
	return answered
}

func interruptedCheckStep(current work.State, owner work.AttemptRef) (name string, stepIndex int, ok bool) {
	w, p, err := currentReview(&current, owner)
	if err != nil || len(p.Steps) == 0 {
		return "", 0, false
	}
	stepIndex = len(p.Steps) - 1
	step, isCheck := p.Steps[stepIndex].(*work.CheckStep)
	if !isCheck || step.Interruption == nil {
		return "", 0, false
	}
	slots := w.ReviewContracts[p.Contract].Slots
	if step.Slot < 0 || step.Slot >= len(slots) {
		return "", 0, false
	}
	return slots[step.Slot].ConfigKey, stepIndex, true
}

func resumedAutomatedCheckFields(current work.State, owner work.AttemptRef) ([]progress.Field, error) {
	w, p, err := currentReview(&current, owner)
	if err != nil {
		return nil, err
	}
	if len(p.Steps) == 0 {
		return nil, nil
	}
	step, ok := p.Steps[len(p.Steps)-1].(*work.CheckStep)
	if !ok || step.Result == nil || step.Result.ExitCode == nil {
		return nil, nil
	}
	slots := w.ReviewContracts[p.Contract].Slots
	if step.Slot < 0 || step.Slot >= len(slots) {
		return nil, nil
	}
	name := slots[step.Slot].ConfigKey
	code := *step.Result.ExitCode
	if code < 0 {
		return []progress.Field{progress.Fieldf("Failed check", "%s (terminated by signal)", name)}, nil
	}
	return []progress.Field{progress.Fieldf("Failed check", "%s (exit code %d)", name, code)}, nil
}

func checkPassOutcome(c *checkCommand) progress.Outcome {
	outcome := progress.Success("Passed")
	if c != nil && c.hasDuration {
		outcome = outcome.WithDuration(c.elapsed)
	}
	return outcome
}

func checkFailureOutcome(taskID string, c *checkCommand) (progress.Outcome, bool) {
	if c == nil || !c.ranCommand || c.err == nil {
		return progress.Outcome{}, false
	}
	if c.canceled {
		return progress.Warning("Check canceled").WithDetails(
			progress.Fieldf("Retry with", "orpheus task run %s", taskID),
		), true
	}
	if c.exitErr != nil {
		code := c.exitErr.ExitCode()
		var outcome progress.Outcome
		if code < 0 {
			outcome = progress.Failure("Terminated by signal")
		} else {
			outcome = progress.Failure("Failed with exit code %d", code)
		}
		if c.hasDuration {
			outcome = outcome.WithDuration(c.elapsed)
		}
		return outcome, true
	}
	return progress.Failure("Failed to start").WithDetails(
		progress.Fieldf("Retry with", "orpheus task run %s", taskID),
	), true
}

func checkResultUnsavedOutcome(taskID string) progress.Outcome {
	return progress.Warning("Check result not saved; outcome unknown").WithDetails(
		progress.Fieldf("Next", "confirm the command has stopped, then retry `orpheus task run %s`", taskID),
	)
}

func automatedDecisionOutcomes(answered []answeredFinding, ambiguous bool) []progress.Outcome {
	outcomes := make([]progress.Outcome, 0, len(answered))
	for _, decision := range answered {
		switch decision.Action {
		case DecisionWaive:
			if ambiguous {
				outcomes = append(outcomes, progress.Warning("Finding %d waived: %s", decision.Number, decision.Reason))
			} else {
				outcomes = append(outcomes, progress.Warning("Waived: %s", decision.Reason))
			}
		case DecisionDowngrade:
			if ambiguous {
				outcomes = append(outcomes, progress.Warning("Finding %d downgraded to advisory: %s", decision.Number, decision.Reason))
			} else {
				outcomes = append(outcomes, progress.Warning("Downgraded to advisory: %s", decision.Reason))
			}
		case DecisionKeep:
			if ambiguous {
				outcomes = append(outcomes, progress.Failure("Finding %d kept as blocker", decision.Number))
			} else {
				outcomes = append(outcomes, progress.Failure("Kept as blocker"))
			}
		}
	}
	return outcomes
}

func automatedPauseOutcome(taskID string, kind work.AutomatedDecisionPauseKind) progress.Outcome {
	if kind == work.DecisionPaused {
		return progress.Paused("Decision paused").WithDetails(
			progress.Fieldf("Resume with", "orpheus task run %s", taskID),
		)
	}
	return progress.Warning("Decision input unavailable").WithDetails(
		progress.Fieldf("Resume with", "orpheus task run %s", taskID),
	)
}

func automatedCanceledOutcome(taskID string) progress.Outcome {
	return progress.Warning("Decision canceled").WithDetails(
		progress.Fieldf("Resume with", "orpheus task run %s", taskID),
	)
}
