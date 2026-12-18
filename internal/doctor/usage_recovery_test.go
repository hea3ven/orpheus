package doctor_test

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/doctor"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAssessObservedUsageHandlesSessionAgreementAmbiguityAndCostFallback(t *testing.T) {
	session := &taskstate.AgentSession{ID: "recorded", LogPath: "/sessions/recorded"}
	piCost := agent.PiReportedUsageCost(1240)
	storedPi := taskstate.AgentExecution{
		Timing:  &work.ExecutionTiming{WorkingMillis: 2000},
		Harness: "pi", Model: "pi-model", Session: session, Usage: &taskstate.AgentUsage{TotalTokens: 180},
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1},
	}
	observedPi := taskstate.RecordRunUsageOptions{
		Timing: &work.ExecutionTiming{WorkingMillis: 5000},
		Model:  "other-model", Usage: &taskstate.AgentUsage{TotalTokens: 200}, UsageCost: &piCost, Session: session,
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1},
	}

	t.Run("recovers missing Pi cost without overwriting stored tokens or session", func(t *testing.T) {
		d := doctor.AssessObservedUsage(storedPi, observedPi, true)
		assert.Equal(t, doctor.OutcomeWouldRecover, d.Row.Outcome)
		assert.Equal(t, "cost_only", d.Row.Gap)
		require.NotNil(t, d.Row.TotalTokens)
		assert.Equal(t, 180, *d.Row.TotalTokens)
		assert.Equal(t, &taskstate.RecordRunUsageOptions{UsageCost: &piCost}, d.Supplement)
	})

	t.Run("rejects conflicting session on Pi recovery", func(t *testing.T) {
		d := doctor.AssessObservedUsage(storedPi, observedPi, false)
		assert.Equal(t, doctor.OutcomeUnknown, d.Row.Outcome)
		assert.Equal(t, "session_recovery_conflicts_with_recorded_session", d.Row.Reason)
		assert.Nil(t, d.Supplement)
	})

	t.Run("timing alone still requires session agreement", func(t *testing.T) {
		stored := storedPi
		stored.Timing, stored.UsageCost = nil, &piCost
		probe := taskstate.RecordRunUsageOptions{
			Session: session, Timing: &work.ExecutionTiming{WorkingMillis: 1000, ToolMillis: 100},
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "pi_session_token_usage_incomplete"},
		}
		conflict := doctor.AssessObservedUsage(stored, probe, false)
		assert.Equal(t, "session_recovery_conflicts_with_recorded_session", conflict.Row.Reason)
		assert.Nil(t, conflict.Supplement)
		matched := doctor.AssessObservedUsage(stored, probe, true)
		assert.Equal(t, &taskstate.RecordRunUsageOptions{Timing: probe.Timing}, matched.Supplement)
	})

	t.Run("reports ambiguity without mutating state", func(t *testing.T) {
		amb := observedPi
		amb.UsageCapture = taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple_matching_pi_sessions", CandidateCount: 2}
		d := doctor.AssessObservedUsage(storedPi, amb, false)
		assert.Equal(t, doctor.OutcomeAmbiguous, d.Row.Outcome)
		assert.Equal(t, 2, d.Row.CandidateCount)
		assert.Nil(t, d.Supplement)
	})

	t.Run("falls back to stored Codex aggregate estimate when session log is absent", func(t *testing.T) {
		storedCodex := taskstate.AgentExecution{
			Harness: "codex", Model: "gpt-6-astra",
			StartedAt:    time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			Session:      session,
			Usage:        &taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1000, OutputTokens: 100, TotalTokens: 2100},
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_codex_session", CandidateCount: 1},
		}
		missingLog := taskstate.RecordRunUsageOptions{
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "read_codex_session_failed"},
		}
		d := doctor.AssessObservedUsage(storedCodex, missingLog, false)
		assert.Equal(t, doctor.OutcomeWouldRecover, d.Row.Outcome)
		assert.Equal(t, "cost_and_timing", d.Row.Gap)
		require.NotNil(t, d.Supplement)
		assert.Nil(t, d.Supplement.Timing)
		require.NotNil(t, d.Supplement.UsageCost)
		assert.Equal(t, int64(18_500), d.Supplement.UsageCost.AmountMicroUSD)
	})

	t.Run("recovers missing Antigravity usage, observed model, and cost, refuses conflicts, and falls back when log is absent", func(t *testing.T) {
		agyCost := &taskstate.AgentUsageCost{
			Kind:           agent.UsageCostKindEstimatedAPIEquivalent,
			Currency:       "USD",
			AmountMicroUSD: 49_500,
			Pricing:        &taskstate.AgentUsagePricing{Provider: "google", Model: "gemini-4-neon", ServiceTier: "standard"},
		}
		matched := taskstate.RecordRunUsageOptions{
			Session:   &taskstate.AgentSession{ID: "conv-1", LogPath: "/fixture/brain/conv-1/.system_generated/logs/transcript.jsonl"},
			Model:     "gemini-4-neon-high",
			Usage:     &taskstate.AgentUsage{InputTokens: 12_000, CachedInputTokens: 10_000, OutputTokens: 800, TotalTokens: 22_800},
			UsageCost: agyCost,
			UsageCapture: taskstate.AgentUsageCapture{
				Status:         taskstate.UsageCaptureCaptured,
				Reason:         "matched_antigravity_session",
				CandidateCount: 1,
			},
		}

		missing := taskstate.AgentExecution{Harness: "antigravity", Model: "gemini-4-neon"}
		d := doctor.AssessObservedUsage(missing, matched, true)
		assert.Equal(t, doctor.OutcomeWouldRecover, d.Row.Outcome)
		assert.Equal(t, "usage_missing", d.Row.Gap)
		assert.Equal(t, "conv-1", d.Row.SessionID)
		assert.Equal(t, "gemini-4-neon-high", d.Row.Model)
		assert.Equal(t, matched.Session.LogPath, d.Row.LogPath)
		require.NotNil(t, d.Row.TotalTokens)
		assert.Equal(t, 22_800, *d.Row.TotalTokens)
		require.NotNil(t, d.Row.CostMicroUSD)
		assert.Equal(t, int64(49_500), *d.Row.CostMicroUSD)
		require.NotNil(t, d.Supplement)
		assert.Equal(t, matched.Session, d.Supplement.Session)
		assert.Equal(t, "gemini-4-neon-high", d.Supplement.Model)
		assert.Equal(t, matched.Usage, d.Supplement.Usage)
		assert.Equal(t, agyCost, d.Supplement.UsageCost)
		assert.Equal(t, matched.UsageCapture, d.Supplement.UsageCapture)

		conflicting := taskstate.AgentExecution{
			Harness: "antigravity",
			Session: &taskstate.AgentSession{ID: "different-conv"},
		}
		d = doctor.AssessObservedUsage(conflicting, matched, false)
		assert.Equal(t, doctor.OutcomeUnknown, d.Row.Outcome)
		assert.Equal(t, "session_recovery_conflicts_with_recorded_session", d.Row.Reason)
		assert.Nil(t, d.Supplement)

		storedAntigravity := taskstate.AgentExecution{
			Harness:       "antigravity",
			Model:         "gemini-4-carbon",
			ObservedModel: "gemini-4-carbon-high",
			StartedAt:     time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			Session:       matched.Session,
			Usage:         &taskstate.AgentUsage{InputTokens: 20_000, CachedInputTokens: 300_000, OutputTokens: 2_000, TotalTokens: 322_000},
			UsageCapture:  matched.UsageCapture,
		}
		missingLog := taskstate.RecordRunUsageOptions{
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "read_antigravity_session_failed"},
		}
		d = doctor.AssessObservedUsage(storedAntigravity, missingLog, false)
		assert.Equal(t, doctor.OutcomeWouldRecover, d.Row.Outcome)
		assert.Equal(t, "cost_and_timing", d.Row.Gap)
		assert.Equal(t, "gemini-4-carbon-high", d.Row.Model)
		require.NotNil(t, d.Supplement)
		require.NotNil(t, d.Supplement.UsageCost)
		assert.Equal(t, int64(180_000), d.Supplement.UsageCost.AmountMicroUSD)

		// An intact transcript with an unpriced turn followed by a priced turn
		// yields a priced final ObservedModel with nil UsageCost; doctor must
		// preserve Unknown Cost instead of inventing an aggregate estimate.
		unpricedThenPricedStored := taskstate.AgentExecution{
			Harness:       "antigravity",
			Model:         "gemini-4-neon",
			ObservedModel: "gemini-4-neon-high",
			StartedAt:     time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			Session:       matched.Session,
			Usage:         &taskstate.AgentUsage{InputTokens: 6_000, CachedInputTokens: 4_000, OutputTokens: 400, TotalTokens: 10_400},
			UsageCapture:  matched.UsageCapture,
		}
		unpricedObserved := taskstate.RecordRunUsageOptions{
			Session:                matched.Session,
			Model:                  "gemini-4-neon-high",
			Usage:                  unpricedThenPricedStored.Usage,
			UsageCostUnknownReason: agent.UsageCostUnknownPricingMetadataMissing,
			UsageCapture:           matched.UsageCapture,
		}
		d = doctor.AssessObservedUsage(unpricedThenPricedStored, unpricedObserved, true)
		assert.Equal(t, doctor.OutcomeUnknown, d.Row.Outcome)
		assert.Equal(t, "cost_and_timing", d.Row.Gap)
		assert.Equal(t, agent.UsageCostUnknownPricingMetadataMissing, d.Row.Reason)
		require.NotNil(t, d.Row.TotalTokens)
		assert.Equal(t, 10_400, *d.Row.TotalTokens)
		assert.Nil(t, d.Row.CostMicroUSD)
		assert.Nil(t, d.Supplement)

		unpricedObserved.UsageCostUnknownReason = ""
		d = doctor.AssessObservedUsage(unpricedThenPricedStored, unpricedObserved, true)
		assert.Equal(t, doctor.OutcomeUnknown, d.Row.Outcome)
		assert.Equal(t, "matching_session_has_no_cost", d.Row.Reason)
		assert.Nil(t, d.Supplement)
	})
}

