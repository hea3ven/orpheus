package doctor_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/doctor"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPiCostRecoveryRequiresAnUnambiguousMatch(t *testing.T) {
	session := &taskstate.AgentSession{ID: "recorded", LogPath: "/sessions/recorded"}
	cost := agent.PiReportedUsageCost(1240)
	stored := taskstate.AgentExecution{
		Harness: "pi", Model: "pi-model", Session: session, Usage: &taskstate.AgentUsage{TotalTokens: 180},
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session_in_execution_window", CandidateCount: 1},
	}
	observed := taskstate.RecordRunUsageOptions{
		Model: "other-model", Usage: &taskstate.AgentUsage{TotalTokens: 200}, UsageCost: &cost, Session: session,
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1},
	}
	ambiguous := taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple_matching_pi_sessions", CandidateCount: 2}
	for _, tc := range []struct {
		name            string
		priorCandidates int
		priorAmbiguity  int
		evidence        taskstate.AgentUsageCapture
		agrees          bool
		outcome, reason string
		supplement      *taskstate.RecordRunUsageOptions
	}{
		{"single candidate confirmed", 1, 0, observed.UsageCapture, true, doctor.OutcomeWouldRecover, "matched_pi_session", &taskstate.RecordRunUsageOptions{UsageCost: &cost}},
		{"single candidate contradicted", 1, 0, observed.UsageCapture, false, doctor.OutcomeUnknown, "pi_session_recovery_conflicts_with_recorded_session", nil},
		{"previously captured match now ambiguous", 1, 0, ambiguous, false, doctor.OutcomeAmbiguous, ambiguous.Reason, &taskstate.RecordRunUsageOptions{SessionAmbiguityCount: 2}},
		{"ambiguity marker survives log pruning", 1, 2, observed.UsageCapture, true, doctor.OutcomeAmbiguous, "prior_pi_session_ambiguity_unresolved", nil},
		{"proximity match still ambiguous", 2, 0, ambiguous, false, doctor.OutcomeAmbiguous, ambiguous.Reason, nil},
		{"only proximity match remains", 2, 0, observed.UsageCapture, true, doctor.OutcomeAmbiguous, "prior_pi_session_ambiguity_unresolved", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execution, observation := stored, observed
			execution.UsageCapture.CandidateCount, execution.SessionAmbiguityCount = tc.priorCandidates, tc.priorAmbiguity
			if tc.priorCandidates > 1 {
				execution.UsageCapture.Reason = "matched_closest_pi_session"
			}
			observation.UsageCapture = tc.evidence
			d := doctor.AssessObservedUsage(execution, observation, tc.agrees)
			assert.Equal(t, tc.outcome, d.Row.Outcome)
			assert.Equal(t, tc.reason, d.Row.Reason)
			assert.Equal(t, "cost_only", d.Row.Gap)
			require.NotNil(t, d.Row.TotalTokens)
			assert.Equal(t, 180, *d.Row.TotalTokens, "a cost-only observation cannot replace recorded tokens")
			assert.Equal(t, tc.supplement, d.Supplement)
			if tc.outcome == doctor.OutcomeAmbiguous {
				assert.Equal(t, 2, d.Row.CandidateCount)
			}
		})
	}
}

func TestPiUsageRecoveryOnlyFillsMissingFacts(t *testing.T) {
	captured := taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1}
	observation := taskstate.RecordRunUsageOptions{
		Session: &taskstate.AgentSession{ID: "observed", LogPath: "/sessions/current"}, Model: "observed-model",
		Usage: &taskstate.AgentUsage{InputTokens: 150, OutputTokens: 30, TotalTokens: 180}, UsageCapture: captured,
	}
	d := doctor.AssessObservedUsage(taskstate.AgentExecution{Harness: "pi"}, observation, true)
	assert.Equal(t, doctor.OutcomeWouldRecover, d.Row.Outcome)
	assert.Equal(t, &observation, d.Supplement, "tokens can be recovered without a reported price")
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
		Model:   "stored-model", Usage: &taskstate.AgentUsage{InputTokens: 1, TotalTokens: 1},
		UsageCost: &storedCost, UsageCapture: execution.UsageCapture,
	}, d.Supplement)
	require.NotNil(t, d.Row.CostMicroUSD)
	assert.Equal(t, int64(1), *d.Row.CostMicroUSD)
}
