package phaseexec

import (
	"context"
	"errors"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// PendingConflictResolution tracks one launched conflict resolver from process
// exit through Git merge verification so the owning phase finishes the output
// display once and reports observed execution and usage receipts consistently.
type PendingConflictResolution struct {
	StartedAt         time.Time
	Result            agent.ExecutionResult
	Canceled          bool
	FinishOutput      func(OutputDisposition)
	ProcessSaveFailed bool
	UsageSaveFailed   bool
	UsageSaved        bool
	CostSaved         bool
}

// NewPendingConflictResolution constructs a pending resolver handle from a
// completed agent launch.
func NewPendingConflictResolution(
	ctx context.Context,
	startedAt time.Time,
	exec ConflictResolutionExecution,
) *PendingConflictResolution {
	return &PendingConflictResolution{
		StartedAt:    startedAt,
		Result:       exec.Result,
		Canceled:     ctx.Err() != nil || errors.Is(exec.Result.Err, context.Canceled) || errors.Is(exec.Result.Err, context.DeadlineExceeded),
		FinishOutput: exec.FinishOutput,
	}
}

// Finish closes the live output display strictly once with the chosen
// disposition.
func (p *PendingConflictResolution) Finish(disposition OutputDisposition) {
	if p == nil || p.FinishOutput == nil {
		return
	}
	finish := p.FinishOutput
	p.FinishOutput = nil
	finish(disposition)
}

// RecordUsageSaved marks usage and optional cost confirmation when usage was
// newly persisted for this started execution.
func (p *PendingConflictResolution) RecordUsageSaved(opts taskstate.RecordRunUsageOptions) {
	if p == nil || !p.Result.Started || opts.Usage == nil {
		return
	}
	switch opts.UsageCapture.Status {
	case taskstate.UsageCaptureUnknown, taskstate.UsageCaptureAmbiguous:
		return
	}
	p.UsageSaved = true
	p.CostSaved = opts.UsageCost != nil
}

// ReportVerified reports a verified resolver exit and any newly recorded usage.
func (p *PendingConflictResolution) ReportVerified(reporter progress.Reporter) {
	if p == nil {
		return
	}
	reporter = progress.OrNop(reporter)
	outcome := progress.Success("Conflict resolver exited successfully")
	if d, ok := observedResolverDuration(p.StartedAt, p.Result.Exit); ok {
		outcome = outcome.WithDuration(d)
	}
	reporter.Outcome(outcome)
	p.reportUsage(reporter)
}

// ReportVerificationFailure reports a failed or canceled post-resolver merge
// verification (including unresolved conflicts after a zero exit) and any newly
// recorded usage.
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
	if d, ok := observedResolverDuration(p.StartedAt, p.Result.Exit); ok {
		outcome = outcome.WithDuration(d)
	}
	reporter.Outcome(outcome.WithDetails(advice))
	p.reportUsage(reporter)
}

// ReportExecutionFailure reports an unsuccessful, canceled, unknown, or unsaved
// resolver execution and any newly recorded usage.
func (p *PendingConflictResolution) ReportExecutionFailure(
	reporter progress.Reporter,
	taskID string,
	advice progress.Field,
) {
	if p == nil {
		return
	}
	reporter = progress.OrNop(reporter)
	inspect := progress.Fieldf("Inspect", "orpheus task show workflow %s", taskID)
	withDuration := func(outcome progress.Outcome) progress.Outcome {
		if d, ok := observedResolverDuration(p.StartedAt, p.Result.Exit); ok {
			return outcome.WithDuration(d)
		}
		return outcome
	}
	switch {
	case !p.Result.Started:
		if p.Result.Err != nil {
			reporter.Outcome(progress.Failure("Conflict resolver failed to start").WithDetails(advice))
		} else {
			reporter.Outcome(progress.Warning("Conflict resolver process outcome unknown").WithDetails(inspect))
		}
		return
	case p.Result.Exit == nil:
		reporter.Outcome(progress.Warning("Conflict resolver process outcome unknown").WithDetails(inspect))
		return
	case p.Canceled:
		reporter.Outcome(withDuration(progress.Warning("Conflict resolver canceled")).WithDetails(advice))
	case p.Result.Exit.Code < 0:
		reporter.Outcome(withDuration(progress.Failure("Conflict resolver terminated by signal")).WithDetails(advice))
	case p.Result.Exit.Code > 0:
		reporter.Outcome(withDuration(progress.Failure("Conflict resolver exited with code %d", p.Result.Exit.Code)).WithDetails(advice))
	case p.Result.Err != nil:
		reporter.Outcome(withDuration(progress.Failure("Conflict resolver execution failed")).WithDetails(advice))
	case p.ProcessSaveFailed:
		reporter.Outcome(withDuration(progress.Warning("Conflict resolver exited successfully; result not saved")).WithDetails(advice))
	case p.UsageSaveFailed:
		reporter.Outcome(withDuration(progress.Warning("Conflict resolver exited successfully; usage not saved")).WithDetails(advice))
	default:
		reporter.Outcome(withDuration(progress.Failure("Conflict resolver execution failed")).WithDetails(advice))
	}
	p.reportUsage(reporter)
}

func (p *PendingConflictResolution) reportUsage(reporter progress.Reporter) {
	if !p.UsageSaved {
		return
	}
	if p.CostSaved {
		reporter.Outcome(progress.Success("Captured agent usage and costs"))
		return
	}
	reporter.Outcome(progress.Success("Captured agent usage"))
}

func observedResolverDuration(startedAt time.Time, exit *agentexec.ProcessExit) (time.Duration, bool) {
	if exit == nil || exit.At.IsZero() || startedAt.IsZero() || exit.At.Before(startedAt) {
		return 0, false
	}
	return exit.At.Sub(startedAt), true
}
