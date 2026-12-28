//go:build adapter

package agent_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func copySessionFixture(t *testing.T, fixtureRelPath, destPath, workdir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "sessions", fixtureRelPath))
	require.NoError(t, err)
	content := strings.ReplaceAll(string(raw), "/fixture/worktree", workdir)
	require.NoError(t, os.MkdirAll(filepath.Dir(destPath), 0o755))
	require.NoError(t, os.WriteFile(destPath, []byte(content), 0o600))
}

// An interrupted harness may leave an incomplete final JSON object.
// A complete record with an incompatible timestamp is not an interrupted write.
func checkFinalUsageRecord(t *testing.T, opts agent.UsageCaptureOptions, path, timestamp string, earlierTokens int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	prefix, suffix, found := strings.Cut(string(raw), `"`+timestamp+`"`)
	require.True(t, found)
	require.True(t, strings.HasSuffix(suffix, "\n"))

	unreadable := prefix + "123" + suffix
	if opts.Harness == "antigravity" {
		// Antigravity already rejects newline-terminated corrupt records.
		unreadable = strings.TrimSuffix(unreadable, "\n")
	}
	require.NoError(t, os.WriteFile(path, []byte(unreadable), 0o600))
	ordinary := agent.CaptureUsage(opts)
	require.NotNil(t, ordinary.Usage)
	assert.Equal(t, earlierTokens, ordinary.Usage.TotalTokens)

	opts.ForRecalculation = true
	rejected := agent.CaptureUsage(opts)
	assert.Equal(t, taskstate.UsageCaptureUnknown, rejected.UsageCapture.Status)
	assert.Nil(t, rejected.Usage)
	assert.Nil(t, rejected.UsageCost)

	require.NoError(t, os.WriteFile(path, []byte(prefix), 0o600))
	interrupted := agent.CaptureUsage(opts)
	require.NotNil(t, interrupted.Usage)
	assert.Equal(t, earlierTokens, interrupted.Usage.TotalTokens)
}

func withoutIntermediateCodexCount(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	combined := regexp.MustCompile(`(?m)^.*T10:00:10\.000Z.*\n`).ReplaceAllString(string(raw), "")
	require.NotEqual(t, string(raw), combined)
	return combined
}

func withoutCodexLastTurn(t *testing.T, log string) string {
	t.Helper()
	cumulative := regexp.MustCompile(`,"last_token_usage":\{[^}]*\}`).ReplaceAllString(log, "")
	require.NotContains(t, cumulative, "last_token_usage")
	return cumulative
}

