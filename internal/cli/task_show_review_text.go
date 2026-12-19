package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
)

func renderTaskShowReview(output io.Writer, repoName string, item task.Task, state taskstate.TaskState, scope reviewShowScope) error {
	view, err := selectReviewRead(reviewReadIdentity{TaskID: item.ID, RepositoryName: repoName}, state, scope)
	if err != nil {
		return err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Review state for %s (repo %s)\n", item.ID, repoName)
	switch v := view.(type) {
	case reviewReadHistory:
		appendReviewHistoryText(&text, v)
	case reviewReadAttempt:
		appendReviewAttempt(&text, v)
	case reviewReadStep:
		appendReviewStep(&text, v)
	}
	if err := appendReviewGuidance(&text, item, state, scope); err != nil {
		return err
	}
	_, err = io.WriteString(output, text.String())
	return err
}

func appendReviewHistoryText(text *strings.Builder, view reviewReadHistory) {
	if len(view.Attempts) == 0 {
		if view.Workflow > 0 {
			fmt.Fprintf(text, "\nNo review attempts recorded for %s in workflow %d.\n", view.TaskID, view.Workflow)
		} else {
			fmt.Fprintf(text, "\nNo review attempts recorded for %s.\n", view.TaskID)
		}
		return
	}
	fmt.Fprintln(text, "\nAuthoritative review history:")
	workflow := 0
	for _, attempt := range view.Attempts {
		if workflow != attempt.Workflow {
			workflow = attempt.Workflow
			fmt.Fprintf(text, "  Workflow %d (--workflow %d):\n", workflow, workflow)
		}
		fmt.Fprintf(text, "  Attempt %d: %s\n", attempt.Attempt, formatReviewValue(string(attempt.Status)))

	}
	fmt.Fprintln(text, "\nInspect an attempt with `orpheus task show review <task-id> <review-attempt> --workflow <workflow>`. Use the workflow shown for that attempt.")
}

func appendReviewAttempt(text *strings.Builder, v reviewReadAttempt) {
	fmt.Fprintf(text, "\nReview attempt %d (workflow %d):\n  Status: %s\n  Pipeline: %s\n", v.Attempt, v.Workflow, formatReviewValue(string(v.Status)), formatReviewValue(v.Pipeline))
	if v.Outcome != "" {
		fmt.Fprintf(text, "  Outcome: %s\n", v.Outcome)
	}
	if !v.StartedAt.IsZero() {
		fmt.Fprintf(text, "  Started: %s\n", v.StartedAt.Format(time.RFC3339))
	}
	if v.LastResultObservedAt != nil {
		fmt.Fprintf(text, "  Last result observed: %s\n", v.LastResultObservedAt.Format(time.RFC3339))
	}
	if v.AutonomousBudgetExhausted {
		fmt.Fprintln(text, "  Autonomous follow-up limit reached")
	}
	if v.AutomatedBlockerDecisionKept {
		fmt.Fprintln(text, "  Automated blocker decisions: kept")
	}
	if v.AutomatedBlockerDecisionInterrupted {
		fmt.Fprintln(text, "  Automated blocker decisions: interrupted")
	}
	if v.Status == taskstate.ReviewStatusWaitingForAutomatedDecision {
		fmt.Fprintln(text, "  Automated blocker decisions: paused")
	}
	appendReviewObservation(text, "Review observation", v.Failure)
	appendReviewScope(text, v)
	appendReviewAttemptSteps(text, v)
	appendReviewFollowUpRuns(text, v.FollowUpRuns)
	if len(v.CreatedTasks) > 0 {
		fmt.Fprintln(text, "\nCreated follow-up tasks:")
		for _, receipt := range v.CreatedTasks {
			fmt.Fprintf(text, "  %s (step %d, %s)\n", receipt.TaskID, receipt.Step, receipt.RecordedAt.Format(time.RFC3339))
		}
	}
	fmt.Fprintf(text, "\nInspect a step with `orpheus task show review %s %d --step <step-id> --workflow %d`.\n", v.TaskID, v.Attempt, v.Workflow)
	fmt.Fprintf(text, "List threads with `orpheus task show thread %s --workflow %d`.\n", v.TaskID, v.Workflow)
}

func appendReviewScope(text *strings.Builder, v reviewReadAttempt) {
	s := v.Scope
	if s == nil {
		return
	}
	fmt.Fprintf(text, "\nCommitted scope (workflow %d):\n  Full-task comparison: %s -> %s\n", v.Workflow, s.Baseline.Commit, s.Revision.Commit)
	fmt.Fprintf(text, "  Baseline tree: %s\n  Reviewed tree: %s\n  Retained ref: %s\n", s.Baseline.Tree, s.Revision.Tree, s.Revision.RetainedRef)
	if s.DeltaFrom != nil {
		fmt.Fprintf(text, "  Repair-delta comparison: %s -> %s\n  Repair-delta base tree: %s\n  Repair-delta base retained ref: %s\n", s.DeltaFrom.Commit, s.Revision.Commit, s.DeltaFrom.Tree, s.DeltaFrom.RetainedRef)
	}
	fmt.Fprintf(text, "  Reviewed destination: %s/%s at %s\n  Captured requirements: %s\n", s.Destination.Remote, s.Destination.Branch, s.Destination.Commit, s.Requirements)
}

func appendReviewAttemptSteps(text *strings.Builder, v reviewReadAttempt) {
	fmt.Fprintln(text, "\nRequired steps:")
	for _, required := range v.RequiredSteps {
		fmt.Fprintf(text, "  - %d: %s (%s)", required.ID, compactReviewText(required.Name), required.Kind)
		if required.Step > 0 {
			fmt.Fprintf(text, " · step %d", required.Step)
		} else if required.SkipReason != "" {
			fmt.Fprintf(text, " · skipped (not run: %s)", required.SkipReason)
		}
		fmt.Fprintln(text)
	}
	fmt.Fprintf(text, "Pending requirements: %s\n", formatReviewIDs(v.PendingRequirements))
	fmt.Fprintln(text, "\nRecorded steps:")
	for _, step := range v.Steps {
		fmt.Fprintf(text, "  - %d: %s (%s) · %s%s\n", step.ID, compactReviewText(step.Name), step.Kind, formatReviewValue(string(step.Outcome)), reviewStepSuffix(step))
		appendStepDecisionAndCheck(text, step)
	}
}

func appendStepDecisionAndCheck(text *strings.Builder, step reviewReadStepRef) {
	if step.Repairs != nil {
		route := string(step.LimitRoute)
		if route == "" {
			route = "unanswered"
		}
		fmt.Fprintf(text, "    Repair limit after %d repairs: %s\n", *step.Repairs, route)
	}
	if step.Verdict != nil {
		fmt.Fprintf(text, "    Verdict: %s\n", step.Verdict.Decision)
	}
	if step.Kind == taskstate.ReviewStepKindCheck && step.Command != "" {
		fmt.Fprintf(text, "    Command: %s", step.Command)
		if step.ExitCode != nil {
			fmt.Fprintf(text, " (exit %d)", *step.ExitCode)
		}
		fmt.Fprintln(text)
	}
}

func reviewStepSuffix(step reviewReadStepRef) string {
	if step.Superseded {
		return " · superseded"
	}
	return ""
}

func appendReviewStep(text *strings.Builder, v reviewReadStep) {
	fmt.Fprintf(text, "\nStep %d: %s (%s) · %s%s\n", v.ID, formatReviewValue(v.Name), v.Kind, formatReviewValue(string(v.Outcome)), reviewStepSuffix(v.reviewReadStepRef))
	fmt.Fprintf(text, "  Workflow: %d\n  Attempt: %d\n  Requirement: %d\n", v.Workflow, v.Attempt, v.Requirement)
	appendStepDecisionAndCheck(text, v.reviewReadStepRef)
	appendReviewResult(text, "Result", v.Result)
	appendReviewExecution(text, v.Execution)
	appendReviewObservation(text, "Assessment", v.Assessment)
	for i := range v.CheckDecisions {
		appendReviewObservation(text, "Check decision", &v.CheckDecisions[i])
	}
	appendReviewObservation(text, "Failure", v.Failure)
	for _, failure := range v.ReadOnlyFailures {
		appendReviewObservation(text, "Read-only verification", &failure)
	}
	for _, pause := range v.DecisionPauses {
		appendReviewObservation(text, "Automated decision pause", &pause)
	}
	if v.InspectionPending != nil && *v.InspectionPending {
		fmt.Fprintln(text, "  Inspection command: no result observed yet")
	}
	for i := range v.InspectionInterruptions {
		appendReviewResult(text, "Canceled inspection command", &v.InspectionInterruptions[i])
	}
}

func appendReviewResult(text *strings.Builder, label string, result *reviewReadProcess) {
	if result == nil {
		return
	}
	fmt.Fprintf(text, "  %s: %s\n", label, result.Kind)
	if result.ExitCode != nil {
		fmt.Fprintf(text, "    Exit code: %d\n", *result.ExitCode)
	}
	if result.FinishedAt != nil {
		fmt.Fprintf(text, "    Finished: %s\n", result.FinishedAt.Format(time.RFC3339))
	}
	if result.ObservedAt != nil {
		fmt.Fprintf(text, "    Observed: %s\n", result.ObservedAt.Format(time.RFC3339))
	}
	appendReviewField(text, "    Reason", result.Reason)
	appendReviewField(text, "    Trigger", result.Trigger)
}

func appendReviewObservation(text *strings.Builder, label string, observation *reviewReadObservation) {
	if observation == nil {
		return
	}
	fmt.Fprintf(text, "  %s: %s at %s\n", label, observation.Kind, observation.At.Format(time.RFC3339))
	appendReviewField(text, "    Reason", observation.Reason)
}

func appendReviewExecution(text *strings.Builder, e *reviewReadExecution) {
	if e == nil {
		return
	}
	fmt.Fprintf(text, "  Execution:\n    Status: %s\n", e.Status)
	for _, pair := range []struct{ label, value string }{
		{"Profile", e.Profile}, {"Harness", e.Harness}, {"Model", e.Model}, {"Observed model", e.ObservedModel}, {"Thinking", e.Thinking},
		{"Command", e.Command}, {"Args", strings.Join(e.Args, " ")}, {"Session name", e.SessionName},
	} {
		appendReviewField(text, "    "+pair.label, pair.value)
	}
	if !e.StartedAt.IsZero() {
		fmt.Fprintf(text, "    Started: %s\n", e.StartedAt.Format(time.RFC3339))
	}
	if e.SupervisorPID > 0 {
		fmt.Fprintf(text, "    Supervisor PID: %d\n", e.SupervisorPID)
	}
	if e.ChildPID > 0 {
		fmt.Fprintf(text, "    Child PID: %d\n", e.ChildPID)
	}
	if e.DurationMillis != nil {
		fmt.Fprintf(text, "    Duration: %dms\n", *e.DurationMillis)
	}
	if s := e.Session; s != nil {
		appendReviewField(text, "    Session ID", s.ID)
		appendReviewField(text, "    Session log path", s.LogPath)
	}
	if u := e.Usage; u != nil {
		cachedInput := "unknown"
		if u.CachedInputTokens != nil {
			cachedInput = strconv.Itoa(*u.CachedInputTokens)
		}
		fmt.Fprintf(text, "    Usage: input=%d cached_input=%s output=%d reasoning_output=%d total=%d\n", u.InputTokens, cachedInput, u.OutputTokens, u.ReasoningOutputTokens, u.TotalTokens)
	}
	if c := e.UsageCost; c != nil {
		fmt.Fprintf(text, "    Usage cost: %d micro-USD (%s; %s; %s)\n", c.AmountMicroUSD, c.Kind, c.Currency, c.Source)
		if len(c.PricingContributors) > 0 {
			appendReviewField(text, "    Usage cost pricing contributors", formatReviewPricingContributors(c.PricingContributors))
		}
		appendReviewField(text, "    Usage cost notes", c.Notes)
	}
	if c := e.UsageCapture; c != nil {
		fmt.Fprintf(text, "    Usage capture: %s (%s; candidates=%d)\n", c.Status, c.Reason, c.CandidateCount)
	}
}

func formatReviewPricingContributors(contributors []reviewReadUsagePricing) string {
	parts := make([]string, 0, len(contributors))
	for _, contributor := range contributors {
		label := fmt.Sprintf(
			"%s/%s/%s",
			formatTaskStatsField(contributor.Provider),
			formatTaskStatsField(contributor.Model),
			formatTaskStatsField(contributor.ServiceTier),
		)
		if date := strings.TrimSpace(contributor.EffectiveDate); date != "" {
			label += " (" + date + ")"
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, ", ")
}

func appendReviewFollowUpRuns(text *strings.Builder, runs []reviewReadFollowUpRun) {
	if len(runs) == 0 {
		return
	}
	fmt.Fprintln(text, "\nFollow-up runs:")
	for _, run := range runs {
		fmt.Fprintf(text, "  - Run attempt %d: %s", run.Attempt, run.Status)
		if run.Completion {
			fmt.Fprint(text, " (completion recorded)")
		}
		fmt.Fprintln(text)
	}
}

func formatReviewIDs(ids []int) string {
	formatted := make([]string, 0, len(ids))
	for _, id := range ids {
		formatted = append(formatted, strconv.Itoa(id))
	}
	return formatReviewValue(strings.Join(formatted, ", "))
}

func appendReviewField(text *strings.Builder, label, value string) {
	if value != "" {
		fmt.Fprintf(text, "%s: %s\n", label, value)
	}
}

func appendReviewGuidance(text *strings.Builder, item task.Task, state taskstate.TaskState, scope reviewShowScope) error {
	if scope.stepNumber > 0 || (scope.workflow > 0 && scope.workflow != state.CurrentWorkflow+1) {
		return nil
	}
	if latest, ok := taskstate.LatestReview(state); ok {
		if scope.reviewAttempt == 0 || scope.reviewAttempt == latest.Attempt {
			return renderReviewNextStep(text, item, state, latest)
		}
	} else if !item.Status.Terminal() {
		if len(state.Reviews) > 0 {
			fmt.Fprintf(text, "\nNo review is recorded in the current workflow; run `orpheus task run %s` to continue current work.\n", item.ID)
		} else {
			fmt.Fprintf(text, "Next step: run `orpheus task run %s` after task work is ready.\n", item.ID)
		}
	}
	return nil
}
