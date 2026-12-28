package review

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

func announceStep(opts PipelineRunOptions, step progress.Step) error {
	if opts.Reporter != nil {
		if err := opts.Reporter.Step(step); err != nil {
			return fmt.Errorf("%w: %w", ErrPresentationUnavailable, err)
		}
	}
	return nil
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

// ThreadActivitySummary counts saved thread actions attributable to one review
// step attempt or manual submission.
type ThreadActivitySummary struct {
	Opened   int
	Replies  int
	Resolved int
	Reopened int
}

// Empty reports whether no thread activity was recorded.
func (s ThreadActivitySummary) Empty() bool {
	return s.Opened == 0 && s.Replies == 0 && s.Resolved == 0 && s.Reopened == 0
}

// Outcome formats non-zero counts as a compact progress outcome, omitting IDs,
// outstanding totals, zero counts, and empty summaries.
func (s ThreadActivitySummary) Outcome() (progress.Outcome, bool) {
	if s.Empty() {
		return progress.Outcome{}, false
	}
	parts := make([]string, 0, 4)
	args := make([]any, 0, 4)
	if s.Opened > 0 {
		parts = append(parts, "%d opened")
		args = append(args, s.Opened)
	}
	if s.Replies > 0 {
		if s.Replies == 1 {
			parts = append(parts, "%d reply")
		} else {
			parts = append(parts, "%d replies")
		}
		args = append(args, s.Replies)
	}
	if s.Resolved > 0 {
		parts = append(parts, "%d resolved")
		args = append(args, s.Resolved)
	}
	if s.Reopened > 0 {
		parts = append(parts, "%d reopened")
		args = append(args, s.Reopened)
	}
	return progress.Info("Threads: "+strings.Join(parts, " · "), args...), true
}

// StepThreadActivity counts saved thread openings, replies, resolutions, and
// reopenings attributable to the exact recorded review step attempt.
func StepThreadActivity(w *work.Workflow, owner work.AttemptRef) ThreadActivitySummary {
	if w == nil || owner.Step == nil {
		return ThreadActivitySummary{}
	}
	phase, step := owner.Phase, *owner.Step
	matches := func(actor work.ThreadActor) bool {
		return actor.Phase == phase && actor.Step != nil && *actor.Step == step
	}
	var summary ThreadActivitySummary
	for _, thread := range w.Threads {
		for i, comment := range thread.Comments {
			if !matches(comment.By) {
				continue
			}
			if i == 0 {
				summary.Opened++
			} else {
				summary.Replies++
			}
		}
		for _, transition := range thread.Transitions {
			if !matches(transition.By) {
				continue
			}
			if transition.Resolved {
				summary.Resolved++
			} else {
				summary.Reopened++
			}
		}
	}
	return summary
}

func workflowAt(current work.State, owner work.AttemptRef) *work.Workflow {
	if current.RepositoryID == "" || owner.RepositoryID != current.RepositoryID || owner.TaskID != current.TaskID ||
		owner.Workflow < 0 || owner.Workflow >= len(current.Workflows) {
		return nil
	}
	return &current.Workflows[owner.Workflow]
}

func observedReviewerDuration(startedAt time.Time, exit *agentexec.ProcessExit) (time.Duration, bool) {
	if exit == nil || exit.At.IsZero() || startedAt.IsZero() || exit.At.Before(startedAt) {
		return 0, false
	}
	return exit.At.Sub(startedAt), true
}

func usageRecordSaved(opts taskstate.RecordRunUsageOptions) (usageSaved, costSaved bool) {
	if opts.Usage == nil {
		return false, false
	}
	switch opts.UsageCapture.Status {
	case taskstate.UsageCaptureUnknown, taskstate.UsageCaptureAmbiguous:
		return false, false
	}
	return true, opts.UsageCost != nil
}

func reviewerUsageOutcome(rec reviewerExecutionRecord) (progress.Outcome, bool) {
	if !rec.usageSaved {
		return progress.Outcome{}, false
	}
	if rec.costSaved {
		return progress.Success("Captured agent usage and costs"), true
	}
	return progress.Success("Captured agent usage"), true
}

func reviewerVerifiedOutcome(current work.State, c *reviewerCommand) (progress.Outcome, bool) {
	if c == nil || !c.launched || c.address.Step == nil {
		return progress.Outcome{}, false
	}
	_, p, err := currentReview(&current, c.address)
	if err != nil {
		return progress.Outcome{}, false
	}
	stepIndex := *c.address.Step
	step, ok := p.Steps[stepIndex].(*work.AgentReviewStep)
	if !ok || step == nil || step.Verdict == nil {
		return progress.Outcome{}, false
	}
	stepOutcome := p.StepOutcome(stepIndex)
	var outcome progress.Outcome
	switch {
	case stepOutcome == work.StepPassed && step.Verdict.Decision == work.VerdictApprove:
		outcome = progress.Success("Approved")
	case stepOutcome == work.StepChangesRequired && step.Verdict.Decision == work.VerdictSendBack:
		outcome = progress.SendBack("Sent back for changes")
	default:
		return progress.Outcome{}, false
	}
	if d, known := observedReviewerDuration(step.Execution.StartedAt, c.result.Exit); known {
		outcome = outcome.WithDuration(d)
	}
	return outcome, true
}

func reviewerMissingVerdictOutcome(taskID string, c *reviewerCommand) (progress.Outcome, bool) {
	if c == nil || !c.launched || c.result.Exit == nil {
		return progress.Outcome{}, false
	}
	retry := progress.Fieldf("Retry with", "orpheus task run %s", taskID)
	outcome := progress.Failure("Reviewer submitted no usable verdict")
	if c.result.Exit.Code > 0 {
		outcome = progress.Failure("Reviewer exited with exit code %d without a usable verdict", c.result.Exit.Code)
	}
	if d, ok := observedReviewerDuration(c.startedAt, c.result.Exit); ok {
		outcome = outcome.WithDuration(d)
	}
	return outcome.WithDetails(retry), true
}

func reviewerFailureOutcome(taskID string, c *reviewerCommand, contextCanceled bool, cause error) (progress.Outcome, bool) {
	if c == nil || !c.launched {
		return progress.Outcome{}, false
	}
	retry := progress.Fieldf("Retry with", "orpheus task run %s", taskID)
	inspectAndRetry := progress.Fieldf("Next", "confirm the reviewer has stopped, then inspect `orpheus task show review %s` before retrying `orpheus task run %s`", taskID, taskID)
	withDuration := func(outcome progress.Outcome) progress.Outcome {
		if d, ok := observedReviewerDuration(c.startedAt, c.result.Exit); ok {
			return outcome.WithDuration(d)
		}
		return outcome
	}

	switch {
	case !c.result.Started:
		return progress.Failure("Reviewer failed to start").WithDetails(retry), true
	case c.result.Exit == nil:
		return progress.Warning("Reviewer process outcome unknown").WithDetails(
			progress.Fieldf("Next", "inspect `orpheus task show review %s` before retrying `orpheus task run %s`", taskID, taskID),
		), true
	case c.record.terminalErr != nil:
		return progress.Warning("Reviewer result not saved; outcome unknown").WithDetails(inspectAndRetry), true
	case phaseexec.IsSaveError(c.processErr):
		return progress.Warning("Reviewer process checkpoint not saved; outcome unknown").WithDetails(inspectAndRetry), true
	case c.checkoutErr != nil:
		if classifyCheckoutFailure(c.checkoutErr) == work.CheckoutFailureInspection {
			return withDuration(progress.Warning("Checkout verification failed")), true
		}
		return withDuration(progress.Failure("Reviewer modified read-only checkout")), true
	case c.canceled:
		return progress.Warning("Reviewer canceled").WithDetails(retry), true
	case c.result.Exit.Code < 0:
		return withDuration(progress.Failure("Reviewer terminated by signal")).WithDetails(retry), true
	case c.processErr != nil:
		return reviewerProcessErrorOutcome(c, withDuration, retry), true
	case c.record.usageErr != nil:
		return withDuration(progress.Warning("Reviewer usage not saved; review stopped")).WithDetails(retry), true
	case errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || contextCanceled:
		return progress.Warning("Reviewer canceled").WithDetails(retry), true
	default:
		return progress.Warning("Reviewer verification failed; outcome unknown").WithDetails(inspectAndRetry), true
	}
}

func reviewerProcessErrorOutcome(
	c *reviewerCommand,
	withDuration func(progress.Outcome) progress.Outcome,
	retry progress.Field,
) progress.Outcome {
	if c.result.Exit.Code == 0 {
		return withDuration(progress.Failure("Reviewer execution failed")).WithDetails(retry)
	}
	return withDuration(progress.Failure("Reviewer exited with error")).WithDetails(retry)
}

func manualVerifiedOutcomes(current work.State, owner work.AttemptRef, taskID string) ([]progress.Outcome, bool) {
	if owner.Step == nil {
		return nil, false
	}
	w, p, err := currentReview(&current, owner)
	if err != nil {
		return nil, false
	}
	stepIndex := *owner.Step
	if stepIndex < 0 || stepIndex >= len(p.Steps) {
		return nil, false
	}
	step, ok := p.Steps[stepIndex].(*work.ManualReviewStep)
	if !ok || step == nil {
		return nil, false
	}
	switch step.Decision.(type) {
	case nil:
		return []progress.Outcome{manualPauseOutcome(taskID)}, true
	case *work.ApprovedReview:
		return manualSubmissionOutcomes(w, p, owner, stepIndex, progress.Success("Approved")), true
	case *work.RequestedChanges:
		return manualSubmissionOutcomes(w, p, owner, stepIndex, progress.SendBack("Sent back for changes")), true
	case *work.AbortedReview:
		return []progress.Outcome{
			progress.Failure("Review aborted").WithDetails(
				progress.Fieldf("Retry with", "orpheus task run %s", taskID),
			),
		}, true
	default:
		return nil, false
	}
}

func manualSubmissionOutcomes(w *work.Workflow, p *work.ReviewPhase, owner work.AttemptRef, stepIndex int, verdict progress.Outcome) []progress.Outcome {
	outcomes := make([]progress.Outcome, 0, 3)
	outcomes = append(outcomes, verdict)
	if activity, ok := StepThreadActivity(w, owner).Outcome(); ok {
		outcomes = append(outcomes, activity)
	}
	if skipped := manualSkippedStepNames(w, p, stepIndex); len(skipped) > 0 {
		outcomes = append(outcomes, progress.Warning("Skipped: %s", strings.Join(skipped, ", ")))
	}
	return outcomes
}

func skippedSlotNames(w *work.Workflow, p *work.ReviewPhase) []string {
	slots := w.ReviewContracts[p.Contract].Slots
	skipped := p.SkippedSlots()
	names := make([]string, 0, len(skipped))
	for _, slotIdx := range skipped {
		names = append(names, strings.TrimSpace(slots[slotIdx].ConfigKey))
	}
	return names
}

func manualSkippedStepNames(w *work.Workflow, p *work.ReviewPhase, stepIndex int) []string {
	if p.AgentHandoff == nil || p.AgentHandoff.ManualStep != stepIndex {
		return nil
	}
	return skippedSlotNames(w, p)
}

func limitSkippedStepNames(w *work.Workflow, p *work.ReviewPhase, reviewerStepIndex int) []string {
	if p.AgentHandoff == nil || p.AgentHandoff.ReviewerStep != reviewerStepIndex {
		return nil
	}
	return skippedSlotNames(w, p)
}

func reviewPassedWithWaiversOutcome(current work.State, owner work.AttemptRef) (progress.Outcome, bool) {
	w, p, err := currentReview(&current, owner)
	if err != nil {
		return progress.Outcome{}, false
	}
	outcome, err := w.ReviewOutcome(work.ReviewRef{Phase: owner.Phase})
	if err != nil || outcome != work.ReviewPassedWithWaivers {
		return progress.Outcome{}, false
	}
	if selected, err := w.Revision(p.Scope.RevisionRef(owner.Phase)); err == nil {
		return progress.Success("%s passed review with waivers", formatRevisionNumber(selected.Number)).AtPhaseLevel(), true
	}
	return progress.Success("Passed review with waivers").AtPhaseLevel(), true
}

func isRepairAssessmentSlot(current work.State, owner work.AttemptRef) bool {
	if owner.Step == nil {
		return false
	}
	w, p, err := currentReview(&current, owner)
	if err != nil {
		return false
	}
	slot, _, ok := p.StepSlotAttempt(*owner.Step)
	if !ok {
		return false
	}
	slots := w.ReviewContracts[p.Contract].Slots
	return slot >= 0 && slot < len(slots) && slots[slot].RepairAssessment
}

func limitReachedOutcome() progress.Outcome {
	return progress.Warning("Autonomous repair limit reached").AtPhaseLevel()
}

func limitRouteVerifiedOutcomes(current work.State, owner work.AttemptRef) ([]progress.Outcome, bool) {
	if owner.Step == nil {
		return nil, false
	}
	phaseOwner := owner
	phaseOwner.Step = nil
	w, p, err := currentReview(&current, phaseOwner)
	if err != nil {
		return nil, false
	}
	stepIndex := *owner.Step
	if stepIndex < 0 || stepIndex >= len(p.Steps) {
		return nil, false
	}
	step, ok := p.Steps[stepIndex].(*work.AgentReviewStep)
	if !ok || step == nil || step.LimitDecision == nil {
		return nil, false
	}
	slots := w.ReviewContracts[p.Contract].Slots
	stepName := ""
	if step.Slot >= 0 && step.Slot < len(slots) {
		stepName = strings.TrimSpace(slots[step.Slot].ConfigKey)
	}
	switch step.LimitDecision.Route {
	case work.LimitRepair:
		return []progress.Outcome{
			progress.SendBack("Additional repair authorized").AtPhaseLevel(),
		}, true
	case work.LimitContinue:
		if stepName != "" {
			return []progress.Outcome{
				progress.Warning("Overrode %s send-back", stepName).AtPhaseLevel(),
			}, true
		}
		return []progress.Outcome{
			progress.Warning("Overrode reviewer send-back").AtPhaseLevel(),
		}, true
	case work.LimitManual:
		outcomes := []progress.Outcome{
			progress.Warning("Selected manual review").AtPhaseLevel(),
		}
		if skipped := limitSkippedStepNames(w, p, stepIndex); len(skipped) > 0 {
			outcomes = append(outcomes, progress.Warning("Skipped: %s", strings.Join(skipped, ", ")).AtPhaseLevel())
		}
		return outcomes, true
	default:
		return nil, false
	}
}

func limitStopOutcome(ctx context.Context, taskID string, cause error) progress.Outcome {
	resume := progress.Fieldf("Resume with", "orpheus task run %s", taskID)
	switch {
	case errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil):
		return progress.Warning("Repair limit decision canceled").WithDetails(resume).AtPhaseLevel()
	case cause == nil:
		return progress.Paused("Repair limit decision paused").WithDetails(resume).AtPhaseLevel()
	default:
		return progress.Warning("Repair limit input unavailable").WithDetails(resume).AtPhaseLevel()
	}
}

