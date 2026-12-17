package agent

import (
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
)

const (
	// UsageCostKindEstimatedAPIEquivalent marks API-Equivalent Cost computed by
	// Orpheus from captured token usage and public provider API rates.
	UsageCostKindEstimatedAPIEquivalent = "estimated_api_equivalent"

	// UsageCostKindPiReportedEstimated marks Harness-Reported Cost emitted
	// directly by Pi's usage.cost.total field.
	UsageCostKindPiReportedEstimated = "pi_reported_estimated"

	// UsageCostUnknownNoUsage means the execution has no captured token usage.
	UsageCostUnknownNoUsage = "usage_not_recorded"

	// UsageCostUnknownStoredCostInvalid means a stored cost record was invalid.
	UsageCostUnknownStoredCostInvalid = "stored_usage_cost_invalid"

	// UsageCostUnknownPiReportedCostMissing means Pi did not report cost.
	UsageCostUnknownPiReportedCostMissing = "pi_reported_cost_not_captured"

	// UsageCostUnknownPricingMetadataMissing means Orpheus has no rate row for the model/date.
	UsageCostUnknownPricingMetadataMissing = "pricing_metadata_missing"

	// UsageCostUnknownTurnBreakdown means cumulative usage cannot be priced per turn.
	UsageCostUnknownTurnBreakdown = "turn_usage_breakdown_unknown"

	// UsageCostUnknownBillableUsageMissing means no billable token classes were recorded.
	UsageCostUnknownBillableUsageMissing = "billable_usage_not_recorded"

	usageCostCurrencyUSD       = "USD"
	usageCostUnit              = "usd_per_1m_tokens"
	aggregateUsagePricingLabel = "aggregate"

	microUSDPerUSD       = int64(1_000_000)
	tokensPerPricingUnit = int64(1_000_000)

	shortContextInputLimit           = 272_000
	minCacheableInputTokens          = 1_024
	anthropicMinCacheableInputTokens = 512

	reasoningOutputAsOutput           = "billed at output rate using max(output_tokens, reasoning_output_tokens)"
	subscriptionBillingCaveat         = "API-equivalent estimate only; may not match subscription billing or vendor invoices."
	cacheWriteEstimateCaveat          = "API-equivalent estimate only; unmeasured cache writes priced at 30m cache-write rate (1.25x input). May not match subscription billing or vendor invoices."
	anthropicCacheWriteEstimateCaveat = "API-equivalent estimate only; unmeasured cache writes priced at 5m cache-write rate (1.25x input). May not match subscription billing or vendor invoices."
	genericCacheWriteEstimateCaveat   = "API-equivalent estimate only; unmeasured cache writes priced at cache-write rate (1.25x input). May not match subscription billing or vendor invoices."
	piReportedCostSource              = "Pi usage.cost.total"
	piReportedCostCaveat              = "Harness-reported estimate only; not exact billed cost or invoice reconciliation."
	openAIAPIPricingSource            = "OpenAI API pricing"
	openAIAPIPricingSourceURL         = "https://developers.openai.com/api/docs/pricing"
	openAIAPIPricingAccessed          = "2026-12-10"
	openAIGPT5Source                  = "OpenAI GPT-5 developer launch and GPT-5.1 prompt-cache pricing"
	openAIGPT5SourceURL               = "https://openai.com/index/introducing-gpt-5-for-developers/; " +
		"https://openai.com/index/gpt-5-1-for-developers/"
	openAIGPT5SourcePublished    = "2025-08-07; 2025-11"
	googleAPIPricingSource       = "Google Gemini API pricing"
	googleAPIPricingSourceURL    = "https://ai.google.dev/gemini-api/docs/pricing"
	googleAPIPricingAccessed     = "2026-12-10"
	anthropicAPIPricingSource    = "Anthropic API pricing"
	anthropicAPIPricingSourceURL = "https://platform.claude.com/docs/en/about-claude/pricing"
	anthropicAPIPricingAccessed  = "2026-12-10"
)

// UsageCost records an Estimated Cost for token usage.
type UsageCost struct {
	Kind                string
	Currency            string
	AmountMicroUSD      int64
	Pricing             UsagePricingMetadata
	PricingContributors []UsagePricingMetadata
}

