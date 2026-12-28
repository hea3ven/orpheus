package phaseexec_test

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestObservedDurationAndProcessDuration(t *testing.T) {
	base := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)

	for _, tc := range []struct {
		name   string
		start  time.Time
		end    time.Time
		want   time.Duration
		wantOK bool
	}{
		{name: "missing start", end: base, wantOK: false},
		{name: "missing end", start: base, wantOK: false},
		{name: "backward clock", start: base, end: base.Add(-time.Second), wantOK: false},
		{name: "zero elapsed", start: base, end: base, want: 0, wantOK: true},
		{name: "positive elapsed", start: base, end: base.Add(7 * time.Second), want: 7 * time.Second, wantOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := phaseexec.ObservedDuration(tc.start, tc.end)
			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.want, got)

			procGot, procOK := phaseexec.ObservedProcessDuration(tc.start, &agentexec.ProcessExit{At: tc.end})
			assert.Equal(t, tc.wantOK, procOK)
			assert.Equal(t, tc.want, procGot)

			outcome := phaseexec.WithObservedProcessDuration(progress.Warning("Stopped"), tc.start, &agentexec.ProcessExit{At: tc.end})
			assert.Equal(t, tc.wantOK, outcome.HasDuration)
			assert.Equal(t, tc.want, outcome.Duration)
		})
	}

	t.Run("nil exit omits duration", func(t *testing.T) {
		got, ok := phaseexec.ObservedProcessDuration(base, nil)
		assert.False(t, ok)
		assert.Zero(t, got)

		outcome := phaseexec.WithObservedProcessDuration(progress.Warning("Unknown"), base, nil)
		assert.False(t, outcome.HasDuration)
		assert.Zero(t, outcome.Duration)
	})
}

func TestConfirmedUsageAndReceiptOutcome(t *testing.T) {
	usage := &taskstate.AgentUsage{TotalTokens: 120}
	cost := &taskstate.AgentUsageCost{AmountMicroUSD: 4500}

	for _, tc := range []struct {
		name       string
		started    bool
		opts       taskstate.RecordRunUsageOptions
		wantOK     bool
		wantFormat string
	}{
		{
			name:    "unstarted execution never confirms usage",
			started: false,
			opts:    taskstate.RecordRunUsageOptions{Usage: usage, UsageCost: cost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured}},
		},
		{
			name:    "missing usage omits receipt",
			started: true,
			opts:    taskstate.RecordRunUsageOptions{UsageCost: cost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured}},
		},
		{
			name:    "unknown status omits receipt even if usage populated",
			started: true,
			opts:    taskstate.RecordRunUsageOptions{Usage: usage, UsageCost: cost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown}},
		},
		{
			name:    "ambiguous status omits receipt even if usage populated",
			started: true,
			opts:    taskstate.RecordRunUsageOptions{Usage: usage, UsageCost: cost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureAmbiguous}},
		},
		{
			name:       "captured usage without cost",
			started:    true,
			opts:       taskstate.RecordRunUsageOptions{Usage: usage, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured}},
			wantOK:     true,
			wantFormat: "Captured agent usage",
		},
		{
			name:       "default status usage without cost",
			started:    true,
			opts:       taskstate.RecordRunUsageOptions{Usage: usage},
			wantOK:     true,
			wantFormat: "Captured agent usage",
		},
		{
			name:       "captured usage with cost",
			started:    true,
			opts:       taskstate.RecordRunUsageOptions{Usage: usage, UsageCost: cost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured}},
			wantOK:     true,
			wantFormat: "Captured agent usage and costs",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := phaseexec.ConfirmedUsage(tc.started, tc.opts)
			outcome, ok := receipt.Outcome()
			assert.Equal(t, tc.wantOK, ok)
			if !tc.wantOK {
				return
			}
			require.Equal(t, progress.OutcomeSuccess, outcome.Kind)
			assert.Equal(t, tc.wantFormat, outcome.Format)
			assert.Empty(t, outcome.Args)
			assert.False(t, outcome.HasDuration)
		})
	}
}