func priorFindingDecisionOutcome(choice priorFindingChoice) (progress.Outcome, bool) {
	switch choice.action {
	case FreshReviewBlockerActionKeep:
		return progress.Warning("Earlier finding %d remains open", choice.number).AtPhaseLevel(), true
	case FreshReviewBlockerActionAddressedManually:
		return progress.Warning("Earlier finding %d marked addressed manually: %s", choice.number, choice.reason).AtPhaseLevel(), true
	case FreshReviewBlockerActionWaive:
		return progress.Warning("Earlier finding %d waived: %s", choice.number, choice.reason).AtPhaseLevel(), true
	default:
		return progress.Outcome{}, false
	}
}

func priorFindingsBlockedOutcome(taskID string, interrupted bool) progress.Outcome {
	resume := progress.Fieldf("Resume with", "orpheus task run %s", taskID)
	if interrupted {
		return progress.Warning("Prior finding decisions interrupted; no fresh review started").WithDetails(resume).AtPhaseLevel()
	}
	return progress.Failure("Fresh review blocked by remaining prior findings").WithDetails(resume).AtPhaseLevel()
}

func priorFindingsUnavailableOutcome(taskID string) progress.Outcome {
	return progress.Warning("Prior finding decision input unavailable").WithDetails(
		progress.Fieldf("Resume with", "orpheus task run %s", taskID),
	).AtPhaseLevel()
}

