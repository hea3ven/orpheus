package agent_test

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
)

func TestEstimateUsageCostUsesKnownModelPricing(t *testing.T) {
	cost, ok := resolvedCost("openai-codex/gpt-5:medium", taskstate.AgentUsage{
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
	if cost.Pricing.Source == "" || cost.Pricing.SourceURL == "" || cost.Pricing.SourcePublished == "" ||
		cost.Pricing.ReasoningOutputTreatment == "" {
		t.Fatalf("pricing source metadata = %#v, want source context", cost.Pricing)
	}
}

func TestRecordedUsagePricingSelectsEffectiveRatesInUTC(t *testing.T) {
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
			name: "Sol extended promotion", model: "gpt-5.6-sol",
			startedAt: time.Date(2026, 12, 1, 0, 30, 0, 0, time.FixedZone("UTC+1", 3600)),
			amount:    1_400, effectiveDate: "2026-08-21", inputRate: "4", cachedRate: "0.4", outputRate: "20",
		},
		{
			name: "Sol returns to launch rates", model: "gpt-5.6-sol",
			startedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			amount:    2_000, effectiveDate: "2026-12-01", inputRate: "5", cachedRate: "0.5", outputRate: "30",
		},
	}

	usage := taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cost, reason := agent.EstimateMissingExecutionUsageCost(taskstate.AgentExecution{
				Harness: "codex", Command: "codex", Args: []string{"exec", "--model", test.model, "Review"},
				Model: test.model, StartedAt: test.startedAt, Usage: &usage,
			})
			if cost == nil || cost.Pricing == nil || reason != "" {
				t.Fatalf("cost = %#v, reason = %q; want pricing snapshot", cost, reason)
			}
			p := cost.Pricing
			if cost.AmountMicroUSD != test.amount || p.Model != test.model || p.EffectiveDate != test.effectiveDate ||
				p.InputUSDPerMillionTokens != test.inputRate || p.CachedUSDPerMillionTokens != test.cachedRate ||
				p.OutputUSDPerMillionTokens != test.outputRate || p.Provider != "openai" || p.ServiceTier != "standard" {
				t.Fatalf("cost = %#v, pricing = %#v; want %d micro-USD at %s rates effective %s", cost, p, test.amount, test.model, test.effectiveDate)
			}
			if p.Source == "" || p.SourceURL == "" || p.SourceAccessed == "" || p.ReasoningOutputTreatment == "" {
				t.Fatalf("pricing metadata = %#v, want source and reasoning treatment", p)
			}
		})
	}
}

func TestRecordedUsagePricingLeavesUndatedAndPreReleaseHistoryUnknown(t *testing.T) {
	for _, start := range []time.Time{{}, time.Date(2026, 7, 8, 23, 59, 59, 0, time.UTC)} {
		resolved := agent.ResolveExecutionUsageCost(taskstate.AgentExecution{
			Harness: "codex", Command: "codex", Args: []string{"exec", "--model", "gpt-5.6-terra", "Review"},
			Model: "gpt-5.6-terra", StartedAt: start, Usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
		})
		if resolved.Known || resolved.UnknownReason != agent.UsageCostUnknownPricingMetadataMissing {
			t.Fatalf("estimate at %s = %#v; want unknown pricing metadata", start, resolved)
		}
	}
}