// UsagePricingMetadata records the public pricing row used for an API-Equivalent Cost.
type UsagePricingMetadata struct {
	Provider                  string
	Model                     string
	ServiceTier               string
	EffectiveDate             string
	Unit                      string
	InputUSDPerMillionTokens  string
	CachedUSDPerMillionTokens string
	OutputUSDPerMillionTokens string
	ReasoningOutputTreatment  string
	Source                    string
	SourceURL                 string
	SourceAccessed            string
	SourcePublished           string
	Notes                     string
}

type apiTurnUsage struct {
	model                 string
	inputTokens           int
	cachedInputTokens     int
	cacheWriteInputTokens int
	outputTokens          int
	reasoningOutputTokens int
	totalTokens           int
	// additiveInput is true when inputTokens excludes cachedInputTokens
	// (Antigravity) rather than including cachedInputTokens (Codex).
	additiveInput bool
	// fromSubagent prevents empty subagent turn models from falling back to the
	// parent execution's model.
	fromSubagent bool
	// A cumulative increment may cover several turns even when the log
	// records only one context. Count explicit contexts for cache eligibility.
	incompleteBreakdown bool
	maySpanTurns        bool
	turnContexts        int
}

type usagePrice struct {
	provider                 string
	model                    string
	serviceTier              string
	effectiveDate            string
	inputMicroUSDPerMillion  int64
	cachedMicroUSDPerMillion int64
	outputMicroUSDPerMillion int64
	supportsLongContext      bool
	hasCacheWriteSurcharge   bool
	minCacheableInputTokens  int
	cacheWriteCaveat         string
	source                   string
	sourceURL                string
	sourceAccessed           string
	sourcePublished          string
}

var flatUsagePrices = map[string]usagePrice{
	"gpt-5":               legacyGPT5Price("gpt-5", 1_250_000, 125_000, 10_000_000),
	"gpt-5-mini":          legacyGPT5Price("gpt-5-mini", 250_000, 25_000, 2_000_000),
	"gpt-5-nano":          legacyGPT5Price("gpt-5-nano", 50_000, 5_000, 400_000),
	"gpt-5-chat-latest":   legacyGPT5Price("gpt-5-chat-latest", 1_250_000, 125_000, 10_000_000),
	"gpt-5.1":             legacyGPT5Price("gpt-5.1", 1_250_000, 125_000, 10_000_000),
	"gpt-5.1-chat-latest": legacyGPT5Price("gpt-5.1-chat-latest", 1_250_000, 125_000, 10_000_000),
	"gpt-5.4-mini":        flatOpenAIAPIPrice("gpt-5.4-mini", 750_000, 75_000, 4_500_000),
	"gpt-5.4-nano":        flatOpenAIAPIPrice("gpt-5.4-nano", 200_000, 20_000, 1_250_000),
	"gpt-5.3-codex":       flatOpenAIAPIPrice("gpt-5.3-codex", 1_750_000, 175_000, 14_000_000),
	"chat-latest":         flatOpenAIAPIPrice("chat-latest", 5_000_000, 500_000, 30_000_000),
}