func reviewBlockedStopOutcome(taskID string) progress.Outcome {
	return progress.Failure("Review blocked by remaining findings").WithDetails(
		progress.Fieldf("Next", "inspect `orpheus task show review %s`, then run `orpheus task run %s`", taskID, taskID),
	).AtPhaseLevel()
}

func checkoutRecoveryGuidance(f CheckoutFailure) string {
	if f.IsInspectionFailure() {
		return "Orpheus could not confirm whether the checkout changed. Roll back discards any staged, unstaged, and non-ignored untracked changes in this task checkout. Ignored files and unrelated branches are preserved. Quit without restoring leaves the checkout untouched for inspection."
	}
	return "Roll back discards staged, unstaged, and non-ignored untracked changes in this task checkout. Ignored files and unrelated branches are preserved. Quit without restoring preserves changes for inspection."
}

func checkoutRecoveryDisclosureFields(f CheckoutFailure) []progress.Field {
	headline := progress.Disclosure("Review checkout violation: %s", f.Reason)
	if f.IsInspectionFailure() {
		headline = progress.Disclosure("Review checkout verification failed: %s", f.Reason)
	}
	return []progress.Field{
		headline.AtPhaseLevel().WithDetails(
			progress.Fieldf("Checkout", "%s", f.Workdir),
			progress.Fieldf("Restoration target", "%s at %s", f.Candidate.Identity.Ref, f.Candidate.Identity.Commit),
			progress.Fieldf("", "%s", checkoutRecoveryGuidance(f)),
			progress.Fieldf("", "Review remains failed; restoration does not pass the step or authorize delivery."),
		),
	}
}