func TestRecordedUsagePricingRequiresVerifiedModelAndBillableClasses(t *testing.T) {
	const astra = "gpt-6-astra"
	const astra62 = "gpt-6.2-astra"
	short := taskstate.AgentUsage{InputTokens: 1_023, OutputTokens: 50, ReasoningOutputTokens: 20, TotalTokens: 1_073}
	mixed := taskstate.AgentUsage{InputTokens: 2_000, CachedInputTokens: 1_024, OutputTokens: 50, TotalTokens: 2_050}
	allRead := taskstate.AgentUsage{InputTokens: 272_000, CachedInputTokens: 272_000, OutputTokens: 50, TotalTokens: 272_050}
	cacheFloorSample := taskstate.AgentUsage{InputTokens: 900, OutputTokens: 50, TotalTokens: 950}
	started := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, model, selected string
		usage                 taskstate.AgentUsage
		start                 time.Time
		launch                *taskstate.AgentLaunch
		resumeCommand         bool
		wantAmount            int64
		wantDate, wantReason  string
		wantRates             [3]string // Ordinary input, cache reads, output.
	}{
		{name: "GPT-5.4 prices short context with mixed input", model: "gpt-5.4", selected: "gpt-5.4", usage: mixed,
			wantAmount: 3_446, wantDate: "2026-03-05", wantRates: [3]string{"2.5", "0.25", "15"}},
		{name: "GPT-5.5 prices short context with mixed input", model: "gpt-5.5", selected: "gpt-5.5", usage: mixed,
			wantAmount: 6_892, wantDate: "2026-04-24", wantRates: [3]string{"5", "0.5", "30"}},
		{name: "GPT-5.5 uses the documented historical cache floor", model: "gpt-5.5", selected: "gpt-5.5", usage: cacheFloorSample,
			start:      time.Date(2026, 7, 12, 0, 30, 0, 0, time.FixedZone("UTC+1", 3600)),
			wantAmount: 6_000, wantDate: "2026-04-24", wantRates: [3]string{"5", "0.5", "30"}},
		{name: "GPT-5.5 does not extend the historical floor past the verified UTC date", model: "gpt-5.5", selected: "gpt-5.5", usage: cacheFloorSample,
			start: time.Date(2026, 7, 12, 0, 30, 0, 0, time.UTC), wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "GPT-5.4 cannot apply the newer cache floor", model: "gpt-5.4", selected: "gpt-5.4", usage: cacheFloorSample,
			start: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "GPT-5.5 cannot apply the newer cache floor", model: "gpt-5.5", selected: "gpt-5.5", usage: cacheFloorSample,
			start: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "GPT-5.5 cannot distinguish missing cache reads from zero", model: "gpt-5.5", selected: "gpt-5.5",
			usage: taskstate.AgentUsage{InputTokens: 2_000, OutputTokens: 50, TotalTokens: 2_050}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "Sol cannot price the same mixed input", model: "gpt-5.6-sol", selected: "gpt-5.6-sol", usage: mixed,
			wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "Luna prices all cache reads at the short-context limit", model: "gpt-5.6-luna", selected: "gpt-5.6-luna", usage: allRead,
			wantAmount: 5_500, wantDate: "2026-07-30", wantRates: [3]string{"0.2", "0.02", "1.2"}},
		{name: "cache writes already mattered at Terra launch", model: "gpt-5.6-terra", selected: "gpt-5.6-terra", usage: mixed,
			start: time.Date(2026, 7, 9, 0, 0, 0, 0, time.UTC), wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "short requests cannot write cache", model: astra, selected: astra, usage: short, wantAmount: 12_730, wantDate: "2026-09-03",
			wantRates: [3]string{"10", "1", "50"}},
		{name: "all input read from cache at short-context limit", model: astra62, selected: astra62,
			usage: allRead, wantAmount: 110_800, wantDate: "2026-11-17",
			wantRates: [3]string{"8", "0.4", "40"}},
		{name: "cache writes unallocated even with measured cache reads", model: astra, selected: astra,
			usage: mixed, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "cache minimum is inclusive", model: astra, selected: astra,
			usage: taskstate.AgentUsage{InputTokens: 1_024, OutputTokens: 50, TotalTokens: 1_074}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "aggregate cannot rule out long context", model: "gpt-5.4", selected: "gpt-5.4",
			usage: taskstate.AgentUsage{InputTokens: 272_001, CachedInputTokens: 272_001, OutputTokens: 50, TotalTokens: 272_051}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "cache counter exceeds input", model: "gpt-5.5", selected: "gpt-5.5",
			usage: taskstate.AgentUsage{InputTokens: 2_000, CachedInputTokens: 2_001, OutputTokens: 50, TotalTokens: 2_050}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "flat-rate cache counter cannot exceed measured input", model: "gpt-5", selected: "gpt-5",
			usage: taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 1024, OutputTokens: 10, TotalTokens: 110}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "flat-rate reasoning cannot exceed measured output", model: "gpt-5",
			usage: taskstate.AgentUsage{InputTokens: 100, OutputTokens: 10, ReasoningOutputTokens: 11, TotalTokens: 110}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "flat-rate measured parents must match a measured total", model: "gpt-5",
			usage: taskstate.AgentUsage{InputTokens: 100, OutputTokens: 10, TotalTokens: 120}, wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "flat-rate priced classes must account for the full total despite omitted input", model: "gpt-5",
			usage:      taskstate.AgentUsage{CachedInputTokens: 1024, OutputTokens: 10, TotalTokens: 2050},
			wantReason: agent.UsageCostUnknownPricingContextUnverified},
		{name: "flat-rate pricing keeps compatible omitted input", model: "gpt-5",
			usage:      taskstate.AgentUsage{CachedInputTokens: 1024, OutputTokens: 10, TotalTokens: 1034},
			wantAmount: 228, wantRates: [3]string{"1.25", "0.125", "10"}},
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
		{name: "resume command cannot use a delta to prove short context", model: "gpt-5.5", selected: "gpt-5.5", usage: short,
			resumeCommand: true, wantReason: agent.UsageCostUnknownModelUnverified},
		{name: "flat-rate resume may not inherit the source model alone", model: "gpt-5", usage: short,
			launch: &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed}, wantReason: agent.UsageCostUnknownModelUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execution := taskstate.AgentExecution{Harness: "codex", Command: "codex", Model: tc.model, Usage: &tc.usage, StartedAt: started, Launch: tc.launch}
			if tc.resumeCommand {
				execution.Args = []string{"exec", "resume", "--model", tc.selected, "source-session", "Review"}
			} else if tc.selected != "" {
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
	cost, ok := resolvedCost("gpt-5.4-mini", taskstate.AgentUsage{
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
	cost, ok := resolvedCost("gpt-5", taskstate.AgentUsage{CachedInputTokens: 1_000_000})
	if !ok || cost.AmountMicroUSD != 125_000 {
		t.Fatalf("cached-only cost = %#v, ok = %t; want $0.125000", cost, ok)
	}
}

func TestEstimateUsageCostLeavesTotalOnlyUsageUnpriced(t *testing.T) {
	_, ok := resolvedCost("gpt-5", taskstate.AgentUsage{TotalTokens: 100})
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
	_, ok := resolvedCost("vendor/unknown-model", taskstate.AgentUsage{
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
	stored, reason := agent.EstimateMissingExecutionUsageCost(taskstate.AgentExecution{
		Harness: "codex", Model: "gpt-5", Usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
	})
	if stored == nil {
		t.Fatalf("want stored estimate, got %q", reason)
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
	stored, reason := agent.EstimateMissingExecutionUsageCost(taskstate.AgentExecution{
		Harness: "codex", Model: "gpt-5-nano", Usage: &taskstate.AgentUsage{InputTokens: 1, TotalTokens: 1},
	})
	if stored == nil || stored.AmountMicroUSD != 0 {
		t.Fatalf("stored zero cost = %#v, reason = %q; want known zero", stored, reason)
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

func resolvedCost(model string, usage taskstate.AgentUsage) (agent.UsageCost, bool) {
	resolved := agent.ResolveExecutionUsageCost(taskstate.AgentExecution{Model: model, Usage: &usage})
	return resolved.Cost, resolved.Known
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