// effectiveUsagePrices maps canonical model IDs to chronologically ordered
// effective-dated Standard API rates (selected by execution UTC start date).
var effectiveUsagePrices = map[string][]usagePrice{
	"gpt-5.4": {
		datedOpenAIAPIPrice("gpt-5.4", "2026-03-05", 2_500_000, 250_000, 15_000_000, true, false),
	},
	"gpt-5.5": {
		datedOpenAIAPIPrice("gpt-5.5", "2026-04-24", 5_000_000, 500_000, 30_000_000, true, false),
	},
	"gpt-5.6-sol": {
		datedOpenAIAPIPrice("gpt-5.6-sol", "2026-07-09", 5_000_000, 500_000, 30_000_000, true, true),
		datedOpenAIAPIPrice("gpt-5.6-sol", "2026-08-21", 4_000_000, 400_000, 20_000_000, true, true),
		datedOpenAIAPIPrice("gpt-5.6-sol", "2026-12-01", 5_000_000, 500_000, 30_000_000, true, true),
	},
	"gpt-5.6-terra": {
		datedOpenAIAPIPrice("gpt-5.6-terra", "2026-07-09", 2_500_000, 250_000, 15_000_000, true, true),
		datedOpenAIAPIPrice("gpt-5.6-terra", "2026-07-30", 2_000_000, 200_000, 12_000_000, true, true),
	},
	"gpt-5.6-luna": {
		datedOpenAIAPIPrice("gpt-5.6-luna", "2026-07-09", 1_000_000, 100_000, 6_000_000, true, true),
		datedOpenAIAPIPrice("gpt-5.6-luna", "2026-07-30", 200_000, 20_000, 1_200_000, true, true),
	},
	"gpt-6-astra": {
		datedOpenAIAPIPrice("gpt-6-astra", "2026-09-03", 10_000_000, 1_000_000, 50_000_000, true, true),
	},
	"gpt-6.1-sol": {
		datedOpenAIAPIPrice("gpt-6.1-sol", "2026-09-29", 2_000_000, 100_000, 10_000_000, true, true),
	},
	"gpt-6.2-astra": {
		datedOpenAIAPIPrice("gpt-6.2-astra", "2026-11-17", 8_000_000, 400_000, 40_000_000, true, true),
	},
	"gpt-6.2-sol": {
		datedOpenAIAPIPrice("gpt-6.2-sol", "2026-11-17", 2_000_000, 100_000, 10_000_000, true, true),
	},
	"gemini-4-carbon": {
		datedGoogleGemini4Price("gemini-4-carbon", "2026-10-28", 2_000_000, 100_000, 10_000_000),
		datedGoogleGemini4Price("gemini-4-carbon", "2026-12-01", 4_000_000, 200_000, 20_000_000),
	},
	"gemini-4-hydrogen": {
		datedGoogleGemini4Price("gemini-4-hydrogen", "2026-11-12", 1_500_000, 75_000, 7_500_000),
	},
	"gemini-4-neon": {
		datedGoogleGemini4Price("gemini-4-neon", "2026-11-18", 3_000_000, 150_000, 15_000_000),
	},
	"claude-opus-5-5": {
		datedAnthropicClaude55Price("claude-opus-5-5", "2026-09-22", 4_000_000, 200_000, 20_000_000),
	},
	"claude-sonnet-5-5": {
		datedAnthropicClaude55Price("claude-sonnet-5-5", "2026-09-28", 2_000_000, 100_000, 10_000_000),
	},
}

// PiReportedUsageCost constructs a Harness-Reported Cost in micro-USD.
func PiReportedUsageCost(amountMicroUSD int64) taskstate.AgentUsageCost {
	if amountMicroUSD < 0 {
		amountMicroUSD = 0
	}
	return taskstate.AgentUsageCost{
		Kind:           UsageCostKindPiReportedEstimated,
		Currency:       usageCostCurrencyUSD,
		AmountMicroUSD: amountMicroUSD,
		Source:         piReportedCostSource,
		Notes:          piReportedCostCaveat,
	}
}

// UsageCostFromStored converts a persisted AgentUsageCost into display metadata.
// Reads never synthesize missing costs on the fly.
func UsageCostFromStored(stored taskstate.AgentUsageCost) (UsageCost, bool) {
	if stored.AmountMicroUSD < 0 {
		return UsageCost{}, false
	}
	kind := strings.TrimSpace(stored.Kind)
	currency := strings.TrimSpace(stored.Currency)
	if kind == "" && stored.AmountMicroUSD == 0 {
		return UsageCost{}, false
	}
	if kind == "" {
		kind = UsageCostKindEstimatedAPIEquivalent
	}
	if currency == "" {
		currency = usageCostCurrencyUSD
	}
	pricing := UsagePricingMetadata{
		Source: strings.TrimSpace(stored.Source),
		Notes:  strings.TrimSpace(stored.Notes),
	}
	if stored.Pricing != nil {
		pricing = usagePricingFromStored(*stored.Pricing)
	}
	var contributors []UsagePricingMetadata
	if len(stored.PricingContributors) > 0 {
		contributors = make([]UsagePricingMetadata, 0, len(stored.PricingContributors))
		for _, contributor := range stored.PricingContributors {
			converted := usagePricingFromStored(contributor)
			if converted != (UsagePricingMetadata{}) {
				contributors = append(contributors, converted)
			}
		}
		if len(contributors) == 0 {
			contributors = nil
		}
	}
	return UsageCost{
		Kind:                kind,
		Currency:            currency,
		AmountMicroUSD:      stored.AmountMicroUSD,
		Pricing:             pricing,
		PricingContributors: contributors,
	}, true
}