func checkoutPromptStopOutcome(
	ctx context.Context,
	taskID string,
	f CheckoutFailure,
	cause error,
) progress.Outcome {
	var resumeDetails []progress.Field
	if taskID != "" {
		resumeDetails = []progress.Field{progress.Fieldf("Resume with", "orpheus task run %s", taskID)}
	}
	switch {
	case errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil):
		if f.IsInspectionFailure() {
			return progress.Warning("Checkout recovery canceled; checkout left untouched in %s", f.Workdir).WithDetails(resumeDetails...).AtPhaseLevel()
		}
		return progress.Warning("Checkout recovery canceled; changes preserved in %s", f.Workdir).WithDetails(resumeDetails...).AtPhaseLevel()
	case cause != nil:
		if f.IsInspectionFailure() {
			return progress.Warning("Checkout recovery input unavailable; checkout left untouched in %s", f.Workdir).WithDetails(resumeDetails...).AtPhaseLevel()
		}
		return progress.Warning("Checkout recovery input unavailable; changes preserved in %s", f.Workdir).WithDetails(resumeDetails...).AtPhaseLevel()
	default:
		if f.IsInspectionFailure() {
			return progress.Warning("Checkout left untouched; checkout state unverified in %s", f.Workdir).WithDetails(resumeDetails...).AtPhaseLevel()
		}
		return progress.Warning("Checkout left untouched; changes preserved in %s", f.Workdir).WithDetails(resumeDetails...).AtPhaseLevel()
	}
}

