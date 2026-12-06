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
	case reviewReadFinding:
		appendReviewFinding(&text, v)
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
		fmt.Fprintf(text, "  Attempt %d: %s (%d authoritative finding(s))\n", attempt.Attempt, formatReviewValue(string(attempt.Status)), len(attempt.Findings))
		for _, f := range attempt.Findings {
			fmt.Fprintf(text, "    - %d/%d · %s · %s · %s\n", attempt.Attempt, f.ID, f.Type, f.Status, f.Title)
		}
	}
	fmt.Fprintln(text, "\nInspect an attempt with `orpheus task show review <task-id> <review-attempt> --workflow <workflow>` or a finding with `orpheus task show review <task-id> <review-attempt> <finding-number> --workflow <workflow>`. Use the workflow shown for that attempt.")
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
		fmt.Fprintln(text, "  Historical autonomous review: invocation budget exhausted")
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
	appendReviewFindingRefs(text, v.Attempt, v.Findings)
	appendReviewFollowUpRuns(text, "Follow-up runs", v.FollowUpRuns, false)
	if len(v.CreatedTasks) > 0 {
		fmt.Fprintln(text, "\nCreated follow-up tasks:")
		for _, link := range v.CreatedTasks {
			if link.Finding > 0 {
				fmt.Fprintf(text, "  - %s (finding %d)", link.TaskID, link.Finding)
			} else {
				fmt.Fprintf(text, "  - %s (audit-only, step %d)", link.TaskID, link.Step)
			}
			if link.RecordedAt != nil {
				fmt.Fprintf(text, " at %s", link.RecordedAt.Format(time.RFC3339))
			}
			fmt.Fprintln(text)
		}
	}
	fmt.Fprintf(text, "\nInspect a step with `orpheus task show review %s %d --step <step-id> --workflow %d`.\n", v.TaskID, v.Attempt, v.Workflow)
	fmt.Fprintf(text, "Inspect a finding with `orpheus task show review %s %d <finding-number> --workflow %d`.\n", v.TaskID, v.Attempt, v.Workflow)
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
		}
		fmt.Fprintln(text)
	}
	fmt.Fprintf(text, "Pending requirements: %s\n", formatReviewIDs(v.PendingRequirements))
	fmt.Fprintln(text, "\nRecorded steps:")
	for _, step := range v.Steps {
		fmt.Fprintf(text, "  - %d: %s (%s) · %s%s\n", step.ID, compactReviewText(step.Name), step.Kind, formatReviewValue(string(step.Outcome)), reviewStepSuffix(step))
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
	appendReviewResult(text, "Result", v.Result)
	appendReviewExecution(text, v.Execution)
	appendReviewAssessment(text, v.TaskID, v.Assessment)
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
	appendReviewFindingRefs(text, v.Attempt, v.Findings)
	if len(v.AuditFindings) > 0 {
		fmt.Fprintln(text, "\nAudit-only findings:")
		for _, f := range v.AuditFindings {
			fmt.Fprintf(text, "\n  Title: %s\n  Type: %s\n  Audit-only: %s\n", f.Title, f.Type, f.AuditReason)
			appendReviewFindingContent(text, f.reviewReadFindingContent)
			appendReviewCreatedTask(text, f.CreatedTask)
		}
	}
}

func appendReviewAssessment(text *strings.Builder, taskID string, assessment *reviewReadAssessment) {
	if assessment == nil {
		return
	}
	appendReviewObservation(text, "Assessment", &assessment.reviewReadObservation)
	if len(assessment.Targets) == 0 {
		return
	}
	fmt.Fprintln(text, "  Assessment targets:")
	for _, target := range assessment.Targets {
		if target.Finding > 0 {
			fmt.Fprintf(text, "    - Finding %d/%d (workflow %d): orpheus task show review %s %d %d --workflow %d\n", target.Attempt, target.Finding, target.Workflow, taskID, target.Attempt, target.Finding, target.Workflow)
			continue
		}
		fmt.Fprintf(text, "    - %s (audit-only: %s): orpheus task show review %s %d --step %d --workflow %d\n", compactReviewText(target.Title), target.AuditReason, taskID, target.Attempt, target.Step, target.Workflow)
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
		appendReviewField(text, "    Usage cost notes", c.Notes)
	}
	if c := e.UsageCapture; c != nil {
		fmt.Fprintf(text, "    Usage capture: %s (%s; candidates=%d)\n", c.Status, c.Reason, c.CandidateCount)
	}
}