// EstimateExecutionUsageCost computes an API-Equivalent Cost snapshot from a
// stored Codex or Antigravity execution when no session log is available to
// inspect per-turn. Pi executions use Harness-Reported Cost only and return
// unknown here.
func EstimateExecutionUsageCost(execution taskstate.AgentExecution) (*taskstate.AgentUsageCost, string) {
	if execution.Usage == nil {
		return nil, UsageCostUnknownNoUsage
	}
	harness := strings.ToLower(strings.TrimSpace(execution.Harness))
	if harness == piHarness {
		return nil, UsageCostUnknownPiReportedCostMissing
	}
	usage := normalizeUsage(*execution.Usage)
	if !HasBillableUsage(usage) {
		return nil, UsageCostUnknownBillableUsageMissing
	}
	model := firstNonEmptyString(execution.ObservedModel, execution.Model)
	turn := apiTurnUsage{
		model:                 model,
		inputTokens:           usage.InputTokens,
		cachedInputTokens:     usage.CachedInputTokens,
		outputTokens:          usage.OutputTokens,
		reasoningOutputTokens: usage.ReasoningOutputTokens,
		totalTokens:           usage.TotalTokens,
		additiveInput:         harness == antigravityHarness,
	}
	return estimateTurnsCost(execution.StartedAt, model, []apiTurnUsage{turn}, false)
}

func estimateTurnsCost(
	startedAt time.Time,
	fallbackModel string,
	turns []apiTurnUsage,
	allowLongContext bool,
) (*taskstate.AgentUsageCost, string) {
	var (
		numerator         int64
		hasBillable       bool
		usedCacheWriteEst bool
		cacheWriteCaveat  string
		usedLongContext   bool
		aggregateAssumed  bool
		contributors      []usagePrice
	)
	for _, turn := range turns {
		turnUsage := normalizeUsage(taskstate.AgentUsage{
			InputTokens:           turn.inputTokens,
			CachedInputTokens:     turn.cachedInputTokens,
			OutputTokens:          turn.outputTokens,
			ReasoningOutputTokens: turn.reasoningOutputTokens,
			TotalTokens:           turn.totalTokens,
		})
		if !HasBillableUsage(turnUsage) {
			continue
		}
		hasBillable = true
		model := strings.TrimSpace(turn.model)
		if model == "" && !turn.fromSubagent {
			model = fallbackModel
		}
		price, ok := usagePriceForModelAt(model, startedAt)
		if !ok {
			return nil, UsageCostUnknownPricingMetadataMissing
		}
		turnNum, estimatedCW, longCtx, totalInput := turnCostNumerator(price, turn, allowLongContext)
		if turn.incompleteBreakdown || (turn.maySpanTurns && longCtx) || turn.canHideCacheWriteEstimate(price) {
			return nil, UsageCostUnknownTurnBreakdown
		}
		contributors = appendDistinctUsagePrice(contributors, price)
		numerator += turnNum
		if estimatedCW {
			usedCacheWriteEst = true
			cacheWriteCaveat = mergeCacheWriteCaveat(cacheWriteCaveat, price.cacheWriteCaveat)
		}
		usedLongContext = usedLongContext || longCtx
		if !allowLongContext && price.supportsLongContext && totalInput > shortContextInputLimit {
			aggregateAssumed = true
		}
	}
	if !hasBillable {
		return nil, UsageCostUnknownBillableUsageMissing
	}

	amount := int64(0)
	if numerator > 0 {
		amount = (numerator + tokensPerPricingUnit/2) / tokensPerPricingUnit
	}
	return buildUsageCost(contributors, amount, usedCacheWriteEst, cacheWriteCaveat, usedLongContext, aggregateAssumed), ""
}

func appendDistinctUsagePrice(contributors []usagePrice, candidate usagePrice) []usagePrice {
	for _, existing := range contributors {
		if existing == candidate {
			return contributors
		}
	}
	return append(contributors, candidate)
}