func checkoutRestorationOutcome(
	ctx context.Context,
	taskID string,
	f CheckoutFailure,
	recovery CheckoutRecovery,
	receiptSaved bool,
	cause error,
) progress.Outcome {
	var retryDetails []progress.Field
	var resumeDetails []progress.Field
	if taskID != "" {
		retryDetails = []progress.Field{progress.Fieldf("Retry with", "orpheus task run %s", taskID)}
		resumeDetails = []progress.Field{progress.Fieldf("Resume with", "orpheus task run %s", taskID)}
	}
	switch {
	case recovery.restored && receiptSaved:
		return progress.Warning("Checkout restored. The review step remains failed; no approval or publication was authorized.").WithDetails(retryDetails...).AtPhaseLevel()
	case recovery.restored:
		details := append([]progress.Field{
			progress.Fieldf("", "The review step remains failed; no approval or publication was authorized."),
		}, retryDetails...)
		return progress.Warning("Checkout restored, but the local recovery receipt could not be saved").WithDetails(details...).AtPhaseLevel()
	case recovery.restoreAttempted:
		if errors.Is(recovery.restoreErr, context.Canceled) || errors.Is(recovery.restoreErr, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil) {
			return progress.Warning("Checkout restoration canceled; changes may remain in %s", f.Workdir).WithDetails(resumeDetails...).AtPhaseLevel()
		}
		details := append([]progress.Field{
			progress.Fieldf("Restoration target", "%s at %s", f.Candidate.Identity.Ref, f.Candidate.Identity.Commit),
		}, retryDetails...)
		return progress.Failure("Checkout restoration failed; changes may remain in %s", f.Workdir).WithDetails(details...).AtPhaseLevel()
	case errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil):
		if f.IsInspectionFailure() {
			return progress.Warning("Checkout restoration canceled; checkout left untouched in %s", f.Workdir).WithDetails(resumeDetails...).AtPhaseLevel()
		}
		return progress.Warning("Checkout restoration canceled; changes preserved in %s", f.Workdir).WithDetails(resumeDetails...).AtPhaseLevel()
	default:
		if f.IsInspectionFailure() {
			return progress.Warning("Checkout restoration did not run; checkout left untouched in %s", f.Workdir).WithDetails(retryDetails...).AtPhaseLevel()
		}
		return progress.Warning("Checkout restoration did not run; changes preserved in %s", f.Workdir).WithDetails(retryDetails...).AtPhaseLevel()
	}
}

