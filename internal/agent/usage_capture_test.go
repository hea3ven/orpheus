package agent_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
)

func TestNeedsUsageRecoveryChecksHarnessAndCompleteness(t *testing.T) {
	completeSession := &taskstate.AgentSession{ID: "sess-1", LogPath: "/fixture/sess-1.jsonl"}
	completeUsage := &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120}
	completeCost := &taskstate.AgentUsageCost{Kind: agent.UsageCostKindEstimatedAPIEquivalent, Currency: "USD", AmountMicroUSD: 100}
	completeCapture := taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_codex_session"}

	assert.True(t, agent.SupportedUsageHarness("codex"))
	assert.True(t, agent.SupportedUsageHarness("pi"))
	assert.True(t, agent.SupportedUsageHarness("antigravity"))
	assert.False(t, agent.SupportedUsageHarness("raw"))

	tests := []struct {
		name string
		exec taskstate.AgentExecution
		want bool
	}{
		{
			name: "unsupported harness",
			exec: taskstate.AgentExecution{Harness: "raw"},
			want: false,
		},
		{
			name: "complete codex execution",
			exec: taskstate.AgentExecution{
				Harness: "codex", Session: completeSession, Usage: completeUsage,
				UsageCost: completeCost, UsageCapture: completeCapture, Timing: &work.ExecutionTiming{},
			},
			want: false,
		},
		{
			name: "missing usage",
			exec: taskstate.AgentExecution{Harness: "codex", Session: completeSession},
			want: true,
		},
		{
			name: "missing cost",
			exec: taskstate.AgentExecution{
				Harness: "pi", Session: completeSession, Usage: completeUsage, UsageCapture: completeCapture,
			},
			want: true,
		},
		{
			name: "empty session",
			exec: taskstate.AgentExecution{
				Harness: "codex", Session: &taskstate.AgentSession{}, Timing: &work.ExecutionTiming{},
				Usage: completeUsage, UsageCost: completeCost, UsageCapture: completeCapture,
			},
			want: true,
		},
		{
			name: "codex measured zero without cost is complete",
			exec: taskstate.AgentExecution{
				Harness: "codex", Session: completeSession,
				Usage: &taskstate.AgentUsage{}, UsageCapture: completeCapture, Timing: &work.ExecutionTiming{},
			},
			want: false,
		},
		{
			name: "antigravity missing session needs recovery",
			exec: taskstate.AgentExecution{Harness: "antigravity"},
			want: true,
		},
		{
			name: "antigravity partial session needs recovery",
			exec: taskstate.AgentExecution{
				Harness: "antigravity",
				Session: &taskstate.AgentSession{ID: "conv-1"},
			},
			want: true,
		},
		{
			name: "antigravity session without usage needs recovery",
			exec: taskstate.AgentExecution{
				Harness: "antigravity",
				Session: completeSession,
			},
			want: true,
		},
		{
			name: "antigravity complete execution",
			exec: taskstate.AgentExecution{
				Harness: "antigravity", Session: completeSession, Usage: completeUsage, Timing: &work.ExecutionTiming{},
				UsageCost: completeCost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_antigravity_session"},
			},
			want: false,
		},
		{
			name: "antigravity billable usage without cost needs recovery",
			exec: taskstate.AgentExecution{
				Harness: "antigravity", Session: completeSession, Usage: completeUsage, Timing: &work.ExecutionTiming{},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_antigravity_session"},
			},
			want: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, agent.NeedsUsageRecovery(tc.exec))
		})
	}
}