func TestAssessObservedUsageOnlyFillsMissingFields(t *testing.T) {
	captured := taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1}
	observation := taskstate.RecordRunUsageOptions{
		Session: &taskstate.AgentSession{ID: "observed", LogPath: "/sessions/current"}, Model: "observed-model",
		Usage: &taskstate.AgentUsage{InputTokens: 150, OutputTokens: 30, TotalTokens: 180}, UsageCapture: captured,
	}
	d := doctor.AssessObservedUsage(taskstate.AgentExecution{Harness: "pi"}, observation, true)
	assert.Equal(t, doctor.OutcomeWouldRecover, d.Row.Outcome)
	assert.Equal(t, &observation, d.Supplement)
	require.NotNil(t, d.Row.TotalTokens)
	assert.Equal(t, 180, *d.Row.TotalTokens)
	assert.Nil(t, d.Row.CostMicroUSD)

	storedCost, observedCost := agent.PiReportedUsageCost(1), agent.PiReportedUsageCost(1240)
	execution := taskstate.AgentExecution{
		Harness: "pi", Session: &taskstate.AgentSession{LogPath: "/sessions/recorded-alias"}, ObservedModel: "stored-model",
		Usage: &taskstate.AgentUsage{InputTokens: 1, TotalTokens: 1}, UsageCost: &storedCost,
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "original-capture"},
	}
	observation.UsageCost = &observedCost
	d = doctor.AssessObservedUsage(execution, observation, true)
	assert.Equal(t, doctor.OutcomeWouldRecover, d.Row.Outcome)
	assert.Equal(t, &taskstate.RecordRunUsageOptions{
		Session: &taskstate.AgentSession{ID: "observed", LogPath: "/sessions/recorded-alias"},
	}, d.Supplement)
	require.NotNil(t, d.Row.CostMicroUSD)
	assert.Equal(t, int64(1), *d.Row.CostMicroUSD)
}