func manualPauseOutcome(taskID string) progress.Outcome {
	return progress.Paused("Review paused").WithDetails(
		progress.Fieldf("Resume with", "orpheus task run %s", taskID),
	)
}

func latestAgentReviewStepName(latest taskstate.ReviewAttempt) string {
	for i := len(latest.Steps) - 1; i >= 0; i-- {
		if latest.Steps[i].Kind == taskstate.ReviewStepKindAgentReview {
			return latest.Steps[i].Name
		}
	}
	return ""
}

func reviewerRecoveryOutcome(taskID string, latest taskstate.ReviewAttempt, inspection phaseexec.AttachedExecutionInspection) (progress.Outcome, bool) {
	stepName := latestAgentReviewStepName(latest)
	switch inspection.Condition {
	case phaseexec.AttachedExecutionRecoverable:
		outcome := progress.Warning("Reviewer interrupted (%s); outcome unknown", inspection.Reason)
		if stepName != "" {
			outcome = progress.Warning("Reviewer %s interrupted (%s); outcome unknown", stepName, inspection.Reason)
		}
		return outcome.WithDetails(
			progress.Fieldf("Warning", "candidate may contain reviewer mutations; inspect `cd \"$(orpheus task dir %s)\" && git status --short && git diff`", taskID),
			progress.Fieldf("Next", "inspect `orpheus task show review %s`, then run `orpheus task run %s`", taskID, taskID),
		), true
	case phaseexec.AttachedExecutionLive:
		outcome := progress.Warning("Reviewer still active (%s)", inspection.Reason)
		if stepName != "" {
			outcome = progress.Warning("Reviewer %s still active (%s)", stepName, inspection.Reason)
		}
		return outcome.WithDetails(
			progress.Fieldf("Next", "wait for it to finish, then inspect `orpheus task show review %s`", taskID),
		), true
	case phaseexec.AttachedExecutionUnverifiable:
		outcome := progress.Warning("Reviewer process state unverifiable (%s)", inspection.Reason)
		if stepName != "" {
			outcome = progress.Warning("Reviewer %s process state unverifiable (%s)", stepName, inspection.Reason)
		}
		return outcome.WithDetails(
			progress.Fieldf("Next", "inspect `orpheus doctor` and `orpheus task show review %s`, verify it stopped, then retry `orpheus task run %s`", taskID, taskID),
		), true
	default:
		return progress.Outcome{}, false
	}
}