func mergeCacheWriteCaveat(current, candidate string) string {
	caveat := firstNonEmptyString(candidate, cacheWriteEstimateCaveat)
	if current == "" || current == caveat {
		return caveat
	}
	return genericCacheWriteEstimateCaveat
}

func buildUsageCost(
	contributors []usagePrice,
	amount int64,
	usedCacheWriteEst bool,
	cacheWriteCaveat string,
	usedLongContext, aggregateAssumed bool,
) *taskstate.AgentUsageCost {
	multipleModelRates := len(contributors) > 1
	notes := subscriptionBillingCaveat
	if usedCacheWriteEst {
		notes = firstNonEmptyString(cacheWriteCaveat, cacheWriteEstimateCaveat)
	}
	if usedLongContext {
		notes += " Long-context turn rates applied (>272k input)."
	}
	if aggregateAssumed {
		notes += " Estimated from execution totals at standard context rates (<=272k)."
	}
	if multipleModelRates {
		notes += " Summed across multiple turn models."
	}

	if !multipleModelRates {
		pricing := usagePricingSnapshot(contributors[0], notes)
		return &taskstate.AgentUsageCost{
			Kind:           UsageCostKindEstimatedAPIEquivalent,
			Currency:       usageCostCurrencyUSD,
			AmountMicroUSD: amount,
			Pricing:        &pricing,
			Source:         contributors[0].source,
			Notes:          notes,
		}
	}
	return buildAggregateUsageCost(contributors, amount, notes)
}

func buildAggregateUsageCost(contributors []usagePrice, amount int64, notes string) *taskstate.AgentUsageCost {
	pricingContributors := make([]taskstate.AgentUsagePricing, len(contributors))
	providers := make([]string, len(contributors))
	models := make([]string, len(contributors))
	tiers := make([]string, len(contributors))
	effectiveDates := make([]string, len(contributors))
	sources := make([]string, len(contributors))
	sourceURLs := make([]string, len(contributors))
	sourceAccessed := make([]string, len(contributors))
	sourcePublished := make([]string, len(contributors))
	for i, price := range contributors {
		pricingContributors[i] = usagePricingSnapshot(price, "")
		providers[i] = price.provider
		models[i] = price.model
		tiers[i] = price.serviceTier
		effectiveDates[i] = price.effectiveDate
		sources[i] = price.source
		sourceURLs[i] = price.sourceURL
		sourceAccessed[i] = price.sourceAccessed
		sourcePublished[i] = price.sourcePublished
	}
	aggregateSource := joinDistinctNonEmpty(sources, "; ")
	return &taskstate.AgentUsageCost{
		Kind:           UsageCostKindEstimatedAPIEquivalent,
		Currency:       usageCostCurrencyUSD,
		AmountMicroUSD: amount,
		Pricing: &taskstate.AgentUsagePricing{
			Provider:                 sharedOrAggregate(providers),
			Model:                    sharedOrAggregate(models),
			ServiceTier:              sharedOrAggregate(tiers),
			EffectiveDate:            sharedOrEmpty(effectiveDates),
			Unit:                     usageCostUnit,
			ReasoningOutputTreatment: reasoningOutputAsOutput,
			Source:                   aggregateSource,
			SourceURL:                joinDistinctNonEmpty(sourceURLs, "; "),
			SourceAccessed:           joinDistinctNonEmpty(sourceAccessed, "; "),
			SourcePublished:          joinDistinctNonEmpty(sourcePublished, "; "),
			Notes:                    notes,
		},
		PricingContributors: pricingContributors,
		Source:              aggregateSource,
		Notes:               notes,
	}
}

func usagePricingSnapshot(price usagePrice, notes string) taskstate.AgentUsagePricing {
	return taskstate.AgentUsagePricing{
		Provider:                  price.provider,
		Model:                     price.model,
		ServiceTier:               price.serviceTier,
		EffectiveDate:             price.effectiveDate,
		Unit:                      usageCostUnit,
		InputUSDPerMillionTokens:  formatMicroUSDAsPrice(price.inputMicroUSDPerMillion),
		CachedUSDPerMillionTokens: formatMicroUSDAsPrice(price.cachedMicroUSDPerMillion),
		OutputUSDPerMillionTokens: formatMicroUSDAsPrice(price.outputMicroUSDPerMillion),
		ReasoningOutputTreatment:  reasoningOutputAsOutput,
		Source:                    price.source,
		SourceURL:                 price.sourceURL,
		SourceAccessed:            price.sourceAccessed,
		SourcePublished:           price.sourcePublished,
		Notes:                     notes,
	}
}

