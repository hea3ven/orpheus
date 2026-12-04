package agent_test

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
)

func TestEstimateUsageCostUsesKnownModelPricing(t *testing.T) {
	cost, ok := agent.EstimateUsageCost("openai-codex/gpt-5:medium", taskstate.AgentUsage{
		InputTokens:           123,
		CachedInputTokens:     45,
		OutputTokens:          67,
		ReasoningOutputTokens: 8,
		TotalTokens:           190,
	})
	if !ok {
		t.Fatal("estimate cost ok = false, want true")
	}
	if cost.Kind != agent.UsageCostKindEstimatedAPIEquivalent {
		t.Fatalf("cost kind = %q, want estimated API-equivalent", cost.Kind)
	}
	if cost.Currency != "USD" {
		t.Fatalf("currency = %q, want USD", cost.Currency)
	}
	if cost.AmountMicroUSD != 773 {
		t.Fatalf("amount_micro_usd = %d, want 773", cost.AmountMicroUSD)
	}
	if cost.Pricing.Model != "gpt-5" ||
		cost.Pricing.InputUSDPerMillionTokens != "1.25" ||
		cost.Pricing.CachedUSDPerMillionTokens != "0.125" ||
		cost.Pricing.OutputUSDPerMillionTokens != "10" {
		t.Fatalf("pricing metadata = %#v, want GPT-5 rates", cost.Pricing)
	}
	if cost.Pricing.Source == "" || cost.Pricing.SourceURL == "" {
		t.Fatalf("pricing source metadata = %#v, want source context", cost.Pricing)
	}
}

func TestEstimateUsageCostAtSelectsEffectiveDatedPricingInUTC(t *testing.T) {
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
			name: "Terra launch rate", model: "gpt-5.6-terra",
			startedAt: time.Date(2026, 7, 30, 0, 30, 0, 0, time.FixedZone("UTC+1", 3600)),
			amount:    17_750_000, effectiveDate: "2026-07-09", inputRate: "2.5", cachedRate: "0.25", outputRate: "15",
		},
		{
			name: "Terra reduced rate", model: "gpt-5.6-terra",
			startedAt: time.Date(2026, 7, 30, 0, 0, 0, 0, time.UTC),
			amount:    14_200_000, effectiveDate: "2026-07-30", inputRate: "2", cachedRate: "0.2", outputRate: "12",
		},
		{
			name: "Luna launch rate", model: "gpt-5.6-luna",
			startedAt: time.Date(2026, 7, 29, 23, 59, 59, 0, time.UTC),
			amount:    7_100_000, effectiveDate: "2026-07-09", inputRate: "1", cachedRate: "0.1", outputRate: "6",
		},
		{
			name: "Luna reduced rate", model: "gpt-5.6-luna",
			startedAt: time.Date(2026, 7, 30, 0, 0, 0, 0, time.UTC),
			amount:    1_420_000, effectiveDate: "2026-07-30", inputRate: "0.2", cachedRate: "0.02", outputRate: "1.2",
		},
	}

	usage := taskstate.AgentUsage{InputTokens: 2_000_000, CachedInputTokens: 1_000_000, OutputTokens: 1_000_000}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cost, ok := agent.EstimateUsageCostAt(test.model, usage, test.startedAt)
			if !ok {
				t.Fatal("estimate cost ok = false, want true")
			}
			if cost.AmountMicroUSD != test.amount ||
				cost.Pricing.EffectiveDate != test.effectiveDate ||
				cost.Pricing.InputUSDPerMillionTokens != test.inputRate ||
				cost.Pricing.CachedUSDPerMillionTokens != test.cachedRate ||
				cost.Pricing.OutputUSDPerMillionTokens != test.outputRate {
				t.Fatalf("cost = %#v, want selected effective price", cost)
			}
			if cost.Pricing.Source == "" || cost.Pricing.SourceURL == "" || cost.Pricing.SourceAccessed == "" {
				t.Fatalf("pricing provenance = %#v, want source provenance", cost.Pricing)
			}
		})
	}
}

func TestEstimateUsageCostAtLeavesEffectiveDatedHistoryWithoutAPriceUnknown(t *testing.T) {
	usage := taskstate.AgentUsage{InputTokens: 1}
	for _, startedAt := range []time.Time{
		time.Time{},
		time.Date(2026, 7, 8, 23, 59, 59, 0, time.UTC),
	} {
		if _, ok := agent.EstimateUsageCostAt("gpt-5.6-terra", usage, startedAt); ok {
			t.Fatalf("estimate at %s ok = true, want unknown", startedAt)
		}
	}
}

