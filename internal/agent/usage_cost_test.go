package agent_test

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEstimateExecutionUsageCostSelectsEffectiveDatedRatesInUTC(t *testing.T) {
	// Short input (< 1,024) tests pure standard input/output rates cleanly across date boundaries.
	shortUsage := taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}
	tests := []struct {
		name          string
		model         string
		startedAt     time.Time
		amount        int64
		effectiveDate string
		inputRate     string
		cachedRate    string
		outputRate    string
	}{
		{
			name: "Terra launch rate (UTC+1 still before UTC midnight)", model: "gpt-5.6-terra",
			startedAt: time.Date(2026, 7, 30, 0, 30, 0, 0, time.FixedZone("UTC+1", 3600)),
			amount:    1_000, effectiveDate: "2026-07-09", inputRate: "2.5", cachedRate: "0.25", outputRate: "15",
		},
		{
			name: "Terra reduced rate", model: "gpt-5.6-terra",
			startedAt: time.Date(2026, 7, 30, 0, 0, 0, 0, time.UTC),
			amount:    800, effectiveDate: "2026-07-30", inputRate: "2", cachedRate: "0.2", outputRate: "12",
		},
		{
			name: "Luna launch rate", model: "gpt-5.6-luna",
			startedAt: time.Date(2026, 7, 29, 23, 59, 59, 0, time.UTC),
			amount:    400, effectiveDate: "2026-07-09", inputRate: "1", cachedRate: "0.1", outputRate: "6",
		},
		{
			name: "Luna reduced rate", model: "gpt-5.6-luna",
			startedAt: time.Date(2026, 7, 30, 0, 0, 0, 0, time.UTC),
			amount:    80, effectiveDate: "2026-07-30", inputRate: "0.2", cachedRate: "0.02", outputRate: "1.2",
		},
		{
			name: "Sol launch rate", model: "gpt-5.6-sol",
			startedAt: time.Date(2026, 8, 20, 23, 59, 59, 0, time.UTC),
			amount:    2_000, effectiveDate: "2026-07-09", inputRate: "5", cachedRate: "0.5", outputRate: "30",
		},
		{
			name: "Sol promo rate", model: "gpt-5.6-sol",
			startedAt: time.Date(2026, 12, 1, 0, 30, 0, 0, time.FixedZone("UTC+1", 3600)),
			amount:    1_400, effectiveDate: "2026-08-21", inputRate: "4", cachedRate: "0.4", outputRate: "20",
		},
		{
			name: "Sol returns to standard rate", model: "gpt-5.6-sol",
			startedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			amount:    2_000, effectiveDate: "2026-12-01", inputRate: "5", cachedRate: "0.5", outputRate: "30",
		},
		{
			name: "GPT-6 Astra launch rate", model: "gpt-6-astra",
			startedAt: time.Date(2026, 9, 3, 0, 0, 0, 0, time.UTC),
			amount:    3_500, effectiveDate: "2026-09-03", inputRate: "10", cachedRate: "1", outputRate: "50",
		},
		{
			name: "GPT-6.1 Sol launch rate", model: "gpt-6.1-sol",
			startedAt: time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC),
			amount:    700, effectiveDate: "2026-09-29", inputRate: "2", cachedRate: "0.1", outputRate: "10",
		},
		{
			name: "GPT-6.2 Astra launch rate", model: "gpt-6.2-astra",
			startedAt: time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC),
			amount:    2_800, effectiveDate: "2026-11-17", inputRate: "8", cachedRate: "0.4", outputRate: "40",
		},
		{
			name: "GPT-6.2 Sol launch rate", model: "gpt-6.2-sol",
			startedAt: time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC),
			amount:    700, effectiveDate: "2026-11-17", inputRate: "2", cachedRate: "0.1", outputRate: "10",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cost, reason := agent.EstimateExecutionUsageCost(taskstate.AgentExecution{
				Harness:   "codex",
				Model:     tc.model,
				StartedAt: tc.startedAt,
				Usage:     &shortUsage,
			})
			require.Empty(t, reason)
			require.NotNil(t, cost)
			require.NotNil(t, cost.Pricing)
			assert.Equal(t, agent.UsageCostKindEstimatedAPIEquivalent, cost.Kind)
			assert.Equal(t, tc.amount, cost.AmountMicroUSD)
			assert.Equal(t, tc.model, cost.Pricing.Model)
			assert.Equal(t, tc.effectiveDate, cost.Pricing.EffectiveDate)
			assert.Equal(t, tc.inputRate, cost.Pricing.InputUSDPerMillionTokens)
			assert.Equal(t, tc.cachedRate, cost.Pricing.CachedUSDPerMillionTokens)
			assert.Equal(t, tc.outputRate, cost.Pricing.OutputUSDPerMillionTokens)
		})
	}
}