func sharedOrAggregate(values []string) string {
	first := ""
	hasEmpty := false
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			hasEmpty = true
			continue
		}
		if first == "" {
			first = value
			continue
		}
		if value != first {
			return aggregateUsagePricingLabel
		}
	}
	if first == "" {
		return ""
	}
	if hasEmpty {
		return aggregateUsagePricingLabel
	}
	return first
}

func sharedOrEmpty(values []string) string {
	if len(values) == 0 {
		return ""
	}
	first := strings.TrimSpace(values[0])
	if first == "" {
		return ""
	}
	for _, value := range values[1:] {
		if strings.TrimSpace(value) != first {
			return ""
		}
	}
	return first
}

func joinDistinctNonEmpty(values []string, sep string) string {
	seen := make(map[string]struct{}, len(values))
	distinct := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		distinct = append(distinct, value)
	}
	return strings.Join(distinct, sep)
}

func (price usagePrice) cacheWriteMinimum() int {
	if price.minCacheableInputTokens > 0 {
		return price.minCacheableInputTokens
	}
	return minCacheableInputTokens
}

// In an unsplit Codex increment, measured writes can all belong to one
// turn. The remaining input (including reads) could qualify another turn
// for estimated writes, but only non-read tokens would incur a surcharge.
func (turn apiTurnUsage) canHideCacheWriteEstimate(price usagePrice) bool {
	if turn.turnContexts < 2 || !price.hasCacheWriteSurcharge {
		return false
	}
	remaining := turn.inputTokens - turn.cacheWriteInputTokens
	return remaining >= price.cacheWriteMinimum() && remaining > turn.cachedInputTokens
}

func turnCostNumerator(price usagePrice, turn apiTurnUsage, allowLongContext bool) (numerator int64, estimatedCacheWrite bool, longContext bool, totalInput int) {
	var cachedReads, nonReadInput int
	if turn.additiveInput {
		nonReadInput = maxNonNegative(turn.inputTokens)
		cachedReads = maxNonNegative(turn.cachedInputTokens)
		totalInput = nonReadInput + cachedReads
	} else {
		totalInput = maxNonNegative(turn.inputTokens)
		cachedReads = maxNonNegative(turn.cachedInputTokens)
		if totalInput > 0 && cachedReads > totalInput {
			cachedReads = totalInput
		}
		nonReadInput = maxNonNegative(totalInput - cachedReads)
	}
	output := maxNonNegative(turn.outputTokens)
	if reasoning := maxNonNegative(turn.reasoningOutputTokens); reasoning > output {
		output = reasoning
	}

	var ordinaryInput, cacheWrites int
	if price.hasCacheWriteSurcharge && nonReadInput > 0 {
		switch {
		case turn.cacheWriteInputTokens > 0:
			// Codex serializes cache_write_input_tokens: 0 as an unpopulated
			// placeholder; only positive counts represent measured writes.
			cacheWrites = min(turn.cacheWriteInputTokens, nonReadInput)
			ordinaryInput = nonReadInput - cacheWrites
		case totalInput >= price.cacheWriteMinimum():
			cacheWrites = nonReadInput
			estimatedCacheWrite = true
		default:
			ordinaryInput = nonReadInput
		}
	} else {
		ordinaryInput = nonReadInput
	}

	inRate := price.inputMicroUSDPerMillion
	cwRate := (inRate * 5) / 4 // 1.25x standard input for cache writes.
	crRate := price.cachedMicroUSDPerMillion
	outRate := price.outputMicroUSDPerMillion
	if allowLongContext && price.supportsLongContext && totalInput > shortContextInputLimit {
		longContext = true
		inRate *= 2
		cwRate *= 2
		crRate *= 2
		outRate = (outRate * 3) / 2 // 1.5x standard output for >272k context.
	}

	numerator = int64(ordinaryInput)*inRate +
		int64(cacheWrites)*cwRate +
		int64(cachedReads)*crRate +
		int64(output)*outRate
	return numerator, estimatedCacheWrite, longContext, totalInput
}

