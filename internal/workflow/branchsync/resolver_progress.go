package branchsync

import (
	"context"
	"errors"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// PendingConflictResolution tracks one launched conflict resolver from process
// exit through Git merge verification so the owning phase finalizes the live
// output display strictly once and reports observed execution and usage
// receipts consistently.
type PendingConflictResolution struct {
	startedAt         time.Time
	result            agent.ExecutionResult
	canceled          bool
	finishOutput      func(phaseexec.OutputDisposition)
	processSaveFailed bool
	usageSaveFailed   bool
	usage             phaseexec.UsageReceipt
}

// NewPendingConflictResolution constructs a pending resolver handle from a
// completed agent launch.
func NewPendingConflictResolution(
	ctx context.Context,
	startedAt time.Time,
	exec ConflictResolutionExecution,
) *PendingConflictResolution {
	return &PendingConflictResolution{
		startedAt:    startedAt,
		result:       exec.Result,
		canceled:     ctx.Err() != nil || errors.Is(exec.Result.Err, context.Canceled) || errors.Is(exec.Result.Err, context.DeadlineExceeded),
		finishOutput: exec.FinishOutput,
	}
}

func (p *PendingConflictResolution) finish(disposition phaseexec.OutputDisposition) {
	if p == nil || p.finishOutput == nil {
		return
	}
	finish := p.finishOutput
	p.finishOutput = nil
	finish(disposition)
}

// ExpandOutput finalizes the live output display with expanded diagnostics
// strictly once. Callers that emit recovery or rollback progress before
// ReportExecutionFailure or ReportVerificationFailure call this first so
// rolling output tears down before permanent receipts.
func (p *PendingConflictResolution) ExpandOutput() {
	p.finish(phaseexec.OutputExpanded)
}

// RecordPersistence records whether the resolver process observation and usage
// were newly saved, classifying confirmed usage receipts only when usage
// persistence succeeded for a started execution.
func (p *PendingConflictResolution) RecordPersistence(processSaved, usageSaved bool) {
	if p == nil {
		return
	}
	p.processSaveFailed = !processSaved
	p.usageSaveFailed = !usageSaved
	p.usage = phaseexec.UsageReceipt{}
	if usageSaved {
		p.usage = phaseexec.ConfirmedUsage(p.result.Started, p.result.Usage)
	}
}

// ReportVerified clears the live output display and reports a verified
// resolver exit and any newly recorded usage.
func (p *PendingConflictResolution) ReportVerified(reporter progress.Reporter) {
	if p == nil {
		return
	}
	p.finish(phaseexec.OutputClear)
	reporter = progress.OrNop(reporter)
	reporter.Outcome(phaseexec.WithObservedProcessDuration(
		progress.Success("Conflict resolver exited successfully"),
		p.startedAt,
		p.result.Exit,
	))
	p.reportUsage(reporter)
}

// ReportVerificationFailure expands the live output display and reports a
// failed or canceled post-resolver merge verification (including unresolved
// conflicts after a zero exit) and any newly recorded usage.
func (p *PendingConflictResolution) ReportVerificationFailure(
	ctx context.Context,
	reporter progress.Reporter,
	unresolvedConflicts bool,
	cause error,
	advice progress.Field,
) {
	if p == nil {
		return
	}
	p.finish(phaseexec.OutputExpanded)
	reporter = progress.OrNop(reporter)
	var outcome progress.Outcome
	switch {
	case unresolvedConflicts:
		outcome = progress.Failure("Conflict resolver exited with unresolved conflicts")
	case errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil):
		outcome = progress.Warning("Conflict resolver exited successfully; merge verification canceled")
	default:
		outcome = progress.Warning("Conflict resolver exited successfully; merge verification failed")
	}
	reporter.Outcome(phaseexec.WithObservedProcessDuration(outcome, p.startedAt, p.result.Exit).WithDetails(advice))
	p.reportUsage(reporter)
}

// ReportExecutionFailure expands the live output display and reports an
// unsuccessful, canceled, unknown, or unsaved resolver execution and any newly
// recorded usage.
func (p *PendingConflictResolution) ReportExecutionFailure(
	reporter progress.Reporter,
	taskID string,
	advice progress.Field,
) {
	if p == nil {
		return
	}
	p.finish(phaseexec.OutputExpanded)
	reporter = progress.OrNop(reporter)
	inspect := progress.Fieldf("Inspect", "orpheus task show workflow %s", taskID)
	if !p.result.Started {
		if p.result.Err != nil {
			reporter.Outcome(progress.Failure("Conflict resolver failed to start").WithDetails(advice))
		} else {
			reporter.Outcome(progress.Warning("Conflict resolver process outcome unknown").WithDetails(inspect))
		}
		return
	}
	if p.result.Exit == nil {
		reporter.Outcome(progress.Warning("Conflict resolver process outcome unknown").WithDetails(inspect))
		return
	}
	var outcome progress.Outcome
	switch {
	case p.canceled:
		outcome = progress.Warning("Conflict resolver canceled").WithDetails(advice)
	case p.result.Exit.Code < 0:
		outcome = progress.Failure("Conflict resolver terminated by signal").WithDetails(advice)
	case p.result.Exit.Code > 0:
		outcome = progress.Failure("Conflict resolver exited with code %d", p.result.Exit.Code).WithDetails(advice)
	case p.result.Err != nil:
		outcome = progress.Failure("Conflict resolver execution failed").WithDetails(advice)
	case p.processSaveFailed:
		outcome = progress.Warning("Conflict resolver exited successfully; result not saved").WithDetails(advice)
	case p.usageSaveFailed:
		outcome = progress.Warning("Conflict resolver exited successfully; usage not saved").WithDetails(advice)
	default:
		outcome = progress.Failure("Conflict resolver execution failed").WithDetails(advice)
	}
	reporter.Outcome(phaseexec.WithObservedProcessDuration(outcome, p.startedAt, p.result.Exit))
	p.reportUsage(reporter)
}

func (p *PendingConflictResolution) reportUsage(reporter progress.Reporter) {
	if outcome, ok := p.usage.Outcome(); ok {
		reporter.Outcome(outcome)
	}
}