func TestEstimateExecutionUsageCostHandlesFlatModelsCacheWriteAndUnknowns(t *testing.T) {
	t.Run("flat GPT-5 model ignores provider prefix and thinking suffix", func(t *testing.T) {
		cost, reason := agent.EstimateExecutionUsageCost(taskstate.AgentExecution{
			Harness: "codex",
			Model:   "openai-codex/gpt-5:medium",
			Usage:   &taskstate.AgentUsage{InputTokens: 123, CachedInputTokens: 45, OutputTokens: 67, ReasoningOutputTokens: 8, TotalTokens: 190},
		})
		require.Empty(t, reason)
		require.NotNil(t, cost)
		assert.Equal(t, int64(773), cost.AmountMicroUSD)
		assert.Equal(t, "gpt-5", cost.Pricing.Model)
	})

	t.Run("GPT-6 Astra above 1024 applies 30m cache-write 1.25x to non-read input", func(t *testing.T) {
		cost, reason := agent.EstimateExecutionUsageCost(taskstate.AgentExecution{
			Harness:   "codex",
			Model:     "gpt-6-astra",
			StartedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
			Usage:     &taskstate.AgentUsage{InputTokens: 2_000, CachedInputTokens: 1_000, OutputTokens: 100, TotalTokens: 2_100},
		})
		require.Empty(t, reason)
		require.NotNil(t, cost)
		// 1k non-read @ $12.50 (12_500) + 1k read @ $1 (1_000) + 100 out @ $50 (5_000) = 18_500
		assert.Equal(t, int64(18_500), cost.AmountMicroUSD)
	})

	t.Run("aggregate fallback above 272k input uses standard context rates", func(t *testing.T) {
		cost, reason := agent.EstimateExecutionUsageCost(taskstate.AgentExecution{
			Harness:   "codex",
			Model:     "gpt-5.5",
			StartedAt: time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
			Usage:     &taskstate.AgentUsage{InputTokens: 400_000, CachedInputTokens: 300_000, OutputTokens: 10_000, TotalTokens: 410_000},
		})
		require.Empty(t, reason)
		require.NotNil(t, cost)
		// Standard <=272k rates for gpt-5.5 ($5 in / $0.50 cached / $30 out):
		// 100k * 5 + 300k * 0.50 + 10k * 30 = 500_000 + 150_000 + 300_000 = 950_000 micro-USD.
		assert.Equal(t, int64(950_000), cost.AmountMicroUSD)
		assert.Contains(t, cost.Notes, "standard context rates")
		assert.NotContains(t, cost.Notes, "Long-context turn rates")
	})

	t.Run("Pi executions never fall back to API-equivalent pricing", func(t *testing.T) {
		cost, reason := agent.EstimateExecutionUsageCost(taskstate.AgentExecution{
			Harness:   "pi",
			Model:     "openai-codex/gpt-6.2-sol",
			StartedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			Usage:     &taskstate.AgentUsage{InputTokens: 1_000, OutputTokens: 100, TotalTokens: 1_100},
		})
		assert.Nil(t, cost)
		assert.Equal(t, agent.UsageCostUnknownPiReportedCostMissing, reason)
	})

	t.Run("undated, pre-release, unknown model, and total-only usage stay unknown", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			exec   taskstate.AgentExecution
			reason string
		}{
			{
				name:   "undated effective model",
				exec:   taskstate.AgentExecution{Harness: "codex", Model: "gpt-6-astra", Usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}},
				reason: agent.UsageCostUnknownPricingMetadataMissing,
			},
			{
				name:   "pre-release effective model",
				exec:   taskstate.AgentExecution{Harness: "codex", Model: "gpt-6.2-astra", StartedAt: time.Date(2026, 11, 16, 23, 59, 59, 0, time.UTC), Usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}},
				reason: agent.UsageCostUnknownPricingMetadataMissing,
			},
			{
				name:   "unknown model",
				exec:   taskstate.AgentExecution{Harness: "codex", Model: "vendor/unknown-model", StartedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}},
				reason: agent.UsageCostUnknownPricingMetadataMissing,
			},
			{
				name:   "total-only usage",
				exec:   taskstate.AgentExecution{Harness: "codex", Model: "gpt-5", Usage: &taskstate.AgentUsage{TotalTokens: 100}},
				reason: agent.UsageCostUnknownBillableUsageMissing,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cost, reason := agent.EstimateExecutionUsageCost(tc.exec)
				assert.Nil(t, cost)
				assert.Equal(t, tc.reason, reason)
			})
		}
	})
}

func TestUsageCostFromStoredValidatesRecordedSnapshots(t *testing.T) {
	piZero := agent.PiReportedUsageCost(0)
	got, ok := agent.UsageCostFromStored(piZero)
	require.True(t, ok)
	assert.Equal(t, agent.UsageCostKindPiReportedEstimated, got.Kind)
	assert.Equal(t, int64(0), got.AmountMicroUSD)

	_, ok = agent.UsageCostFromStored(taskstate.AgentUsageCost{AmountMicroUSD: -1, Kind: agent.UsageCostKindEstimatedAPIEquivalent})
	assert.False(t, ok)

	_, ok = agent.UsageCostFromStored(taskstate.AgentUsageCost{})
	assert.False(t, ok)

	storedAPI := taskstate.AgentUsageCost{
		Kind:           agent.UsageCostKindEstimatedAPIEquivalent,
		Currency:       "USD",
		AmountMicroUSD: 1234,
		Source:         "OpenAI API pricing",
		Pricing: &taskstate.AgentUsagePricing{
			Provider:      "openai",
			Model:         "gpt-5.6-sol",
			ServiceTier:   "standard",
			EffectiveDate: "2026-06-11",
		},
	}
	gotAPI, ok := agent.UsageCostFromStored(storedAPI)
	require.True(t, ok)
	require.NotNil(t, gotAPI.Pricing)
	assert.Equal(t, "gpt-5.6-sol", gotAPI.Pricing.Model)
	assert.Equal(t, "2026-06-11", gotAPI.Pricing.EffectiveDate)

	assert.Equal(t, "$1.305000", agent.FormatUsageCostUSD(1_305_000))
	assert.Equal(t, "$0.000000", agent.FormatUsageCostUSD(0))
}