// FormatUsageCostUSD formats a micro-USD cost amount for human-facing reports.
func FormatUsageCostUSD(amountMicroUSD int64) string {
	if amountMicroUSD < 0 {
		amountMicroUSD = 0
	}
	whole := amountMicroUSD / microUSDPerUSD
	fraction := amountMicroUSD % microUSDPerUSD
	return "$" + formatInt64(whole) + "." + formatSixDigitFraction(fraction)
}

func usagePriceForModelAt(model string, startedAt time.Time) (usagePrice, bool) {
	canonicalModel := canonicalUsageModel(model)
	versions, effectiveDated := effectiveUsagePrices[canonicalModel]
	if !effectiveDated {
		price, ok := flatUsagePrices[canonicalModel]
		return price, ok
	}
	if startedAt.IsZero() {
		return usagePrice{}, false
	}
	startedDate := startedAt.UTC().Format("2006-01-02")
	var selected usagePrice
	for _, version := range versions {
		if version.effectiveDate > startedDate {
			break
		}
		selected = version
	}
	if selected.effectiveDate == "" {
		return usagePrice{}, false
	}
	return selected, true
}

func canonicalUsageModel(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	if index := strings.LastIndex(model, "/"); index >= 0 {
		model = model[index+1:]
	}
	if value, _, ok := strings.Cut(model, ":"); ok {
		model = value
	}
	model = strings.TrimSpace(model)
	for _, suffix := range []string{"-xhigh", "-medium", "-high", "-low", "-max"} {
		if trimmed, ok := strings.CutSuffix(model, suffix); ok && trimmed != "" {
			model = trimmed
			break
		}
	}
	return model
}

func legacyGPT5Price(model string, input, cached, output int64) usagePrice {
	return usagePrice{
		provider:                 "openai",
		model:                    model,
		serviceTier:              "standard",
		inputMicroUSDPerMillion:  input,
		cachedMicroUSDPerMillion: cached,
		outputMicroUSDPerMillion: output,
		source:                   openAIGPT5Source,
		sourceURL:                openAIGPT5SourceURL,
		sourcePublished:          openAIGPT5SourcePublished,
	}
}

func flatOpenAIAPIPrice(model string, input, cached, output int64) usagePrice {
	return usagePrice{
		provider:                 "openai",
		model:                    model,
		serviceTier:              "standard",
		inputMicroUSDPerMillion:  input,
		cachedMicroUSDPerMillion: cached,
		outputMicroUSDPerMillion: output,
		source:                   openAIAPIPricingSource,
		sourceURL:                openAIAPIPricingSourceURL,
		sourceAccessed:           openAIAPIPricingAccessed,
	}
}

func datedOpenAIAPIPrice(
	model string,
	effectiveDate string,
	input int64,
	cached int64,
	output int64,
	supportsLongContext bool,
	hasCacheWriteSurcharge bool,
) usagePrice {
	return usagePrice{
		provider:                 "openai",
		model:                    model,
		serviceTier:              "standard",
		effectiveDate:            effectiveDate,
		inputMicroUSDPerMillion:  input,
		cachedMicroUSDPerMillion: cached,
		outputMicroUSDPerMillion: output,
		supportsLongContext:      supportsLongContext,
		hasCacheWriteSurcharge:   hasCacheWriteSurcharge,
		minCacheableInputTokens:  minCacheableInputTokens,
		cacheWriteCaveat:         cacheWriteEstimateCaveat,
		source:                   openAIAPIPricingSource,
		sourceURL:                openAIAPIPricingSourceURL,
		sourceAccessed:           openAIAPIPricingAccessed,
	}
}

func datedGoogleGemini4Price(
	model string,
	effectiveDate string,
	input int64,
	cached int64,
	output int64,
) usagePrice {
	return usagePrice{
		provider:                 "google",
		model:                    model,
		serviceTier:              "standard",
		effectiveDate:            effectiveDate,
		inputMicroUSDPerMillion:  input,
		cachedMicroUSDPerMillion: cached,
		outputMicroUSDPerMillion: output,
		supportsLongContext:      false,
		hasCacheWriteSurcharge:   false,
		source:                   googleAPIPricingSource,
		sourceURL:                googleAPIPricingSourceURL,
		sourceAccessed:           googleAPIPricingAccessed,
	}
}

