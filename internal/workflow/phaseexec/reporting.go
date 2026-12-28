package phaseexec

import (
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// ObservedDuration returns the non-negative elapsed time between a known start
// and observed end timestamp. Missing timestamps or backward clocks are treated
// as unknown.
func ObservedDuration(startedAt, finishedAt time.Time) (time.Duration, bool) {
	if startedAt.IsZero() || finishedAt.IsZero() || finishedAt.Before(startedAt) {
		return 0, false
	}
	return finishedAt.Sub(startedAt), true
}

// ObservedProcessDuration returns the elapsed time from launch to an observed
// child exit, or ok=false when the exit or timestamps cannot establish a
// non-negative duration.
func ObservedProcessDuration(startedAt time.Time, exit *agentexec.ProcessExit) (time.Duration, bool) {
	if exit == nil {
		return 0, false
	}
	return ObservedDuration(startedAt, exit.At)
}

// WithObservedProcessDuration attaches the observed elapsed execution time to
// outcome when launch and observed exit timestamps establish a non-negative
// duration.
func WithObservedProcessDuration(outcome progress.Outcome, startedAt time.Time, exit *agentexec.ProcessExit) progress.Outcome {
	if d, ok := ObservedProcessDuration(startedAt, exit); ok {
		return outcome.WithDuration(d)
	}
	return outcome
}

// UsageReceipt records whether newly persisted usage and optional cost facts
// are eligible for an operator-facing confirmation receipt.
type UsageReceipt struct {
	Saved     bool
	CostSaved bool
}

// ConfirmedUsage classifies a newly persisted usage record for confirmation
// reporting. Unstarted executions, missing usage, and unknown or ambiguous
// captures never produce a confirmation receipt.
func ConfirmedUsage(started bool, opts taskstate.RecordRunUsageOptions) UsageReceipt {
	if !started || opts.Usage == nil {
		return UsageReceipt{}
	}
	switch opts.UsageCapture.Status {
	case taskstate.UsageCaptureUnknown, taskstate.UsageCaptureAmbiguous:
		return UsageReceipt{}
	}
	return UsageReceipt{
		Saved:     true,
		CostSaved: opts.UsageCost != nil,
	}
}

// Outcome returns the standard usage confirmation receipt when usage was newly
// recorded, without displaying amounts or manufacturing success from ambiguous
// or unsaved captures.
func (r UsageReceipt) Outcome() (progress.Outcome, bool) {
	if !r.Saved {
		return progress.Outcome{}, false
	}
	if r.CostSaved {
		return progress.Success("Captured agent usage and costs"), true
	}
	return progress.Success("Captured agent usage"), true
}