func TestEstimateCodexUsageCostPersistsEffectivePricingSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name, model                      string
		started                          time.Time
		amount                           int64
		input, cached, output, effective string
	}{
		{"static", "gpt-5", time.Time{}, 1_250_000, "1.25", "0.125", "10", ""},
		{"effective dated", "gpt-5.6-luna", time.Date(2026, 7, 30, 0, 0, 0, 0, time.UTC), 200_000, "0.2", "0.02", "1.2", "2026-07-30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored, ok := agent.EstimateCodexUsageCostAt(tc.model, taskstate.AgentUsage{InputTokens: 1_000_000}, tc.started)
			if !ok || stored.Pricing == nil {
				t.Fatalf("cost = %#v, ok = %t, want pricing snapshot", stored, ok)
			}
			pricing := stored.Pricing
			if stored.AmountMicroUSD != tc.amount || pricing.Provider != "openai" || pricing.Model != tc.model ||
				pricing.ServiceTier != "standard" || pricing.InputUSDPerMillionTokens != tc.input ||
				pricing.CachedUSDPerMillionTokens != tc.cached || pricing.OutputUSDPerMillionTokens != tc.output ||
				pricing.EffectiveDate != tc.effective || pricing.ReasoningOutputTreatment == "" ||
				pricing.Source == "" || pricing.SourceURL == "" {
				t.Fatalf("cost = %#v, pricing = %#v, want complete selected pricing metadata", stored, pricing)
			}
			if tc.effective == "" && pricing.SourcePublished == "" {
				t.Fatal("static price must retain published source date")
			}
			if tc.effective != "" && pricing.SourceAccessed == "" {
				t.Fatal("effective price must retain source access date")
			}
		})
	}
}

func TestStoredAstraUsagePricingRequiresVerifiedModelAndBillableClasses(t *testing.T) {
	const astra = "gpt-6-astra"
	const astra62 = "gpt-6.2-astra"
	short := taskstate.AgentUsage{InputTokens: 1_023, OutputTokens: 50, ReasoningOutputTokens: 20, TotalTokens: 1_073}
	started := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, model, selected string
		usage                 taskstate.AgentUsage
		start                 time.Time
		launch                *taskstate.AgentLaunch
		wantAmount            int64
		wantDate, wantReason  string
		wantRates             [3]string // Ordinary input, cache reads, output.
	}{
		{name: "short requests cannot write cache", model: astra, selected: astra, usage: short, wantAmount: 12_730, wantDate: "2026-09-03",
			wantRates: [3]string{"10", "1", "50"}},
		{name: "all input read from cache at short-context limit", model: astra62, selected: astra62,
			usage: taskstate.AgentUsage{InputTokens: 272_000, CachedInputTokens: 272_000, OutputTokens: 50, TotalTokens: 272_050}, wantAmount: 110_800, wantDate: "2026-11-17",
			wantRates: [3]string{"8", "0.4", "40"}},
		{name: "cache writes unallocated even with measured cache reads", model: astra, selected: astra,
			usage: taskstate.AgentUsage{InputTokens: 2_000, CachedInputTokens: 1_024, OutputTokens: 50, TotalTokens: 2_050}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "cache minimum is inclusive", model: astra, selected: astra,
			usage: taskstate.AgentUsage{InputTokens: 1_024, OutputTokens: 50, TotalTokens: 1_074}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "aggregate cannot rule out long context", model: astra62, selected: astra62,
			usage: taskstate.AgentUsage{InputTokens: 272_001, CachedInputTokens: 272_001, OutputTokens: 50, TotalTokens: 272_051}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "do not infer historical zero parent", model: astra, selected: astra,
			usage: taskstate.AgentUsage{OutputTokens: 50, TotalTokens: 150}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "contradictory output detail", model: astra, selected: astra,
			usage: taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, ReasoningOutputTokens: 51, TotalTokens: 150}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "before release", model: astra62, selected: astra62, usage: short, start: started.Add(-48 * time.Hour), wantReason: agent.UsageCostUnknownPricingMetadataMissing},
		{name: "conflicting launch and observation", model: "gpt-5", selected: astra, usage: short, wantReason: agent.UsageCostUnknownModelUnverified},
		{name: "unverified provider alias", model: "vendor/" + astra, selected: "vendor/" + astra, usage: short, wantReason: agent.UsageCostUnknownModelUnverified},
		{name: "session observation without recorded model selection", model: astra, usage: short, wantReason: agent.UsageCostUnknownModelUnverified},
		{name: "resume pricing is deferred", model: astra, selected: astra, usage: short,
			launch: &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed}, wantReason: agent.UsageCostUnknownModelUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execution := taskstate.AgentExecution{Harness: "codex", Command: "codex", Model: tc.model, Usage: &tc.usage, StartedAt: started, Launch: tc.launch}
			if tc.selected != "" {
				execution.Args = []string{"exec", "--model", tc.selected, "Review"}
			}
			if !tc.start.IsZero() {
				execution.StartedAt = tc.start
			}
			cost, reason := agent.EstimateMissingExecutionUsageCost(execution)
			if tc.wantReason != "" {
				if cost != nil || reason != tc.wantReason {
					t.Fatalf("cost = %#v, reason = %q; want unknown: %s", cost, reason, tc.wantReason)
				}
				return
			}
			if cost == nil || cost.Pricing == nil || reason != "" {
				t.Fatalf("cost = %#v, reason = %q; want pricing snapshot", cost, reason)
			}
			if cost.AmountMicroUSD != tc.wantAmount || cost.Pricing.Model != tc.model ||
				cost.Pricing.EffectiveDate != tc.wantDate || cost.Pricing.ServiceTier != "standard" || cost.Pricing.SourceURL == "" {
				t.Fatalf("cost = %#v, pricing = %#v; want %d micro-USD at %s Standard rates effective %s", cost, cost.Pricing, tc.wantAmount, tc.model, tc.wantDate)
			}
			p := cost.Pricing
			got := [3]string{p.InputUSDPerMillionTokens, p.CachedUSDPerMillionTokens, p.OutputUSDPerMillionTokens}
			if got != tc.wantRates {
				t.Fatalf("input/cache-read/output rates = %v; want %v", got, tc.wantRates)
			}
		})
	}
}