func TestIntegrationAdapterContractCodexSessionFixtures(t *testing.T) {
	t.Run("multiturn aggregate above 272k prices each turn as short context with 30m cache writes", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
		require.NoError(t, os.MkdirAll(workdir, 0o755))
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-multiturn.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_standard_multiturn.jsonl"), dest, workdir)

		opts := agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6-astra",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 10, 1, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
		}
		got := agent.CaptureUsage(opts)

		require.NotNil(t, got.Session)
		require.NotNil(t, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Nil(t, got.Timing, "token counts alone do not measure turns")
		assert.Equal(t, "codex-multiturn", got.Session.ID)
		assert.Equal(t, dest, got.Session.LogPath)
		assert.Equal(t, "gpt-6-astra", got.Model)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 350_000, CachedInputTokens: 280_000, OutputTokens: 3_000, ReasoningOutputTokens: 900, TotalTokens: 353_000,
		}, got.Usage)
		// Turn 1: 50k non-read @ $12.50 + 100k cached @ $1 + 1k out @ $50 = 625k + 100k + 50k = 775_000
		// Turn 2: 20k non-read @ $12.50 + 180k cached @ $1 + 2k out @ $50 = 250k + 180k + 100k = 530_000
		// Total = 1_305_000 micro-USD ($1.305000)
		assert.Equal(t, agent.UsageCostKindEstimatedAPIEquivalent, got.UsageCost.Kind)
		assert.Equal(t, int64(1_305_000), got.UsageCost.AmountMicroUSD)
		assert.Contains(t, got.UsageCost.Notes, "30m cache-write rate")

		combined := withoutIntermediateCodexCount(t, dest)
		checkFinalUsageRecord(t, opts, dest, "2026-10-01T10:00:25.000Z", 151_000)

		// With the intermediate count missing, the last turn still accounts
		// for 200k input. The other 150k cannot trigger long-context rates.
		opts.ForRecalculation = true
		for _, tc := range []struct{ name, log string }{
			{"known last turn", combined},
			{"input derived from total and output", strings.Replace(combined, `"input_tokens":200000,`, "", 1)},
			{"output derived from total and input", strings.Replace(combined, `"output_tokens":2000,`, "", 1)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				recalculated := agent.CaptureUsage(opts)
				assert.Equal(t, got.Usage, recalculated.Usage)
				assert.Equal(t, got.UsageCost, recalculated.UsageCost)
			})
		}

		// Neither an ambiguous allocation nor a large sum across earlier
		// turns proves that an individual turn exceeded the threshold.
		last := regexp.MustCompile(`"last_token_usage":\{[^}]*\}`)
		for _, tc := range []struct{ name, log string }{
			{"no last turn", withoutCodexLastTurn(t, combined)},
			{"unknown input split", last.ReplaceAllString(combined, `"last_token_usage":{"total_tokens":79000}`)},
			{"300k input across earlier turns", last.ReplaceAllString(combined, `"last_token_usage":{"input_tokens":50000,"cached_input_tokens":40000,"output_tokens":500,"reasoning_output_tokens":100}`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				unpriced := agent.CaptureUsage(opts)
				assert.Equal(t, taskstate.UsageCaptureCaptured, unpriced.UsageCapture.Status)
				assert.Equal(t, got.Usage, unpriced.Usage)
				assert.Nil(t, unpriced.UsageCost)
				assert.Equal(t, agent.UsageCostUnknownTurnBreakdown, unpriced.UsageCostUnknownReason)
			})
		}
	})

	t.Run("deduplicates repeated token_count snapshots", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-dup.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_with_duplicate_counts.jsonl"), dest, workdir)

		collector := agent.NewUsageCollector()
		opts := agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			Env:       map[string]string{"CODEX_HOME": root},
		}
		got := collector.Capture(opts)

		require.NotNil(t, got.Usage)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 22_000, CachedInputTokens: 16_000, OutputTokens: 900, ReasoningOutputTokens: 200, TotalTokens: 22_900,
		}, got.Usage)
		// Non-read 6k @ $12.50 = 75k; cached 16k @ $1 = 16k; out 900 @ $50 = 45k => 136_000
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, int64(136_000), got.UsageCost.AmountMicroUSD)

		// Without cumulative counts these could be four distinct turns or
		// two turns reported twice. Neither interpretation is safe to persist.
		raw, err := os.ReadFile(dest)
		require.NoError(t, err)
		lastOnly := regexp.MustCompile(`"total_token_usage":\{[^}]*\},`).ReplaceAllString(string(raw), "")
		require.NotContains(t, lastOnly, "total_token_usage")
		require.NoError(t, os.WriteFile(dest, []byte(lastOnly), 0o600))
		assert.Equal(t, taskstate.UsageCaptureCaptured, collector.Capture(opts).UsageCapture.Status)
		opts.ForRecalculation = true
		partial, _, found := strings.Cut(lastOnly, `{"timestamp":"2026-10-01T10:00:21`)
		require.True(t, found)
		first, rest, found := strings.Cut(partial, "T10:00:11")
		require.True(t, found)
		partial = first + "T10:00:11" + strings.Replace(rest, `"reasoning_output_tokens":100,`, "", 1)
		distinct := regexp.MustCompile(`(?m)^.*T10:00:(11|21)\.000Z.*$`).ReplaceAllString(lastOnly, "")
		missingOutput := strings.Replace(distinct, `"output_tokens":400,`, "", 1)
		const secondReport = `{"input_tokens":12000,"cached_input_tokens":10000,"output_tokens":400,"reasoning_output_tokens":100,"total_tokens":12400}`
		require.Contains(t, distinct, secondReport)
		for _, tc := range []struct{ name, log string }{
			{"identical last-only reports", lastOnly},
			{"repeat omits reasoning output", partial},
			{"missing output and total", strings.Replace(missingOutput, `,"total_tokens":12400`, "", 1)},
			{"only a zero output counter", strings.Replace(distinct, secondReport, `{"output_tokens":0}`, 1)},
			{"explicit zero conflicts with measured input and output", strings.Replace(distinct, `"total_tokens":12400`, `"total_tokens":0`, 1)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				ambiguous := collector.Capture(opts)
				assert.Equal(t, taskstate.UsageCaptureUnknown, ambiguous.UsageCapture.Status)
				assert.Nil(t, ambiguous.Usage)
				assert.Nil(t, ambiguous.UsageCost)
			})
		}

		// Two of input, output and total determine the third.
		for _, tc := range []struct{ name, log string }{
			{"distinct last-only reports", distinct},
			{"empty usage notification", distinct + "\n" + `{"timestamp":"2026-10-01T10:00:22Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{}}}}`},
			{"derive output", missingOutput},
			{"derive input", strings.Replace(distinct, `"input_tokens":12000,`, "", 1)},
			{"derive total", strings.Replace(distinct, `,"total_tokens":12400`, "", 1)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				recalculated := collector.Capture(opts)
				assert.Equal(t, got.Usage, recalculated.Usage)
				assert.Equal(t, got.UsageCost, recalculated.UsageCost)
			})
		}
	})

	t.Run("applies long-context multiplier only to turns above 272k", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-long.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_long_context_turn.jsonl"), dest, workdir)

		opts := agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			Env:       map[string]string{"CODEX_HOME": root},
		}
		got := agent.CaptureUsage(opts)

		require.NotNil(t, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, 400_000, got.Usage.InputTokens)
		// Turn 1 (100k <= 272k): 20k @ $12.50 (250k) + 80k @ $1 (80k) + 1k @ $50 (50k) = 380_000
		// Turn 2 (300k > 272k):  20k @ $25 (500k) + 280k @ $2 (560k) + 2k @ $75 (150k) = 1_210_000
		// Total = 1_590_000 micro-USD
		assert.Equal(t, int64(1_590_000), got.UsageCost.AmountMicroUSD)
		assert.Contains(t, got.UsageCost.Notes, "Long-context")

		// Here it is the known last turn itself that exceeds 272k.
		combined := withoutIntermediateCodexCount(t, dest)
		require.NoError(t, os.WriteFile(dest, []byte(combined), 0o600))
		opts.ForRecalculation = true
		recalculated := agent.CaptureUsage(opts)
		assert.Equal(t, got.Usage, recalculated.Usage)
		assert.Equal(t, got.UsageCost, recalculated.UsageCost)
	})

	t.Run("uses ordinary input rate below 1024-token cache minimum", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-short.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_short_under_1024.jsonl"), dest, workdir)

		opts := agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt:      time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 10, 1, 10, 0, 10, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
		}
		got := agent.CaptureUsage(opts)

		require.NotNil(t, got.UsageCost)
		// 800 @ $10 (8_000) + 200 @ $50 (10_000) = 18_000 micro-USD
		assert.Equal(t, int64(18_000), got.UsageCost.AmountMicroUSD)
		assert.NotContains(t, got.UsageCost.Notes, "30m cache-write rate")

		// Two 800-input turns cost the same whether the intermediate
		// notification is present or the last-turn counters establish the split.
		opts.ForRecalculation = true
		opts.ObservedExitAt = opts.StartedAt.Add(20 * time.Second)
		separate := agent.CaptureUsage(opts)
		require.NotNil(t, separate.UsageCost)
		assert.Equal(t, int64(36_000), separate.UsageCost.AmountMicroUSD)
		combined := withoutIntermediateCodexCount(t, dest)
		require.NoError(t, os.WriteFile(dest, []byte(combined), 0o600))
		assert.Equal(t, separate.UsageCost, agent.CaptureUsage(opts).UsageCost)

		// Neither the sum alone nor a known third turn establishes whether
		// either of the first two turns qualified for a cache-write surcharge.
		twoTurns, _, found := strings.Cut(combined, `{"timestamp":"2026-10-01T10:00:25`)
		require.True(t, found)
		onlyThirdCount := regexp.MustCompile(`(?m)^.*T10:00:20\.000Z.*\n`).ReplaceAllString(combined, "")
		opts.ObservedExitAt = time.Time{}

		// The same cumulative writes can mean one measured turn plus one
		// unmeasured turn, or two turns with measured writes.
		withWrites := strings.NewReplacer(
			`"input_tokens":1600`, `"input_tokens":4096,"cache_write_input_tokens":2048`,
			`"total_tokens":2000`, `"total_tokens":4496`,
			`"input_tokens":800`, `"input_tokens":2048,"cache_write_input_tokens":0`,
			`"total_tokens":1000`, `"total_tokens":2248`,
		).Replace(twoTurns)
		unsplit := withoutCodexLastTurn(t, withWrites)
		for _, tc := range []struct {
			name, log string
			cost      int64
		}{
			{"one unmeasured turn", withWrites, 71_200},
			{"two measured turns", strings.Replace(withWrites, `"cache_write_input_tokens":0`, `"cache_write_input_tokens":1024`, 1), 66_080},
			// Only 512 input tokens remain outside the measured writes.
			{"no room for another surcharge", strings.Replace(unsplit, `"cache_write_input_tokens":2048`, `"cache_write_input_tokens":3584`, 1), 69_920},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				priced := agent.CaptureUsage(opts)
				require.NotNil(t, priced.UsageCost)
				assert.Equal(t, tc.cost, priced.UsageCost.AmountMicroUSD)
			})
		}

		for _, tc := range []struct {
			name, log string
			total     int
		}{
			{"two unsplit turns", withoutCodexLastTurn(t, twoTurns), 2000},
			{"unsplit positive cache writes", unsplit, 4496},
			{"unsplit remainder", onlyThirdCount, 3000},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				unpriced := agent.CaptureUsage(opts)
				require.NotNil(t, unpriced.Usage)
				assert.Equal(t, tc.total, unpriced.Usage.TotalTokens)
				assert.Nil(t, unpriced.UsageCost)
				assert.Equal(t, agent.UsageCostUnknownTurnBreakdown, unpriced.UsageCostUnknownReason)
			})
		}
	})

	t.Run("prices multi-model turns with each turn_context model", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "11", "20", "rollout-multi-model.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_multi_model_turns.jsonl"), dest, workdir)

		opts := agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC),
			Env:       map[string]string{"CODEX_HOME": root},
		}
		got := agent.CaptureUsage(opts)

		require.NotNil(t, got.UsageCost)
		assert.Equal(t, "gpt-6.2-astra", got.Model)
		// Turn 1 (gpt-6-astra):   4k @ $12.50 (50k) + 6k @ $1 (6k) + 500 @ $50 (25k) = 81_000
		// Turn 2 (gpt-6.2-astra): 10k @ $10 (100k) + 10k @ $0.40 (4k) + 1k @ $40 (40k) = 144_000
		// Total = 225_000 micro-USD
		assert.Equal(t, int64(225_000), got.UsageCost.AmountMicroUSD)
		require.NotNil(t, got.UsageCost.Pricing)
		assert.Equal(t, "openai", got.UsageCost.Pricing.Provider)
		assert.Equal(t, "aggregate", got.UsageCost.Pricing.Model)
		assert.Empty(t, got.UsageCost.Pricing.InputUSDPerMillionTokens)
		require.Len(t, got.UsageCost.PricingContributors, 2)
		assert.Equal(t, "gpt-6-astra", got.UsageCost.PricingContributors[0].Model)
		assert.Equal(t, "gpt-6.2-astra", got.UsageCost.PricingContributors[1].Model)
		assert.Contains(t, got.UsageCost.Notes, "multiple turn models")

		// An advancing count separates model contexts even without a last turn.
		opts.ForRecalculation = true
		raw, err := os.ReadFile(dest)
		require.NoError(t, err)
		combined := withoutIntermediateCodexCount(t, dest)
		require.NoError(t, os.WriteFile(dest, []byte(withoutCodexLastTurn(t, string(raw))), 0o600))
		assert.Equal(t, got.UsageCost, agent.CaptureUsage(opts).UsageCost)

		// Without the intermediate notification the model for the whole
		// remainder isn't known. Don't price it all at the last model's rate.
		for _, tc := range []struct{ name, log string }{
			{"known last turn", combined},
			{"no last turn", withoutCodexLastTurn(t, combined)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				unpriced := agent.CaptureUsage(opts)
				assert.Equal(t, taskstate.UsageCaptureCaptured, unpriced.UsageCapture.Status)
				require.NotNil(t, unpriced.Usage)
				assert.Equal(t, 31_500, unpriced.Usage.TotalTokens)
				assert.Nil(t, unpriced.UsageCost)
				assert.Equal(t, agent.UsageCostUnknownTurnBreakdown, unpriced.UsageCostUnknownReason)
			})
		}
	})

	t.Run("leaves session with no token_count as unknown usage", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-empty.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_no_token_count.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			Env:       map[string]string{"CODEX_HOME": root},
		})

		require.NotNil(t, got.Session)
		assert.Equal(t, "codex-no-tokens", got.Session.ID)
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 2500}, got.Timing)
		assert.Nil(t, got.Usage)
		assert.Nil(t, got.UsageCost)
		assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
		assert.Equal(t, "matching_codex_session_has_no_token_count", got.UsageCapture.Reason)
	})

	t.Run("ignores subagent rollouts with duplicate parent session_meta", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		copySessionFixture(t, filepath.Join("codex", "subagent_rollout.jsonl"),
			filepath.Join(root, "sessions", "2026", "10", "14", "rollout-subagent.jsonl"), workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 10, 14, 13, 1, 50, 0, time.UTC),
			Env:       map[string]string{"CODEX_HOME": root},
		})

		assert.Nil(t, got.Session)
		assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
		assert.Equal(t, "no_matching_codex_session", got.UsageCapture.Reason)
	})

	t.Run("slices fresh, interrupted, and resumed windows from one shared rollout", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-resumed.jsonl")
		copySessionFixture(t, filepath.Join("codex", "resumed_shared_session.jsonl"), dest, workdir)
		collector := agent.NewUsageCollector()

		// Fresh Attempt 1 (10:00 -> 10:05): turns at 10:01 + 10:02 = 25k in, 14k cached, 1200 out, 26200 total
		attempt1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 10, 1, 10, 5, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
		})
		require.NotNil(t, attempt1.Usage)
		assert.Equal(t, 25_000, attempt1.Usage.InputTokens)
		assert.Equal(t, 14_000, attempt1.Usage.CachedInputTokens)
		assert.Equal(t, 1_200, attempt1.Usage.OutputTokens)
		assert.Equal(t, 26_200, attempt1.Usage.TotalTokens)
		// 60s completed + 12s aborted, excluding the gap. The overlapping
		// shell and MCP calls cover [9.750s, 25s), not the later log writes.
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 72000, ToolMillis: 15250}, attempt1.Timing)
		require.NotNil(t, attempt1.UsageCost)

		// Interrupted Attempt 1 (no ObservedExitAt, bounded by UpperBoundAt = 10:10): same 25k!
		interrupted := agent.UsageCaptureOptions{
			Harness:      "codex",
			ExecutionDir: workdir,
			StartedAt:    time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			UpperBoundAt: time.Date(2026, 10, 1, 10, 10, 0, 0, time.UTC),
			Env:          map[string]string{"CODEX_HOME": root},
		}
		bounded := collector.Capture(interrupted)
		assert.Equal(t, attempt1.Usage, bounded.Usage)
		assert.Equal(t, attempt1.Timing, bounded.Timing)

		// Resumed Attempt 2 (10:10 -> 10:15): only 10:11 turn (10:12 is duplicate, 10:25 is after exit)
		resume := agent.UsageCaptureOptions{
			Harness:        "codex",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 10, 1, 10, 10, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 10, 1, 10, 15, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
			Launch: &taskstate.AgentLaunch{
				Mode:          taskstate.AgentLaunchResumed,
				SourceSession: attempt1.Session,
			},
		}
		attempt2 := collector.Capture(resume)
		require.NotNil(t, attempt2.Usage)
		assert.Equal(t, taskstate.UsageCaptureCaptured, attempt2.UsageCapture.Status)
		assert.Equal(t, "matched_resumed_codex_session", attempt2.UsageCapture.Reason)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 20_000, CachedInputTokens: 16_000, OutputTokens: 800, ReasoningOutputTokens: 200, TotalTokens: 20_800,
		}, attempt2.Usage)
		// 4k non-read @ $12.50 (50k) + 16k cached @ $1 (16k) + 800 out @ $50 (40k) = 106_000
		require.NotNil(t, attempt2.UsageCost)
		assert.Equal(t, int64(106_000), attempt2.UsageCost.AmountMicroUSD)
		// The question spans [8s, 17s), but the edit works until 10s.
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 54000, ToolMillis: 7000}, attempt2.Timing)

		raw, err := os.ReadFile(dest)
		require.NoError(t, err)
		rollout := string(raw)
		replace := func(field, replacement string) string { return strings.Replace(rollout, field, replacement, 1) }
		// A delayed notification from the first execution does not own the
		// child. A running receiver on the new turn does, even without a spawn.
		const send = `"type":"CollabAgentToolCall","id":"send","tool":"send_input","status":"completed","sender_thread_id":"codex-resumed","receiver_thread_ids":["prior-child"],"agents_states":{"prior-child":"running"}`
		sent := replace(`"type":"FileChange","id":"edit"`, send)
		require.NoError(t, os.WriteFile(dest, []byte(sent), 0o600))
		missing := collector.Capture(resume)
		assert.Nil(t, missing.Timing)
		assert.Equal(t, attempt2.Usage, missing.Usage)
		assert.Equal(t, attempt2.UsageCost, missing.UsageCost)

		// A completed state can describe old work and carry a final message.
		idle := strings.Replace(sent, `"running"`, `{"completed":"done"}`, 1)
		require.NoError(t, os.WriteFile(dest, []byte(idle), 0o600))
		assert.Equal(t, attempt2.Timing, collector.Capture(resume).Timing)

		const secondStart = `{"timestamp":"2026-10-01T10:01:50Z","type":"event_msg","payload":{"type":"task_started","turn_id":"second"}}`
		const clientSearch = `{"timestamp":"2026-10-01T10:01:54Z","type":"response_item","payload":{"type":"tool_search_call","call_id":"find","execution":"client"}}
{"timestamp":"2026-10-01T10:01:55Z","type":"response_item","payload":{"type":"tool_search_output","call_id":"find","execution":"client","tools":[]}}`
		// Keep the second token increment, but only one record identifying
		// its turn. The first turn's measured bounds cannot cover it.
		withoutBounds := func(record string) string {
			log := replace(secondStart, `{"timestamp":"2026-10-01T10:01:50Z",`+record+`}`)
			return strings.Replace(log, `"type":"turn_aborted"`, `"type":"error"`, 1)
		}
		for _, tc := range []struct{ name, damaged string }{
			{"invalid tool duration", replace(`"nanos":250000000`, `"nanos":-1`)},
			{"unmeasured tool", replace(`"duration":{"secs":10,"nanos":0}`, `"status":"completed"`)},
			{"unmatched output", replace(`"call_id":"shell","output"`, `"call_id":"other","output"`)},
			{"unmeasured client search", replace(secondStart, secondStart+"\n"+clientSearch)},
			{"missing active child", replace(secondStart, secondStart+`
{"timestamp":"2026-10-01T10:01:52Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"second","item":{"type":"SubAgentActivity","kind":"completed","agent_thread_id":"missing"}}}`)},
			{"abort without measured start", replace(secondStart, "")},
			{"unbounded turn context", withoutBounds(`"type":"turn_context","payload":{"turn_id":"second","model":"gpt-6-astra"}`)},
			{"unbounded assistant turn", withoutBounds(`"type":"event_msg","payload":{"type":"item_completed","turn_id":"second","item":{"type":"AgentMessage","id":"second-reply"}}`)},
			{"unbounded response usage", withoutBounds(`"type":"token_usage_record","payload":{"turn_id":"second","response_id":"second-reply"}`)},
			// The next launch closes an unfinished prior turn without timing it.
			{"unfinished until resume", replace("10:02:02Z", "10:10:00Z")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.damaged), 0o600))
				partial := collector.Capture(interrupted)
				assert.Nil(t, partial.Timing)
				assert.Equal(t, attempt1.Usage, partial.Usage)
				assert.Equal(t, attempt1.UsageCost, partial.UsageCost)
				assert.Equal(t, attempt2.Timing, collector.Capture(resume).Timing)
			})
		}

		// An undated turn cannot be assigned across the interruption boundary.
		undated := strings.Replace(rollout, "2026-10-01T10:02:00.000Z", "invalid", 1)
		require.NoError(t, os.WriteFile(dest, []byte(undated), 0o600))
		assert.Equal(t, taskstate.UsageCaptureCaptured, collector.Capture(interrupted).UsageCapture.Status)
		interrupted.ForRecalculation = true
		unplaced := collector.Capture(interrupted)
		assert.Equal(t, taskstate.UsageCaptureUnknown, unplaced.UsageCapture.Status)
		assert.Contains(t, unplaced.UsageCapture.Reason, "timestamp")
		assert.Nil(t, unplaced.Usage)
		assert.Nil(t, unplaced.UsageCost)

		// A last-turn count cannot establish the cumulative counters needed
		// by the next snapshot, even if its own usage is readable.
		const snapshot = `"total_token_usage":{"input_tokens":25000,"cached_input_tokens":14000,"output_tokens":1200,"reasoning_output_tokens":300,"total_tokens":26200},`
		const firstResumed = `"total_token_usage":{"input_tokens":45000,"cached_input_tokens":30000,"output_tokens":2000,"reasoning_output_tokens":500,"total_tokens":47000},`
		require.Contains(t, rollout, snapshot)
		require.Equal(t, 2, strings.Count(rollout, firstResumed))
		repeatIndex := strings.LastIndex(rollout, firstResumed)
		lastOnlyRepeat := rollout[:repeatIndex] + rollout[repeatIndex+len(firstResumed):]
		damaged := strings.Replace(rollout, `"input_tokens":25000`, `"input_tokens":"invalid"`, 1)
		require.NoError(t, os.WriteFile(dest, []byte(damaged), 0o600))
		ordinary := collector.Capture(resume)
		require.NotNil(t, ordinary.Usage)
		assert.Equal(t, taskstate.UsageCaptureCaptured, ordinary.UsageCapture.Status)

		const repeat = `{"timestamp":"2026-10-01T10:03:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":26200}}}}`
		const resumeStart = `{"timestamp":"2026-10-01T10:10`
		disputed := strings.Replace(repeat, `"total_tokens":26200`, `"total_tokens":26200,"cached_input_tokens":15000`, 1)
		require.Contains(t, rollout, resumeStart)
		baseline := regexp.MustCompile(`(?m)^.*T10:02:00\.000Z.*$`).FindString(rollout)
		require.Contains(t, baseline, snapshot)
		fallback := strings.Replace(baseline, snapshot, "", 1)
		fullRepeat := strings.Replace(baseline, `"cached_input_tokens":14000`, `"cached_input_tokens":15000`, 1)
		afterGap := strings.Replace(fallback, "T10:02:00", "T10:02:30", 1) + "\n" +
			strings.Replace(fullRepeat, "T10:02:00", "T10:03:00", 1)
		resume.ForRecalculation = true
		for _, tc := range []struct{ name, log string }{
			{"malformed snapshot", damaged},
			{"total-only repeat after damage", strings.Replace(damaged, resumeStart, repeat+"\n"+resumeStart, 1)},
			{"advancing total without details", strings.Replace(rollout, snapshot, `"total_token_usage":{"total_tokens":26200},`, 1)},
			{"last turn without snapshot", strings.Replace(rollout, snapshot, "", 1)},
			{"missing cached input alone", strings.Replace(rollout, `"cached_input_tokens":14000,`, "", 1)},
			{"conflicting cached input at baseline", strings.Replace(rollout, resumeStart, disputed+"\n"+resumeStart, 1)},
			{"conflicting baseline after last-only record", strings.Replace(rollout, resumeStart, afterGap+"\n"+resumeStart, 1)},
			{"last turn then cumulative repeat during resume", strings.Replace(rollout, firstResumed, "", 1)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				unreliable := collector.Capture(resume)
				assert.Equal(t, taskstate.UsageCaptureUnknown, unreliable.UsageCapture.Status)
				assert.Contains(t, unreliable.UsageCapture.Reason, "baseline")
				assert.Nil(t, unreliable.Usage)
				assert.Nil(t, unreliable.UsageCost)
			})
		}

		// The complete 10:02 snapshot repairs damage at 10:01. A later
		// total-only repeat of 26,200 must not discard those details.
		recovered := strings.Replace(rollout, `"input_tokens":10000`, `"input_tokens":"invalid"`, 1)
		require.NotEqual(t, rollout, recovered)
		recovered = strings.Replace(recovered, resumeStart, repeat+"\n"+resumeStart, 1)

		// The same conflict at 10:01 is superseded by the complete 10:02 snapshot.
		const earlyRepeat = `{"timestamp":"2026-10-01T10:01:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":10500,"cached_input_tokens":5000}}}}`
		const secondTurn = `{"timestamp":"2026-10-01T10:02`
		require.Contains(t, rollout, secondTurn)

		// The 10:12 repeat can complete the 10:11 snapshot, but must not
		// add a second turn or price the input twice.
		withoutCache := strings.Replace(rollout, `"cached_input_tokens":30000,`, "", 1)
		const lastTurn = `"last_token_usage":{"input_tokens":20000,"cached_input_tokens":16000,"output_tokens":800,"reasoning_output_tokens":200,"total_tokens":20800}`
		const halfTurn = `"last_token_usage":{"input_tokens":10000,"cached_input_tokens":8000,"output_tokens":400,"reasoning_output_tokens":100,"total_tokens":10400}`
		require.Equal(t, 2, strings.Count(rollout, lastTurn))
		multiTurn := strings.ReplaceAll(rollout, lastTurn, halfTurn)
		for _, tc := range []struct{ name, log string }{
			{"restored baseline with partial repeat", recovered},
			{"complete snapshot after disputed baseline", strings.Replace(rollout, secondTurn, earlyRepeat+"\n"+secondTurn, 1)},
			{"resumed snapshot without total", strings.Replace(rollout, `,"total_tokens":47000`, "", 1)},
			{"resumed snapshot without cached input", withoutCache},
			{"last turn accounts for part of the increment", multiTurn},
			{"short single-model increment without last turn", withoutCodexLastTurn(t, rollout)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				recalculated := collector.Capture(resume)
				assert.Equal(t, attempt2.Usage, recalculated.Usage)
				assert.Equal(t, attempt2.UsageCost, recalculated.UsageCost)
			})
		}

		// Repeating the baseline between model contexts doesn't assign any
		// of the upcoming increase to either model.
		const changeModel = `{"timestamp":"2026-10-01T10:10:35Z","type":"turn_context","payload":{"model":"gpt-5.6-sol"}}`
		const increase = `{"timestamp":"2026-10-01T10:11`
		baselineRepeat := strings.Replace(baseline, "T10:02:00", "T10:10:06", 1)
		interleaved := strings.Replace(multiTurn, increase, baselineRepeat+"\n"+changeModel+"\n"+increase, 1)
		for _, tc := range []struct{ name, log string }{
			{"model change across baseline repeat with last turn", interleaved},
			{"model change across baseline repeat without last turn", withoutCodexLastTurn(t, interleaved)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				unpriced := collector.Capture(resume)
				assert.Equal(t, taskstate.UsageCaptureCaptured, unpriced.UsageCapture.Status)
				assert.Equal(t, attempt2.Usage, unpriced.Usage)
				assert.Nil(t, unpriced.UsageCost)
				assert.Equal(t, agent.UsageCostUnknownTurnBreakdown, unpriced.UsageCostUnknownReason)
			})
		}

		// The two cumulative counts can agree and still imply an impossible
		// delta or leave too many cached tokens for the earlier turns.
		badSplit := strings.ReplaceAll(multiTurn, `"cached_input_tokens":8000`, `"cached_input_tokens":5000`)
		for _, tc := range []struct{ name, log string }{
			{"cached delta exceeds input", strings.ReplaceAll(rollout, `"cached_input_tokens":30000`, `"cached_input_tokens":35000`)},
			{"cumulative snapshot then last-only repeat", lastOnlyRepeat},
			{"repeat after exit", strings.Replace(withoutCache, "T10:12:00", "T10:16:00", 1)},
			{"conflicting cached input", strings.Replace(rollout, `"cached_input_tokens":30000`, `"cached_input_tokens":29000`, 1)},
			{"last turn exceeds cached delta", strings.ReplaceAll(rollout, `"cached_input_tokens":30000`, `"cached_input_tokens":29000`)},
			{"repeat changes last turn only", strings.Replace(rollout, `"cached_input_tokens":16000`, `"cached_input_tokens":15000`, 1)},
			{"last turn leaves more cached tokens than remaining input", badSplit},
			{"same conflict with inferred input", strings.ReplaceAll(badSplit, `"input_tokens":10000,"cached_input_tokens":5000`, `"cached_input_tokens":5000`)},
			{"inferred output exceeds the increment", strings.ReplaceAll(multiTurn, `"output_tokens":400,"reasoning_output_tokens":100,"total_tokens":10400`, `"total_tokens":11000`)},
			{"no feasible input even with unknown output", strings.ReplaceAll(badSplit, `"input_tokens":10000,"cached_input_tokens":5000,"output_tokens":400,`, `"cached_input_tokens":5000,`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, os.WriteFile(dest, []byte(tc.log), 0o600))
				unreliable := collector.Capture(resume)
				assert.Equal(t, taskstate.UsageCaptureUnknown, unreliable.UsageCapture.Status)
				assert.Nil(t, unreliable.Usage)
				assert.Nil(t, unreliable.UsageCost)
			})
		}
	})

	t.Run("tolerates truncated trailing JSON line from interrupted run", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-truncated.jsonl")
		copySessionFixture(t, filepath.Join("codex", "truncated_trailing_line.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:      "codex",
			ExecutionDir: workdir,
			StartedAt:    time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			Env:          map[string]string{"CODEX_HOME": root},
		})

		require.NotNil(t, got.Usage)
		assert.Equal(t, 10_500, got.Usage.TotalTokens)
		// The second turn's command at [12.5s, 13.5s) precedes its start
		// write at 15s. Even the first turn's 12.8s end write was late:
		// both ten-second turns must fit in order, not overlap.
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 20000, ToolMillis: 1000}, got.Timing)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
		require.NotNil(t, got.UsageCost)
	})

	t.Run("rolls up nested subagents under their own models and slices resumed windows without double-counting", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
		require.NoError(t, os.MkdirAll(workdir, 0o755))
		dayDir := filepath.Join(root, "sessions", "2026", "11", "20")

		parentPath := filepath.Join(dayDir, "rollout-parent.jsonl")
		child1Path := filepath.Join(dayDir, "rollout-sub-1.jsonl")
		grandchildPath := filepath.Join(dayDir, "rollout-sub-1-a.jsonl")
		child2Path := filepath.Join(dayDir, "rollout-sub-2.jsonl")
		copySessionFixture(t, filepath.Join("codex", "parent_with_subagents.jsonl"), parentPath, workdir)
		copySessionFixture(t, filepath.Join("codex", "subagent_child_attempt1.jsonl"), child1Path, workdir)
		copySessionFixture(t, filepath.Join("codex", "subagent_child_attempt2.jsonl"), child2Path, workdir)

		// Unrelated subagent in the same directory and time window must NOT be rolled up.
		unrelatedPath := filepath.Join(dayDir, "rollout-unrelated-sub.jsonl")
		unrelated := `{"timestamp":"2026-11-20T10:01:20.000Z","type":"session_meta","payload":{"id":"codex-sub-unrelated","timestamp":"2026-11-20T10:01:20.000Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"other-parent","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-11-20T10:01:21.000Z","type":"turn_context","payload":{"model":"gpt-6.2-astra"}}
{"timestamp":"2026-11-20T10:01:25.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":99999,"cached_input_tokens":0,"output_tokens":9999,"total_tokens":109998}}}}
`
		require.NoError(t, os.WriteFile(unrelatedPath, []byte(unrelated), 0o600))

		collector := agent.NewUsageCollector()

		// The child names a successfully spawned grandchild before its log is available.
		fresh := agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6.2-astra",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 11, 20, 10, 5, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
		}
		partial := agent.CaptureUsage(fresh)
		assert.Nil(t, partial.Timing)
		require.NotNil(t, partial.Usage)
		assert.Equal(t, 32_000, partial.Usage.TotalTokens)
		require.NotNil(t, partial.UsageCost)
		assert.Equal(t, int64(134_100), partial.UsageCost.AmountMicroUSD)

		copySessionFixture(t, filepath.Join("codex", "subagent_grandchild_attempt1.jsonl"), grandchildPath, workdir)
		attempt1 := collector.Capture(fresh)
		require.NotNil(t, attempt1.Session)
		// The child rewrites inherited instructions and records its own
		// history boundary. The grandchild still relies on replay matching.
		// The three turns cover [2s, 121s); the wait, MCP and command
		// overlap across threads to cover [75s, 115s). The parent is still
		// working during the child's operator wait at [72s, 82s).
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 119000, ToolMillis: 40000}, attempt1.Timing)
		assert.Equal(t, "codex-parent-root", attempt1.Session.ID)
		assert.Equal(t, parentPath, attempt1.Session.LogPath)
		assert.Equal(t, "gpt-6.2-astra", attempt1.Model, "parent observed model must not be overwritten by lighter subagents")
		assert.Equal(t, taskstate.UsageCaptureCaptured, attempt1.UsageCapture.Status)
		assert.Equal(t, "matched_codex_session", attempt1.UsageCapture.Reason)
		assert.Equal(t, 1, attempt1.UsageCapture.CandidateCount, "subagents must stay excluded from top-level matching")
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 38_000, CachedInputTokens: 20_000, OutputTokens: 3_000, ReasoningOutputTokens: 300, TotalTokens: 41_000,
		}, attempt1.Usage)
		require.NotNil(t, attempt1.UsageCost)
		// Parent (gpt-6.2-astra): 8k*$10 + 12k*$0.40 + 1k*$40 = 124_800
		// Child 1 (gpt-5.4-mini): 6k*$0.75 + 4k*$0.075 + 1k*$4.50 = 9_300
		// Grandchild 1a (gpt-5.6-luna 2026-07-30): 4k*$0.25 + 4k*$0.02 + 1k*$1.20 = 2_280
		// Total = 136_380 micro-USD.
		assert.Equal(t, int64(136_380), attempt1.UsageCost.AmountMicroUSD)
		require.NotNil(t, attempt1.UsageCost.Pricing)
		assert.Equal(t, "openai", attempt1.UsageCost.Pricing.Provider)
		assert.Equal(t, "aggregate", attempt1.UsageCost.Pricing.Model)
		require.Len(t, attempt1.UsageCost.PricingContributors, 3)
		assert.Equal(t, "gpt-6.2-astra", attempt1.UsageCost.PricingContributors[0].Model)
		assert.Equal(t, "gpt-5.4-mini", attempt1.UsageCost.PricingContributors[1].Model)
		assert.Equal(t, "gpt-5.6-luna", attempt1.UsageCost.PricingContributors[2].Model)
		assert.Equal(t, "2026-07-30", attempt1.UsageCost.PricingContributors[2].EffectiveDate)

		// Interrupted Attempt 1 via direct SessionPath with UpperBoundAt=10:10 matches Attempt 1 exactly.
		interrupted1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:      "codex",
			Model:        "gpt-6.2-astra",
			ExecutionDir: workdir,
			SessionPath:  parentPath,
			StartedAt:    time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC),
			UpperBoundAt: time.Date(2026, 11, 20, 10, 10, 0, 0, time.UTC),
			Env:          map[string]string{"CODEX_HOME": root},
		})
		assert.Equal(t, attempt1.Usage, interrupted1.Usage)
		require.NotNil(t, interrupted1.UsageCost)
		assert.Equal(t, attempt1.UsageCost.AmountMicroUSD, interrupted1.UsageCost.AmountMicroUSD)

		// Resumed Attempt 2 (10:10 -> 10:15): parent turn 2 + child1 turn 2 delta + child2 turn 1 only.
		attempt2 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6.2-astra",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 11, 20, 10, 10, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 11, 20, 10, 15, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
			Launch: &taskstate.AgentLaunch{
				Mode:          taskstate.AgentLaunchResumed,
				SourceSession: attempt1.Session,
			},
		})
		require.NotNil(t, attempt2.Session)
		assert.Equal(t, "codex-parent-root", attempt2.Session.ID)
		assert.Equal(t, parentPath, attempt2.Session.LogPath)
		assert.Equal(t, "gpt-6.2-astra", attempt2.Model)
		assert.Equal(t, taskstate.UsageCaptureCaptured, attempt2.UsageCapture.Status)
		assert.Equal(t, "matched_resumed_codex_session", attempt2.UsageCapture.Reason)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 28_000, CachedInputTokens: 20_000, OutputTokens: 1_900, ReasoningOutputTokens: 300, TotalTokens: 29_900,
		}, attempt2.Usage)
		require.NotNil(t, attempt2.UsageCost)
		// Parent turn 2 (gpt-6.2-astra): 2k*$10 + 8k*$0.40 + 500*$40 = 43_200
		// Child 1 turn 2 delta (gpt-5.4-mini): 2k*$0.75 + 4k*$0.075 + 400*$4.50 = 3_600
		// Child 2 turn 1 (gpt-6.2-sol): 4k*$2.50 + 8k*$0.10 + 1k*$10 = 20_800
		// Total = 67_600 micro-USD.
		assert.Equal(t, int64(67_600), attempt2.UsageCost.AmountMicroUSD)
		require.Len(t, attempt2.UsageCost.PricingContributors, 3)
		assert.Equal(t, "gpt-6.2-astra", attempt2.UsageCost.PricingContributors[0].Model)
		assert.Equal(t, "gpt-5.4-mini", attempt2.UsageCost.PricingContributors[1].Model)
		assert.Equal(t, "gpt-6.2-sol", attempt2.UsageCost.PricingContributors[2].Model)

		// Direct capture against a subagent rollout is rejected.
		directSub := collector.Capture(agent.UsageCaptureOptions{
			Harness:      "codex",
			ExecutionDir: workdir,
			SessionPath:  child1Path,
			StartedAt:    time.Date(2026, 11, 20, 10, 1, 0, 0, time.UTC),
			Env:          map[string]string{"CODEX_HOME": root},
		})
		assert.Nil(t, directSub.Usage)
		assert.Equal(t, taskstate.UsageCaptureUnknown, directSub.UsageCapture.Status)
		assert.Equal(t, "codex_session_is_subagent", directSub.UsageCapture.Reason)

		// Forked edge cases: same-model fork, replay-only fork (0 child turns),
		// LastNTurns fork (no copied session_meta or forked_from_id), and a
		// non-forked child whose first turn coincidentally matches parent counts.
		forkRoot := testutil.CanonicalTempDir(t)
		forkDayDir := filepath.Join(forkRoot, "sessions", "2026", "11", "20")
		require.NoError(t, os.MkdirAll(forkDayDir, 0o755))

		forkParent := `{"timestamp":"2026-11-20T10:00:01.000Z","type":"session_meta","payload":{"id":"codex-fork-parent","timestamp":"2026-11-20T10:00:01.000Z","cwd":` + strconv.Quote(workdir) + `,"source":"cli","thread_source":"user"}}
{"timestamp":"2026-11-20T10:00:02.000Z","type":"turn_context","payload":{"turn_id":"pt1","model":"gpt-6.2-astra"}}
{"timestamp":"2026-11-20T10:00:03.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"root prompt"}]}}
{"timestamp":"2026-11-20T10:00:10.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200},"last_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(forkDayDir, "parent.jsonl"), []byte(forkParent), 0o600))

		sameModelFork := `{"timestamp":"2026-11-20T10:00:15.000Z","type":"session_meta","payload":{"id":"codex-fork-same-model","forked_from_id":"codex-fork-parent","timestamp":"2026-11-20T10:00:15.000Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-fork-parent","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-11-20T10:00:15.001Z","type":"session_meta","payload":{"id":"codex-fork-parent","timestamp":"2026-11-20T10:00:01.000Z","cwd":` + strconv.Quote(workdir) + `,"source":"cli","thread_source":"user"}}
{"timestamp":"2026-11-20T10:00:15.002Z","type":"turn_context","payload":{"turn_id":"pt1","model":"gpt-6.2-astra"}}
{"timestamp":"2026-11-20T10:00:15.003Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"root prompt"}]}}
{"timestamp":"2026-11-20T10:00:15.004Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200},"last_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200}}}}
{"timestamp":"2026-11-20T10:00:15.500Z","type":"turn_context","payload":{"turn_id":"ct1","model":"gpt-6.2-astra"}}
{"timestamp":"2026-11-20T10:00:20.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":5000,"cached_input_tokens":0,"output_tokens":300,"total_tokens":5300},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":0,"output_tokens":100,"total_tokens":1100}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(forkDayDir, "sub-same-model.jsonl"), []byte(sameModelFork), 0o600))

		replayOnlyFork := `{"timestamp":"2026-11-20T10:00:16.000Z","type":"session_meta","payload":{"id":"codex-fork-replay-only","forked_from_id":"codex-fork-parent","timestamp":"2026-11-20T10:00:16.000Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-fork-parent","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-11-20T10:00:16.001Z","type":"session_meta","payload":{"id":"codex-fork-parent","timestamp":"2026-11-20T10:00:01.000Z","cwd":` + strconv.Quote(workdir) + `,"source":"cli","thread_source":"user"}}
{"timestamp":"2026-11-20T10:00:16.002Z","type":"turn_context","payload":{"turn_id":"pt1","model":"gpt-6.2-astra"}}
{"timestamp":"2026-11-20T10:00:16.003Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200},"last_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(forkDayDir, "sub-replay-only.jsonl"), []byte(replayOnlyFork), 0o600))

		lastNFork := `{"timestamp":"2026-11-20T10:00:17.000Z","type":"session_meta","payload":{"id":"codex-fork-last-n","timestamp":"2026-11-20T10:00:17.000Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-fork-parent","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-11-20T10:00:17.001Z","type":"response_item","payload":{"content":[{"text":"root prompt","type":"input_text"}],"role":"user","type":"message"}}
{"timestamp":"2026-11-20T10:00:17.002Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200},"last_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200}}}}
{"timestamp":"2026-11-20T10:00:17.500Z","type":"turn_context","payload":{"turn_id":"ct3","model":"gpt-5.4-mini"}}
{"timestamp":"2026-11-20T10:00:25.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":6000,"cached_input_tokens":0,"output_tokens":400,"total_tokens":6400},"last_token_usage":{"input_tokens":2000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":2200}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(forkDayDir, "sub-last-n.jsonl"), []byte(lastNFork), 0o600))

		nonForkIdentical := `{"timestamp":"2026-11-20T10:00:18.000Z","type":"session_meta","payload":{"id":"codex-nonfork-identical","timestamp":"2026-11-20T10:00:18.000Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-fork-parent","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-11-20T10:00:18.500Z","type":"turn_context","payload":{"model":"gpt-6.2-astra"}}
{"timestamp":"2026-11-20T10:00:26.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200},"last_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(forkDayDir, "sub-nonfork-identical.jsonl"), []byte(nonForkIdentical), 0o600))

		forkCaptured := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6.2-astra",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 11, 20, 10, 5, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": forkRoot},
		})
		require.NotNil(t, forkCaptured.Usage)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 11_000, CachedInputTokens: 0, OutputTokens: 700, TotalTokens: 11_700,
		}, forkCaptured.Usage)
		require.NotNil(t, forkCaptured.UsageCost)
		// Parent (4k @ $10 + 200 @ $40 = 48_000) +
		// same-model fork delta (1k < 1024 @ $8 + 100 @ $40 = 12_000) +
		// replay-only fork (0) +
		// LastNTurns fork delta (2k @ $0.75 + 200 @ $4.50 = 2_400) +
		// non-forked child (4k @ $10 + 200 @ $40 = 48_000) = 110_400 micro-USD.
		assert.Equal(t, int64(110_400), forkCaptured.UsageCost.AmountMicroUSD)
	})

	t.Run("rolls up cross-midnight subagent, handles cycles safely, and never prices unknown subagent model as parent", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		day1 := filepath.Join(root, "sessions", "2026", "10", "01")
		day2 := filepath.Join(root, "sessions", "2026", "10", "02")
		require.NoError(t, os.MkdirAll(day1, 0o755))
		require.NoError(t, os.MkdirAll(day2, 0o755))

		parent := `{"timestamp":"2026-10-01T23:59:01Z","type":"session_meta","payload":{"id":"codex-midnight-parent","timestamp":"2026-10-01T23:59:01Z","cwd":` + strconv.Quote(workdir) + `,"source":"cli","thread_source":"user"}}
{"timestamp":"2026-10-01T23:59:02Z","type":"turn_context","payload":{"model":"gpt-6-astra"}}
{"timestamp":"2026-10-01T23:59:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":0,"output_tokens":100,"total_tokens":2100}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(day1, "parent.jsonl"), []byte(parent), 0o600))

		// Subagent spawned after midnight on the next UTC day, plus cyclic subagent referencing back.
		subNextDay := `{"timestamp":"2026-10-02T00:01:00Z","type":"session_meta","payload":{"id":"codex-sub-nextday","timestamp":"2026-10-02T00:01:00Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-midnight-parent","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-10-02T00:01:05Z","type":"turn_context","payload":{"model":"gpt-5.4-mini"}}
{"timestamp":"2026-10-02T00:01:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(day2, "sub-nextday.jsonl"), []byte(subNextDay), 0o600))

		cycleSub := `{"timestamp":"2026-10-02T00:01:20Z","type":"session_meta","payload":{"id":"codex-midnight-parent","timestamp":"2026-10-02T00:01:20Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-sub-nextday","depth":2}}},"thread_source":"subagent"}}
{"timestamp":"2026-10-02T00:01:21Z","type":"turn_context","payload":{"model":"gpt-5.4-mini"}}
{"timestamp":"2026-10-02T00:01:25Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":0,"output_tokens":50,"total_tokens":1050}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(day2, "sub-cycle.jsonl"), []byte(cycleSub), 0o600))

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6-astra",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 10, 1, 23, 59, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 10, 2, 0, 5, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
		})
		require.NotNil(t, got.Usage)
		assert.Equal(t, 7_350, got.Usage.TotalTokens)
		require.NotNil(t, got.UsageCost)
		// Parent (gpt-6-astra): 2k*$12.50 (25_000) + 100*$50 (5_000) = 30_000
		// Subagents (gpt-5.4-mini): 5k*$0.75 (3_750) + 250*$4.50 (1_125) = 4_875
		assert.Equal(t, int64(34_875), got.UsageCost.AmountMicroUSD)

		// Subagent without any model in its own log must NOT fall back to the parent's model.
		noModelSub := `{"timestamp":"2026-10-02T00:02:00Z","type":"session_meta","payload":{"id":"codex-sub-nomodel","timestamp":"2026-10-02T00:02:00Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-midnight-parent","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-10-02T00:02:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":0,"output_tokens":100,"total_tokens":1100}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(day2, "sub-nomodel.jsonl"), []byte(noModelSub), 0o600))

		withUnknownModel := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6-astra",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 10, 1, 23, 59, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 10, 2, 0, 5, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
		})
		require.NotNil(t, withUnknownModel.Usage)
		assert.Equal(t, 8_450, withUnknownModel.Usage.TotalTokens)
		assert.Nil(t, withUnknownModel.UsageCost)
		assert.Equal(t, agent.UsageCostUnknownPricingMetadataMissing, withUnknownModel.UsageCostUnknownReason)

		// Multi-day resumed and unbounded interrupted executions traverse intermediate and later date dirs.
		wideRoot := testutil.CanonicalTempDir(t)
		sepDir := filepath.Join(wideRoot, "sessions", "2026", "09", "25")
		oct1Dir := filepath.Join(wideRoot, "sessions", "2026", "10", "01")
		oct5Dir := filepath.Join(wideRoot, "sessions", "2026", "10", "05")
		oct10Dir := filepath.Join(wideRoot, "sessions", "2026", "10", "10")
		nov1Dir := filepath.Join(wideRoot, "sessions", "2026", "11", "01")
		for _, dir := range []string{sepDir, oct1Dir, oct5Dir, oct10Dir, nov1Dir} {
			require.NoError(t, os.MkdirAll(dir, 0o755))
		}

		// Unrelated earlier-day subagent outside the root's lifetime must never be included.
		earlierSub := `{"timestamp":"2026-09-25T10:00:00Z","type":"session_meta","payload":{"id":"codex-sub-sep","timestamp":"2026-09-25T10:00:00Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"other-root","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-09-25T10:00:01Z","type":"turn_context","payload":{"model":"gpt-5.4-mini"}}
{"timestamp":"2026-09-25T10:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":99000,"cached_input_tokens":0,"output_tokens":9000,"total_tokens":108000}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(sepDir, "sub-sep.jsonl"), []byte(earlierSub), 0o600))

		// Root created Oct 1, resumed Oct 10.
		multiDayParentPath := filepath.Join(oct1Dir, "parent.jsonl")
		multiDayParent := `{"timestamp":"2026-10-01T23:59:01Z","type":"session_meta","payload":{"id":"codex-multiday-parent","timestamp":"2026-10-01T23:59:01Z","cwd":` + strconv.Quote(workdir) + `,"source":"cli","thread_source":"user"}}
{"timestamp":"2026-10-01T23:59:02Z","type":"turn_context","payload":{"model":"gpt-6-astra"}}
{"timestamp":"2026-10-01T23:59:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":0,"output_tokens":100,"total_tokens":2100}}}}
{"timestamp":"2026-10-10T09:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":6000,"cached_input_tokens":2000,"output_tokens":300,"total_tokens":6300}}}}
`
		require.NoError(t, os.WriteFile(multiDayParentPath, []byte(multiDayParent), 0o600))

		// Child A created Oct 5 (strictly between Oct 1±1d and Oct 10±1d), gets a new turn on Oct 10.
		oct5Child := `{"timestamp":"2026-10-05T14:00:00Z","type":"session_meta","payload":{"id":"codex-sub-oct5","timestamp":"2026-10-05T14:00:00Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-multiday-parent","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-10-05T14:00:01Z","type":"turn_context","payload":{"model":"gpt-5.4-mini"}}
{"timestamp":"2026-10-05T14:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":200,"total_tokens":4200}}}}
{"timestamp":"2026-10-10T09:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":6000,"cached_input_tokens":1000,"output_tokens":400,"total_tokens":6400}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(oct5Dir, "sub-oct5.jsonl"), []byte(oct5Child), 0o600))

		// Grandchild B spawned on Oct 10 under Oct 5 Child A (only reachable if Oct 5 header is indexed).
		oct10Grandchild := `{"timestamp":"2026-10-10T09:06:00Z","type":"session_meta","payload":{"id":"codex-sub-oct10-grandchild","timestamp":"2026-10-10T09:06:00Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-sub-oct5","depth":2}}},"thread_source":"subagent"}}
{"timestamp":"2026-10-10T09:06:01Z","type":"turn_context","payload":{"model":"gpt-5.6-luna"}}
{"timestamp":"2026-10-10T09:07:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4000,"cached_input_tokens":0,"output_tokens":500,"total_tokens":4500}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(oct10Dir, "sub-oct10-grandchild.jsonl"), []byte(oct10Grandchild), 0o600))

		// Later descendant created Nov 1 (after Oct 10 bounded resume, but included in an unbounded interrupted execution).
		novSub := `{"timestamp":"2026-11-01T10:00:00Z","type":"session_meta","payload":{"id":"codex-sub-nov","timestamp":"2026-11-01T10:00:00Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"codex-sub-oct5","depth":2}}},"thread_source":"subagent"}}
{"timestamp":"2026-11-01T10:00:01Z","type":"turn_context","payload":{"model":"gpt-5.4-mini"}}
{"timestamp":"2026-11-01T10:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":0,"output_tokens":100,"total_tokens":1100}}}}
`
		require.NoError(t, os.WriteFile(filepath.Join(nov1Dir, "sub-nov.jsonl"), []byte(novSub), 0o600))

		wideCollector := agent.NewUsageCollector()

		// Bounded resumed execution on Oct 10 discovers Oct 5 Child A's delta + Oct 10 Grandchild B,
		// excludes prior Oct 1/Oct 5 turns and excludes post-cutoff Nov 1 descendant.
		resumedMultiDay := wideCollector.Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6-astra",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 10, 10, 9, 30, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": wideRoot},
			Launch: &taskstate.AgentLaunch{
				Mode: taskstate.AgentLaunchResumed,
				SourceSession: &taskstate.AgentSession{
					ID:      "codex-multiday-parent",
					LogPath: multiDayParentPath,
				},
			},
		})
		require.NotNil(t, resumedMultiDay.Usage)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 10_000, CachedInputTokens: 3_000, OutputTokens: 900, TotalTokens: 10_900,
		}, resumedMultiDay.Usage)
		require.NotNil(t, resumedMultiDay.UsageCost)
		// Root turn 2 delta (gpt-6-astra): 2k*$12.50 (25_000) + 2k*$1 (2_000) + 200*$50 (10_000) = 37_000
		// Child A turn 2 delta (gpt-5.4-mini): 1k*$0.75 (750) + 1k*$0.075 (75) + 200*$4.50 (900) = 1_725
		// Grandchild B (gpt-5.6-luna): 4k*$0.25 (1_000) + 500*$1.20 (600) = 1_600
		// Total = 40_325 micro-USD.
		assert.Equal(t, int64(40_325), resumedMultiDay.UsageCost.AmountMicroUSD)
		require.Len(t, resumedMultiDay.UsageCost.PricingContributors, 3)
		assert.Equal(t, "gpt-6-astra", resumedMultiDay.UsageCost.PricingContributors[0].Model)
		assert.Equal(t, "gpt-5.4-mini", resumedMultiDay.UsageCost.PricingContributors[1].Model)
		assert.Equal(t, "gpt-5.6-luna", resumedMultiDay.UsageCost.PricingContributors[2].Model)

		// Bounded interrupted Attempt 1 (UpperBoundAt = Oct 10 09:00) includes Oct 1 root + Oct 5 Child A turn 1 only.
		boundedInterrupted := wideCollector.Capture(agent.UsageCaptureOptions{
			Harness:      "codex",
			Model:        "gpt-6-astra",
			ExecutionDir: workdir,
			StartedAt:    time.Date(2026, 10, 1, 23, 59, 0, 0, time.UTC),
			UpperBoundAt: time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC),
			Env:          map[string]string{"CODEX_HOME": wideRoot},
		})
		require.NotNil(t, boundedInterrupted.Usage)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 6_000, CachedInputTokens: 0, OutputTokens: 300, TotalTokens: 6_300,
		}, boundedInterrupted.Usage)
		require.NotNil(t, boundedInterrupted.UsageCost)
		// Root turn 1 (gpt-6-astra): 30_000; Child A turn 1 (gpt-5.4-mini): 4k*$0.75 (3_000) + 200*$4.50 (900) = 3_900 -> 33_900.
		assert.Equal(t, int64(33_900), boundedInterrupted.UsageCost.AmountMicroUSD)

		// Unbounded interrupted multi-day execution (no ObservedExitAt, no UpperBoundAt) traverses all
		// later existing date dirs (Oct 5, Oct 10, Nov 1) and rolls up every descendant turn.
		unboundedInterrupted := wideCollector.Capture(agent.UsageCaptureOptions{
			Harness:      "codex",
			Model:        "gpt-6-astra",
			ExecutionDir: workdir,
			StartedAt:    time.Date(2026, 10, 1, 23, 59, 0, 0, time.UTC),
			Env:          map[string]string{"CODEX_HOME": wideRoot},
		})
		require.NotNil(t, unboundedInterrupted.Usage)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 17_000, CachedInputTokens: 3_000, OutputTokens: 1_300, TotalTokens: 18_300,
		}, unboundedInterrupted.Usage)
		require.NotNil(t, unboundedInterrupted.UsageCost)
		// Root (30_000 + 37_000) + Child A (3_900 + 1_725) + Grandchild B (1_600) + Nov descendant (1_200) = 75_425.
		assert.Equal(t, int64(75_425), unboundedInterrupted.UsageCost.AmountMicroUSD)
	})
}