func datedAnthropicClaude55Price(
	model string,
	effectiveDate string,
	input int64,
	cached int64,
	output int64,
) usagePrice {
	return usagePrice{
		provider:                 "anthropic",
		model:                    model,
		serviceTier:              "standard",
		effectiveDate:            effectiveDate,
		inputMicroUSDPerMillion:  input,
		cachedMicroUSDPerMillion: cached,
		outputMicroUSDPerMillion: output,
		supportsLongContext:      false,
		hasCacheWriteSurcharge:   true,
		minCacheableInputTokens:  anthropicMinCacheableInputTokens,
		cacheWriteCaveat:         anthropicCacheWriteEstimateCaveat,
		source:                   anthropicAPIPricingSource,
		sourceURL:                anthropicAPIPricingSourceURL,
		sourceAccessed:           anthropicAPIPricingAccessed,
	}
}

func usagePricingFromStored(stored taskstate.AgentUsagePricing) UsagePricingMetadata {
	return UsagePricingMetadata{
		Provider:                  strings.TrimSpace(stored.Provider),
		Model:                     strings.TrimSpace(stored.Model),
		ServiceTier:               strings.TrimSpace(stored.ServiceTier),
		EffectiveDate:             strings.TrimSpace(stored.EffectiveDate),
		Unit:                      strings.TrimSpace(stored.Unit),
		InputUSDPerMillionTokens:  strings.TrimSpace(stored.InputUSDPerMillionTokens),
		CachedUSDPerMillionTokens: strings.TrimSpace(stored.CachedUSDPerMillionTokens),
		OutputUSDPerMillionTokens: strings.TrimSpace(stored.OutputUSDPerMillionTokens),
		ReasoningOutputTreatment:  strings.TrimSpace(stored.ReasoningOutputTreatment),
		Source:                    strings.TrimSpace(stored.Source),
		SourceURL:                 strings.TrimSpace(stored.SourceURL),
		SourceAccessed:            strings.TrimSpace(stored.SourceAccessed),
		SourcePublished:           strings.TrimSpace(stored.SourcePublished),
		Notes:                     strings.TrimSpace(stored.Notes),
	}
}

// HasBillableUsage reports whether token classes sufficient for an API-Equivalent Cost are available.
func HasBillableUsage(usage taskstate.AgentUsage) bool {
	usage = normalizeUsage(usage)
	return usage.InputTokens > 0 || usage.CachedInputTokens > 0 ||
		usage.OutputTokens > 0 || usage.ReasoningOutputTokens > 0
}

func normalizeUsage(usage taskstate.AgentUsage) taskstate.AgentUsage {
	if usage.InputTokens < 0 {
		usage.InputTokens = 0
	}
	if usage.CachedInputTokens < 0 {
		usage.CachedInputTokens = 0
	}
	if usage.OutputTokens < 0 {
		usage.OutputTokens = 0
	}
	if usage.ReasoningOutputTokens < 0 {
		usage.ReasoningOutputTokens = 0
	}
	if usage.TotalTokens < 0 {
		usage.TotalTokens = 0
	}
	return usage
}

func maxNonNegative(value int) int {
	if value < 0 {
		return 0
	}
	return value
}

func formatMicroUSDAsPrice(amount int64) string {
	if amount < 0 {
		amount = 0
	}
	whole := amount / microUSDPerUSD
	fraction := amount % microUSDPerUSD
	text := strings.TrimRight(formatSixDigitFraction(fraction), "0")
	if text == "" {
		return formatInt64(whole)
	}
	return formatInt64(whole) + "." + text
}

func formatSixDigitFraction(value int64) string {
	digits := "000000" + formatInt64(value)
	return digits[len(digits)-6:]
}

func formatInt64(value int64) string {
	if value == 0 {
		return "0"
	}
	var digits [20]byte
	index := len(digits)
	for value > 0 {
		index--
		digits[index] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[index:])
}