func TestEstimateUsageCostUsesReasoningOutputWhenOutputIsMissing(t *testing.T) {
	cost, ok := agent.EstimateUsageCost("gpt-5.4-mini", taskstate.AgentUsage{
		ReasoningOutputTokens: 10,
	})
	if !ok {
		t.Fatal("estimate cost ok = false, want true")
	}
	if cost.AmountMicroUSD != 45 {
		t.Fatalf("amount_micro_usd = %d, want 45", cost.AmountMicroUSD)
	}
	if cost.Pricing.ReasoningOutputTreatment == "" {
		t.Fatalf("reasoning output treatment = %q, want metadata", cost.Pricing.ReasoningOutputTreatment)
	}
}

func TestEstimateUsageCostPricesCapturedCachedInputWithoutInputTotal(t *testing.T) {
	cost, ok := agent.EstimateUsageCost("gpt-5", taskstate.AgentUsage{CachedInputTokens: 1_000_000})
	if !ok || cost.AmountMicroUSD != 125_000 {
		t.Fatalf("cached-only cost = %#v, ok = %t; want $0.125000", cost, ok)
	}
}

func TestEstimateUsageCostLeavesTotalOnlyUsageUnpriced(t *testing.T) {
	_, ok := agent.EstimateUsageCost("gpt-5", taskstate.AgentUsage{TotalTokens: 100})
	if ok {
		t.Fatal("estimate total-only usage ok = true, want false")
	}
	resolved := agent.ResolveExecutionUsageCost(taskstate.AgentExecution{
		Harness: "codex", Model: "gpt-5", Usage: &taskstate.AgentUsage{TotalTokens: 100},
	})
	if resolved.Known || resolved.UnknownReason != agent.UsageCostUnknownBillableUsageMissing {
		t.Fatalf("resolved = %#v, want unknown billable usage", resolved)
	}
}

func TestEstimateUsageCostLeavesUnknownModelUnpriced(t *testing.T) {
	_, ok := agent.EstimateUsageCost("vendor/unknown-model", taskstate.AgentUsage{
		InputTokens:  100,
		OutputTokens: 50,
	})
	if ok {
		t.Fatal("estimate cost ok = true, want false")
	}
}

func TestResolveExecutionUsageCostUsesStoredCost(t *testing.T) {
	resolved := agent.ResolveExecutionUsageCost(taskstate.AgentExecution{
		Harness: "pi",
		Model:   "openai-codex/gpt-5.5",
		Usage:   &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50},
		UsageCost: &taskstate.AgentUsageCost{
			Kind:           agent.UsageCostKindPiReportedEstimated,
			Currency:       "USD",
			AmountMicroUSD: 1240,
			Source:         "Pi usage.cost.total",
		},
	})

	if !resolved.Known {
		t.Fatalf("known = false, want true; reason = %q", resolved.UnknownReason)
	}
	if resolved.Cost.Kind != agent.UsageCostKindPiReportedEstimated {
		t.Fatalf("cost kind = %q, want Pi reported estimate", resolved.Cost.Kind)
	}
	if resolved.Cost.AmountMicroUSD != 1240 {
		t.Fatalf("amount_micro_usd = %d, want 1240", resolved.Cost.AmountMicroUSD)
	}
}