func TestIntegrationAdapterContractCodexUsageDisambiguatesClosestAndRejectsUnsafeAmbiguity(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	require.NoError(t, os.MkdirAll(sessionDir, 0o755))
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)

	writeCodexSessionLogAt(t, filepath.Join(sessionDir, "closest.jsonl"), workdir, "closest", startedAt.Add(time.Second))
	writeCodexSessionLogAt(t, filepath.Join(sessionDir, "other.jsonl"), workdir, "other", startedAt.Add(111*time.Second))

	got := agent.CaptureUsage(agent.UsageCaptureOptions{
		Harness: "codex", ExecutionDir: workdir, StartedAt: startedAt, Env: map[string]string{"CODEX_HOME": root},
	})
	require.NotNil(t, got.Session)
	assert.Equal(t, "closest", got.Session.ID)
	assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	assert.Equal(t, "matched_closest_codex_session", got.UsageCapture.Reason)
	assert.Equal(t, 2, got.UsageCapture.CandidateCount)

	for _, tc := range []struct {
		name    string
		offsets []time.Duration
	}{
		{name: "candidates too close together", offsets: []time.Duration{time.Second, 6 * time.Second}},
		{name: "closest candidate too far from start", offsets: []time.Duration{20 * time.Second, 110 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ambRoot := testutil.CanonicalTempDir(t)
			ambDir := filepath.Join(ambRoot, "sessions", "2026", "07", "07")
			require.NoError(t, os.MkdirAll(ambDir, 0o755))
			for idx, offset := range tc.offsets {
				writeCodexSessionLogAt(t, filepath.Join(ambDir, strconv.Itoa(idx)+".jsonl"), workdir, strconv.Itoa(idx), startedAt.Add(offset))
			}
			amb := agent.CaptureUsage(agent.UsageCaptureOptions{
				Harness: "codex", ExecutionDir: workdir, StartedAt: startedAt, Env: map[string]string{"CODEX_HOME": ambRoot},
			})
			assert.Nil(t, amb.Session)
			assert.Equal(t, taskstate.UsageCaptureAmbiguous, amb.UsageCapture.Status)
			assert.Equal(t, "multiple_matching_codex_sessions", amb.UsageCapture.Reason)
			assert.Equal(t, 2, amb.UsageCapture.CandidateCount)
		})
	}
}