func appendReviewFindingRefs(text *strings.Builder, attempt int, findings []reviewReadFindingRef) {
	fmt.Fprintln(text, "\nAuthoritative findings:")
	if len(findings) == 0 {
		fmt.Fprintln(text, "  (none recorded)")
	}
	for _, f := range findings {
		fmt.Fprintf(text, "  - %d/%d · %s · %s · %s\n", attempt, f.ID, f.Type, f.Status, f.Title)
	}
}

func appendReviewFinding(text *strings.Builder, v reviewReadFinding) {
	fmt.Fprintf(text, "\nAuthoritative finding %d/%d:\n  Workflow: %d\n", v.Attempt, v.ID, v.Workflow)
	if v.Step > 0 {
		fmt.Fprintf(text, "  Step: %d (`orpheus task show review %s %d --step %d --workflow %d`)\n", v.Step, v.TaskID, v.Attempt, v.Step, v.Workflow)
	}
	fmt.Fprintf(text, "  Type: %s\n  Title: %s\n  Status: %s\n", v.Type, v.Title, v.Status)
	appendReviewField(text, "  Status reason", v.StatusReason)
	if v.StatusRecordedAt != nil {
		fmt.Fprintf(text, "  Status recorded at: %s\n", v.StatusRecordedAt.Format(time.RFC3339))
	}
	if c := v.TypeChange; c != nil {
		fmt.Fprintf(text, "  Type change: %s -> %s at %s\n", c.From, c.To, c.RecordedAt.Format(time.RFC3339))
		appendReviewField(text, "  Type change reason", c.Reason)
	}
	appendReviewFindingContent(text, v.reviewReadFindingContent)
	appendReviewCreatedTask(text, v.CreatedTask)
	appendReviewFollowUpRuns(text, "Associated follow-up runs", v.FollowUpRuns, true)
}

func appendReviewCreatedTask(text *strings.Builder, receipt *reviewReadCreatedTask) {
	if receipt == nil {
		return
	}
	fmt.Fprintf(text, "  Created follow-up task: %s\n", receipt.TaskID)
	if receipt.RecordedAt != nil {
		fmt.Fprintf(text, "  Created follow-up task at: %s\n", receipt.RecordedAt.Format(time.RFC3339))
	}
}

func appendReviewFindingContent(text *strings.Builder, v reviewReadFindingContent) {
	fmt.Fprintf(text, "  Description: %s\n", v.Description)
	appendReviewField(text, "  Suggested action", v.SuggestedAction)
	if p := v.TaskProposal; p != nil {
		fmt.Fprintf(text, "  Proposed task title: %s\n  Proposed task description: %s\n  Proposed task acceptance criteria: %s\n", p.Title, p.Description, p.AcceptanceCriteria)
	}
}

func appendReviewFollowUpRuns(text *strings.Builder, label string, runs []reviewReadFollowUpRun, findingDetail bool) {
	fmt.Fprintf(text, "\n%s:\n", label)
	if len(runs) == 0 {
		fmt.Fprintln(text, "  (none recorded)")
	}
	for _, run := range runs {
		fmt.Fprintf(text, "  - Run attempt %d: %s", run.Attempt, run.Status)
		if findingDetail {
			if run.Completion {
				fmt.Fprintln(text, " (completion recorded)")
			} else {
				fmt.Fprintln(text, " (no completion)")
			}
			continue
		}
		fmt.Fprintf(text, " (required blocking findings %s; advisory opportunities %s)\n", formatReviewIDs(run.RequiredFindings), formatReviewIDs(run.AdvisoryFindings))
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
	if scope.stepNumber > 0 || scope.findingNumber > 0 || (scope.workflow > 0 && scope.workflow != state.CurrentWorkflow+1) {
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
