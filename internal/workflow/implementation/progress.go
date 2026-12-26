package implementation

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

func buildLaunchContextFields(current work.State, p *work.ImplementationPhase, start DispatchStartResult) []progress.Field {
	fields := make([]progress.Field, 0, 4)
	if start.Attempt.Attempt > 1 {
		fields = append(fields, progress.Fieldf("Attempt", "%d", start.Attempt.Attempt))
	}
	if implementer := implementerLabel(start.Attempt.Execution); implementer != "" {
		fields = append(fields, progress.Fieldf("Implementer", "%s", implementer))
	}
	if field, ok := followUpContextField(current.ActiveWorkflow(), p, start.Attempt.ReviewFollowUp); ok {
		fields = append(fields, field)
	}
	if launch := start.Attempt.Execution.Launch; launch != nil && launch.Mode == taskstate.AgentLaunchResumed {
		sessionID := ""
		if launch.SourceSession != nil {
			sessionID = strings.TrimSpace(launch.SourceSession.ID)
		}
		if sessionID != "" {
			fields = append(fields, progress.Fieldf("Session", "reused from attempt %d (%s)", launch.SourceRunAttempt, sessionID))
		} else {
			fields = append(fields, progress.Fieldf("Session", "reused from attempt %d", launch.SourceRunAttempt))
		}
	}
	return fields
}

