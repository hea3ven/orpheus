package branchsync

import (
	"context"
	"errors"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// PendingConflictResolutionOptions configures lifecycle ownership and progress
// reporting for one launched conflict resolver.
type PendingConflictResolutionOptions struct {
	TaskID        string
	StartedAt     time.Time
	Execution     ConflictResolutionExecution
	Reporter      progress.Reporter
	DefaultAdvice progress.Field
}

// ConflictResolutionPersistence records whether a conflict resolver's process
// outcome and Agent Usage were durably persisted.
type ConflictResolutionPersistence struct {
	ProcessSaved bool
	UsageSaved   bool
}

// PendingConflictResolution owns the lifecycle of a launched conflict resolver
// across a phase's operation sequence, from process exit and result persistence
// through post-resolver merge verification.
//
// Its zero value represents no pending resolution and is safe to hold directly
// on a phase service. Retaining, expanding diagnostics, consuming, and emitting
// execution and usage receipts are enforced once per active resolution.
type PendingConflictResolution struct {
	active *activeConflictResolution
}

type activeConflictResolution struct {
	taskID            string
	startedAt         time.Time
	result            agent.ExecutionResult
	canceled          bool
	finishOutput      func(phaseexec.OutputDisposition)
	reporter          progress.Reporter
	defaultAdvice     progress.Field
	processSaveFailed bool
	usageSaveFailed   bool
	usage             phaseexec.UsageReceipt
}

// Retain takes ownership of a launched conflict resolver execution until it is
// completed by execution failure, merge verification, or progression failure.
func (p *PendingConflictResolution) Retain(ctx context.Context, opts PendingConflictResolutionOptions) {
	p.active = &activeConflictResolution{
		taskID:        opts.TaskID,
		startedAt:     opts.StartedAt,
		result:        opts.Execution.Result,
		canceled:      ctx.Err() != nil || errors.Is(opts.Execution.Result.Err, context.Canceled) || errors.Is(opts.Execution.Result.Err, context.DeadlineExceeded),
		finishOutput:  opts.Execution.finishOutput,
		reporter:      progress.OrNop(opts.Reporter),
		defaultAdvice: opts.DefaultAdvice,
	}
}

func (p *PendingConflictResolution) take() *activeConflictResolution {
	if p.active == nil {
		return nil
	}
	active := p.active
	p.active = nil
	return active
}

func (a *activeConflictResolution) finish(disposition phaseexec.OutputDisposition) {
	if a.finishOutput == nil {
		return
	}
	finish := a.finishOutput
	a.finishOutput = nil
	finish(disposition)
}

// ExpandOutput finalizes the active live output display with expanded
// diagnostics strictly once without consuming the pending resolution. Callers
// that emit recovery or rollback progress before completing a failure call this
// first so rolling output tears down before permanent receipts.
func (p *PendingConflictResolution) ExpandOutput() {
	if p.active == nil {
		return
	}
	p.active.finish(phaseexec.OutputExpanded)
}

// RecordPersistence records whether the active resolver process observation and
// Agent Usage were newly saved, classifying confirmed usage receipts only when
// usage persistence succeeded for a started execution.
func (p *PendingConflictResolution) RecordPersistence(persistence ConflictResolutionPersistence) {
	if p.active == nil {
		return
	}
	p.active.processSaveFailed = !persistence.ProcessSaved
	p.active.usageSaveFailed = !persistence.UsageSaved
	p.active.usage = phaseexec.UsageReceipt{}
	if persistence.UsageSaved {
		p.active.usage = phaseexec.ConfirmedUsage(p.active.result.Started, p.active.result.Usage)
	}
}

// CompleteVerified consumes the active pending resolution, clears the live
// output display, and reports a verified resolver exit and any newly recorded
// usage.
func (p *PendingConflictResolution) CompleteVerified() {
	active := p.take()
	if active == nil {
		return
	}
	active.finish(phaseexec.OutputClear)
	active.reporter.Outcome(phaseexec.WithObservedProcessDuration(
		progress.Success("Conflict resolver exited successfully"),
		active.startedAt,
		active.result.Exit,
	))
	active.reportUsage()
}

// CompleteVerificationFailure consumes the active pending resolution, expands
// the live output display, and reports a failed or canceled post-resolver merge
// verification (including unresolved conflicts after a zero exit) and any newly
// recorded usage.
func (p *PendingConflictResolution) CompleteVerificationFailure(
	ctx context.Context,
	unresolvedConflicts bool,
	cause error,
	advice progress.Field,
) {
	active := p.take()
	if active == nil {
		return
	}
	active.reportVerificationFailure(ctx, unresolvedConflicts, cause, advice)
}

// CompleteOnError consumes and finalizes any active pending resolution as an
// unverified merge failure when phase progression returns an error before merge
// verification settles. It is a no-op when err is nil or no resolution is
// pending.
func (p *PendingConflictResolution) CompleteOnError(ctx context.Context, err error) {
	if err == nil {
		return
	}
	active := p.take()
	if active == nil {
		return
	}
	active.reportVerificationFailure(ctx, false, err, active.defaultAdvice)
}

// CompleteExecutionFailure consumes the active pending resolution, expands the
// live output display, and reports an unsuccessful, canceled, unknown, or
// unsaved resolver execution and any newly recorded usage.
func (p *PendingConflictResolution) CompleteExecutionFailure(advice progress.Field) {
	active := p.take()
	if active == nil {
		return
	}
	active.finish(phaseexec.OutputExpanded)
	inspect := progress.Fieldf("Inspect", "orpheus task show workflow %s", active.taskID)
	if !active.result.Started {
		if active.result.Err != nil {
			active.reporter.Outcome(progress.Failure("Conflict resolver failed to start").WithDetails(advice))
		} else {
			active.reporter.Outcome(progress.Warning("Conflict resolver process outcome unknown").WithDetails(inspect))
		}
		return
	}
	if active.result.Exit == nil {
		active.reporter.Outcome(progress.Warning("Conflict resolver process outcome unknown").WithDetails(inspect))
		return
	}
	var outcome progress.Outcome
	switch {
	case active.canceled:
		outcome = progress.Warning("Conflict resolver canceled").WithDetails(advice)
	case active.result.Exit.Code < 0:
		outcome = progress.Failure("Conflict resolver terminated by signal").WithDetails(advice)
	case active.result.Exit.Code > 0:
		outcome = progress.Failure("Conflict resolver exited with code %d", active.result.Exit.Code).WithDetails(advice)
	case active.result.Err != nil:
		outcome = progress.Failure("Conflict resolver execution failed").WithDetails(advice)
	case active.processSaveFailed:
		outcome = progress.Warning("Conflict resolver exited successfully; result not saved").WithDetails(advice)
	case active.usageSaveFailed:
		outcome = progress.Warning("Conflict resolver exited successfully; usage not saved").WithDetails(advice)
	default:
		outcome = progress.Failure("Conflict resolver execution failed").WithDetails(advice)
	}
	active.reporter.Outcome(phaseexec.WithObservedProcessDuration(outcome, active.startedAt, active.result.Exit))
	active.reportUsage()
}

func (a *activeConflictResolution) reportVerificationFailure(
	ctx context.Context,
	unresolvedConflicts bool,
	cause error,
	advice progress.Field,
) {
	a.finish(phaseexec.OutputExpanded)
	var outcome progress.Outcome
	switch {
	case unresolvedConflicts:
		outcome = progress.Failure("Conflict resolver exited with unresolved conflicts")
	case errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil):
		outcome = progress.Warning("Conflict resolver exited successfully; merge verification canceled")
	default:
		outcome = progress.Warning("Conflict resolver exited successfully; merge verification failed")
	}
	a.reporter.Outcome(phaseexec.WithObservedProcessDuration(outcome, a.startedAt, a.result.Exit).WithDetails(advice))
	a.reportUsage()
}

func (a *activeConflictResolution) reportUsage() {
	if outcome, ok := a.usage.Outcome(); ok {
		a.reporter.Outcome(outcome)
	}
}