func TestResolveExecutionUsageCostLeavesPiWithoutStoredCostUnknown(t *testing.T) {
	resolved := agent.ResolveExecutionUsageCost(taskstate.AgentExecution{
		Harness: "pi",
		Model:   "openai-codex/gpt-5.5",
		Usage:   &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
	})

	if resolved.Known {
		t.Fatalf("known = true, want false; cost = %#v", resolved.Cost)
	}
	if resolved.UnknownReason != agent.UsageCostUnknownPiReportedCostMissing {
		t.Fatalf(
			"unknown reason = %q, want %q",
			resolved.UnknownReason,
			agent.UsageCostUnknownPiReportedCostMissing,
		)
	}
}

func TestResolveExecutionUsageCostFallsBackToPricingForNonPi(t *testing.T) {
	resolved := agent.ResolveExecutionUsageCost(taskstate.AgentExecution{
		Harness: "codex",
		Model:   "openai-codex/gpt-5:medium",
		Usage:   &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
	})

	if !resolved.Known {
		t.Fatalf("known = false, want true; reason = %q", resolved.UnknownReason)
	}
	if resolved.Cost.Kind != agent.UsageCostKindEstimatedAPIEquivalent {
		t.Fatalf("cost kind = %q, want estimated API-equivalent", resolved.Cost.Kind)
	}

	if resolved.Cost.AmountMicroUSD != 625 || resolved.Cost.Pricing.Model != "gpt-5" {
		t.Fatalf("cost = %#v, want 625 micro USD using normalized GPT-5 pricing", resolved.Cost)
	}
}

func TestResolveExecutionUsageCostKeepsStoredEstimateWhenUsageFactsChange(t *testing.T) {
	stored, ok := agent.EstimateCodexUsageCost("gpt-5", taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50})
	if !ok {
		t.Fatal("estimate stored cost ok = false, want true")
	}
	resolved := agent.ResolveExecutionUsageCost(taskstate.AgentExecution{
		Harness:   "codex",
		Model:     "gpt-5-nano",
		Usage:     &taskstate.AgentUsage{InputTokens: 1},
		UsageCost: stored,
	})
	if !resolved.Known || resolved.Cost.AmountMicroUSD != stored.AmountMicroUSD {
		t.Fatalf("resolved = %#v, want stored amount %d", resolved, stored.AmountMicroUSD)
	}
	if resolved.Cost.Pricing.Model != "gpt-5" {
		t.Fatalf("resolved pricing = %#v, want stored gpt-5 snapshot", resolved.Cost.Pricing)
	}
}

func TestResolveExecutionUsageCostUsesStoredZeroEstimate(t *testing.T) {
	stored, ok := agent.EstimateCodexUsageCost("gpt-5-nano", taskstate.AgentUsage{InputTokens: 1})
	if !ok || stored.AmountMicroUSD != 0 {
		t.Fatalf("stored zero cost = %#v, ok = %t; want known zero", stored, ok)
	}
	resolved := agent.ResolveExecutionUsageCost(taskstate.AgentExecution{
		Harness:   "codex",
		Model:     "unknown-model-that-must-not-be-priced",
		Usage:     &taskstate.AgentUsage{InputTokens: 999},
		UsageCost: stored,
	})
	if !resolved.Known || resolved.Cost.AmountMicroUSD != 0 {
		t.Fatalf("resolved = %#v, want known stored zero", resolved)
	}
	if resolved.Cost.Pricing.Model != "gpt-5-nano" {
		t.Fatalf("stored pricing = %#v, want gpt-5-nano snapshot", resolved.Cost.Pricing)
	}
}

func TestResolveExecutionUsageCostDoesNotFallbackPastInvalidStoredCost(t *testing.T) {
	resolved := agent.ResolveExecutionUsageCost(taskstate.AgentExecution{
		Harness:   "codex",
		Model:     "openai-codex/gpt-5:medium",
		Usage:     &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50},
		UsageCost: &taskstate.AgentUsageCost{Kind: agent.UsageCostKindEstimatedAPIEquivalent},
	})

	if resolved.Known {
		t.Fatalf("known = true, want false; cost = %#v", resolved.Cost)
	}
	if resolved.UnknownReason != agent.UsageCostUnknownStoredCostInvalid {
		t.Fatalf(
			"unknown reason = %q, want %q",
			resolved.UnknownReason,
			agent.UsageCostUnknownStoredCostInvalid,
		)
	}
}