func implementerLabel(execution taskstate.AgentExecution) string {
	for _, candidate := range []string{execution.Profile, execution.Agent, execution.Command} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func followUpContextField(w *work.Workflow, p *work.ImplementationPhase, followUp *taskstate.ReviewFollowUp) (progress.Field, bool) {
	if followUp == nil {
		return progress.Field{}, false
	}
	target := ""
	if p.Input != nil {
		if number, ok := w.RevisionNumber(*p.Input); ok {
			target = formatRevisionNumber(number)
		}
	}
	if target == "" {
		if followUp.ReviewAttempt <= 0 {
			return progress.Field{}, false
		}
		target = fmt.Sprintf("review %d", followUp.ReviewAttempt)
	}
	switch len(followUp.FindingIndexes) {
	case 0:
		return progress.Fieldf("Follow-up", "%s", target), true
	case 1:
		return progress.Fieldf("Follow-up", "%s · finding %s", target, formatFindingIndexes(followUp.FindingIndexes)), true
	default:
		return progress.Fieldf("Follow-up", "%s · findings %s", target, formatFindingIndexes(followUp.FindingIndexes)), true
	}
}

func formatRevisionNumber(number int) string {
	return fmt.Sprintf("R%d", number)
}

func formatFindingIndexes(indexes []int) string {
	labels := make([]string, 0, len(indexes))
	for _, index := range indexes {
		labels = append(labels, strconv.Itoa(index+1))
	}
	return strings.Join(labels, ", ")
}

func reportExecutionResult(
	reporter progress.Reporter,
	taskID string,
	startedAt time.Time,
	result agent.ExecutionResult,
	recorded executionRecord,
) {
	switch {
	case !result.Started:
		if result.Err != nil {
			reporter.Outcome(progress.Failure("Agent failed to start").WithDetails(
				progress.Fieldf("Retry with", "orpheus task run %s", taskID),
			))
		} else {
			reporter.Outcome(progress.Warning("Agent process outcome unknown").WithDetails(
				progress.Fieldf("Inspect", "orpheus task show workflow %s", taskID),
			))
		}
		return
	case result.Exit == nil:
		reporter.Outcome(progress.Warning("Agent process outcome unknown").WithDetails(
			progress.Fieldf("Inspect", "orpheus task show workflow %s", taskID),
		))
	default:
		outcome := combinedExitOutcome(taskID, result.Exit.Code, recorded)
		if duration, ok := observedDuration(startedAt, result.Exit); ok {
			outcome = outcome.WithDuration(duration)
		}
		reporter.Outcome(outcome)
	}
	if recorded.usageSaved {
		if recorded.costSaved {
			reporter.Outcome(progress.Success("Captured agent usage and costs"))
		} else {
			reporter.Outcome(progress.Success("Captured agent usage"))
		}
	}
}

func combinedExitOutcome(taskID string, exitCode int, recorded executionRecord) progress.Outcome {
	if exitCode == 0 {
		switch {
		case !recorded.completionKnown:
			return progress.Warning("Agent exited successfully; completion state unknown").WithDetails(
				progress.Fieldf("Inspect", "orpheus task show workflow %s", taskID),
			)
		case recorded.completed:
			return progress.Success("Agent finished successfully")
		default:
			return progress.Failure("Agent exited successfully without completion").WithDetails(
				progress.Fieldf("Retry with", "orpheus task run %s", taskID),
			)
		}
	}
	switch {
	case !recorded.completionKnown:
		return progress.Failure("Agent exited with error; completion state unknown").WithDetails(
			progress.Fieldf("Inspect", "orpheus task show workflow %s", taskID),
		)
	case recorded.completed:
		return progress.Failure("Agent exited with error after submitting completion").WithDetails(
			progress.Fieldf("Retry with", "orpheus task run %s", taskID),
		)
	default:
		return progress.Failure("Agent exited with error without completion").WithDetails(
			progress.Fieldf("Retry with", "orpheus task run %s", taskID),
		)
	}
}

func observedDuration(startedAt time.Time, exit *agentexec.ProcessExit) (time.Duration, bool) {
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

func reportRecoveryInspection(
	reporter progress.Reporter,
	current work.State,
	inspection phaseexec.AttachedExecutionInspection,
) {
	w := current.ActiveWorkflow()
	attempt := implementationAttemptNumber(w, len(w.Phases)-1)
	switch inspection.Condition {
	case phaseexec.AttachedExecutionRecoverable:
		reporter.Outcome(progress.Warning("Attempt %d interrupted (%s)", attempt, inspection.Reason))
	case phaseexec.AttachedExecutionLive:
		reporter.Outcome(progress.Warning("Attempt %d still active (%s)", attempt, inspection.Reason).WithDetails(
			progress.Fieldf("Next", "wait for it to finish, then inspect `orpheus task show workflow %s`", current.TaskID),
		))
	case phaseexec.AttachedExecutionUnverifiable:
		reporter.Outcome(progress.Warning("Attempt %d process state unverifiable (%s)", attempt, inspection.Reason).WithDetails(
			progress.Fieldf("Next", "inspect `orpheus doctor` and `orpheus task show workflow %s`, verify it stopped, then retry `orpheus task run %s`", current.TaskID, current.TaskID),
		))
	}
}

func priorAttemptContextFields(w *work.Workflow, phaseIndex int, p *work.ImplementationPhase) []progress.Field {
	status := priorAttemptStatus(p)
	if status == "" {
		return nil
	}
	fields := make([]progress.Field, 0, 2)
	if attempt := implementationAttemptNumber(w, phaseIndex); attempt > 0 {
		fields = append(fields, progress.Fieldf("Attempt", "%d", attempt))
	}
	fields = append(fields, progress.Fieldf("Status", "%s", status))
	return fields
}

func priorAttemptStatus(p *work.ImplementationPhase) string {
	switch process := p.Execution.Process.(type) {
	case *work.StartFailedProcess:
		return "previous launch failed"
	case *work.InterruptedProcess:
		return "previously interrupted"
	case *work.ExitedProcess:
		if *process.Code == 0 {
			return "previous attempt exited without completion"
		}
		if p.Completion != nil {
			return "previous attempt exited with error after submitting completion"
		}
		return "previous attempt exited with error"
	default:
		return ""
	}
}

func implementationAttemptNumber(w *work.Workflow, phaseIndex int) int {
	attempt := 0
	for i := 0; i <= phaseIndex; i++ {
		if _, ok := w.Phases[i].(*work.ImplementationPhase); ok {
			attempt++
		}
	}
	return attempt
}

func existingOutputContextFields(w *work.Workflow, phaseIndex int, rev work.Revision) []progress.Field {
	fields := make([]progress.Field, 0, 2)
	if attempt := implementationAttemptNumber(w, phaseIndex); attempt > 1 {
		fields = append(fields, progress.Fieldf("Attempt", "%d", attempt))
	}
	fields = append(fields, progress.Fieldf("Retained output", "%s (%.7s)", formatRevisionNumber(rev.Number), rev.Code.Commit))
	return fields
}

func reportCaptureSuccess(reporter progress.Reporter, saved work.State, obs captureObservation) {
	w := &saved.Workflows[obs.owner.Workflow]
	p := w.Phases[obs.owner.Phase].(*work.ImplementationPhase)
	rev, err := w.Revision(work.OutputRef{Phase: obs.owner.Phase})
	if err != nil {
		return
	}
	label := formatRevisionNumber(rev.Number)
	if _, reused := p.Output.(*work.ReusedOutput); reused {
		reporter.Outcome(progress.Success("No changes; reused %s (%.7s)", label, rev.Code.Commit))
		return
	}
	if obs.result.record.Reused {
		reporter.Outcome(progress.Success("No changes; retained baseline as %s (%.7s)", label, rev.Code.Commit))
		return
	}
	switch obs.result.disposition {
	case captureCommitted:
		reporter.Outcome(progress.Success("Committed %s for review (%.7s)", label, rev.Code.Commit))
	case captureRecovered:
		reporter.Outcome(progress.Success("Recovered %s for review (%.7s)", label, rev.Code.Commit))
	default:
		reporter.Outcome(progress.Success("Retained %s for review (%.7s)", label, rev.Code.Commit))
	}
}

func reportCaptureFailure(reporter progress.Reporter, taskID string, obs captureObservation) {
	retry := progress.Fieldf("Retry with", "orpheus task run %s (without changing its input)", taskID)
	if obs.gitConfirmed {
		commit := obs.result.record.Commit
		switch {
		case obs.result.record.Reused && obs.hasInput:
			reporter.Outcome(progress.Success("Verified unchanged output in Git (%.7s)", commit))
		case obs.result.record.Reused:
			reporter.Outcome(progress.Success("Retained baseline in Git (%.7s)", commit))
		case obs.result.disposition == captureCommitted:
			reporter.Outcome(progress.Success("Committed %.7s in Git", commit))
		case obs.result.disposition == captureRecovered:
			reporter.Outcome(progress.Success("Recovered %.7s in Git", commit))
		default:
			reporter.Outcome(progress.Success("Retained %.7s in Git", commit))
		}
		reporter.Outcome(progress.Warning("Could not save retained output").WithDetails(retry))
		return
	}
	reporter.Outcome(progress.Failure("Could not retain output for review").WithDetails(retry))
}