func TestIntegrationAdapterContractCodexUsageMatchesCWDAndHonorsReportedCacheWrites(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	otherDir := filepath.Join(testutil.CanonicalTempDir(t), "other")
	sessionDir := filepath.Join(root, "sessions", "2026", "10", "01")
	require.NoError(t, os.MkdirAll(sessionDir, 0o755))

	writeCodexSessionLogAt(t, filepath.Join(sessionDir, "other.jsonl"), otherDir, "other", time.Date(2026, 10, 1, 10, 0, 1, 0, time.UTC))
	path := filepath.Join(sessionDir, "matching.jsonl")
	content := `{"timestamp":"2026-10-01T10:00:01Z","type":"session_meta","payload":{"id":"matching","timestamp":"2026-10-01T10:00:01Z","cwd":` + strconv.Quote(workdir) + `}}
{"timestamp":"2026-10-01T10:00:02Z","type":"turn_context","payload":{"model":"gpt-6-astra"}}
{"timestamp":"2026-10-01T10:00:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10000,"cached_input_tokens":4000,"cache_write_input_tokens":2000,"output_tokens":500,"total_tokens":10500}}}}
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	got := agent.CaptureUsage(agent.UsageCaptureOptions{
		Harness:      "codex",
		ExecutionDir: workdir,
		StartedAt:    time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
		Env:          map[string]string{"CODEX_HOME": root},
	})
	require.NotNil(t, got.Session)
	assert.Equal(t, "matching", got.Session.ID)
	require.NotNil(t, got.UsageCost)
	// 4k ordinary @ $10 (40k) + 2k reported cache write @ $12.50 (25k) + 4k read @ $1 (4k) + 500 out @ $50 (25k) = 94_000
	assert.Equal(t, int64(94_000), got.UsageCost.AmountMicroUSD)
	assert.NotContains(t, got.UsageCost.Notes, "unmeasured cache writes")
}

func TestIntegrationAdapterContractCodexUsageDoesNotDoubleCountPartialTotalRepeats(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines string
	}{
		{
			name: "complete then total-only repeat then complete repeat",
			lines: `{"timestamp":"2026-10-01T10:00:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1000,"output_tokens":50,"total_tokens":2050}}}}
{"timestamp":"2026-10-01T10:00:11Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":2050}}}}
{"timestamp":"2026-10-01T10:00:12Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1000,"output_tokens":50,"total_tokens":2050}}}}
`,
		},
		{
			name: "total-only then complete detail for same total",
			lines: `{"timestamp":"2026-10-01T10:00:10Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":2050}}}}
{"timestamp":"2026-10-01T10:00:12Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1000,"output_tokens":50,"total_tokens":2050}}}}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testutil.CanonicalTempDir(t)
			workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
			sessionDir := filepath.Join(root, "sessions", "2026", "10", "01")
			require.NoError(t, os.MkdirAll(sessionDir, 0o755))
			path := filepath.Join(sessionDir, "partial.jsonl")
			content := `{"timestamp":"2026-10-01T10:00:01Z","type":"session_meta","payload":{"id":"partial","timestamp":"2026-10-01T10:00:01Z","cwd":` + strconv.Quote(workdir) + `}}
{"timestamp":"2026-10-01T10:00:02Z","type":"turn_context","payload":{"model":"gpt-5.5"}}
` + tc.lines
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

			got := agent.CaptureUsage(agent.UsageCaptureOptions{
				Harness:      "codex",
				ExecutionDir: workdir,
				StartedAt:    time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
				Env:          map[string]string{"CODEX_HOME": root},
			})
			require.NotNil(t, got.Usage)
			assert.Equal(t, 2000, got.Usage.InputTokens)
			assert.Equal(t, 1000, got.Usage.CachedInputTokens)
			assert.Equal(t, 50, got.Usage.OutputTokens)
			assert.Equal(t, 2050, got.Usage.TotalTokens)
		})
	}
}

func writeCodexSessionLogAt(t *testing.T, path string, cwd string, sessionID string, startedAt time.Time) {
	t.Helper()
	timestamp := startedAt.UTC().Format(time.RFC3339Nano)
	tokenTimestamp := startedAt.Add(time.Minute).UTC().Format(time.RFC3339Nano)
	content := `{"timestamp":"` + timestamp + `","type":"session_meta","payload":{"session_id":"` + sessionID + `","id":"` + sessionID + `","timestamp":"` + timestamp + `","cwd":"` + cwd + `","model":"gpt-5"}}
{"timestamp":"` + tokenTimestamp + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":123,"cached_input_tokens":45,"output_tokens":67,"reasoning_output_tokens":8,"total_tokens":190}}}}
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}
