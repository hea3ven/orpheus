package agent_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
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

func TestUsageCollectorCodexSessionFixtures(t *testing.T) {
	t.Run("multiturn aggregate above 272k prices each turn as short context with 30m cache writes", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
		require.NoError(t, os.MkdirAll(workdir, 0o755))
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-multiturn.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_standard_multiturn.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6-astra",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 10, 1, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
		})

		require.NotNil(t, got.Session)
		require.NotNil(t, got.Usage)
		require.NotNil(t, got.UsageCost)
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
	})

	t.Run("deduplicates repeated token_count snapshots", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-dup.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_with_duplicate_counts.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			Env:       map[string]string{"CODEX_HOME": root},
		})

		require.NotNil(t, got.Usage)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 22_000, CachedInputTokens: 16_000, OutputTokens: 900, ReasoningOutputTokens: 200, TotalTokens: 22_900,
		}, got.Usage)
		// Non-read 6k @ $12.50 = 75k; cached 16k @ $1 = 16k; out 900 @ $50 = 45k => 136_000
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, int64(136_000), got.UsageCost.AmountMicroUSD)
	})

	t.Run("applies long-context multiplier only to turns above 272k", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-long.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_long_context_turn.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			Env:       map[string]string{"CODEX_HOME": root},
		})

		require.NotNil(t, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, 400_000, got.Usage.InputTokens)
		// Turn 1 (100k <= 272k): 20k @ $12.50 (250k) + 80k @ $1 (80k) + 1k @ $50 (50k) = 380_000
		// Turn 2 (300k > 272k):  20k @ $25 (500k) + 280k @ $2 (560k) + 2k @ $75 (150k) = 1_210_000
		// Total = 1_590_000 micro-USD
		assert.Equal(t, int64(1_590_000), got.UsageCost.AmountMicroUSD)
		assert.Contains(t, got.UsageCost.Notes, "Long-context")
	})

	t.Run("uses ordinary input rate below 1024-token cache minimum", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "10", "01", "rollout-short.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_short_under_1024.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			Env:       map[string]string{"CODEX_HOME": root},
		})

		require.NotNil(t, got.UsageCost)
		// 800 @ $10 (8_000) + 200 @ $50 (10_000) = 18_000 micro-USD
		assert.Equal(t, int64(18_000), got.UsageCost.AmountMicroUSD)
		assert.NotContains(t, got.UsageCost.Notes, "30m cache-write rate")
	})

	t.Run("prices multi-model turns with each turn_context model", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "sessions", "2026", "11", "20", "rollout-multi-model.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_multi_model_turns.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC),
			Env:       map[string]string{"CODEX_HOME": root},
		})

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
		require.NotNil(t, attempt1.UsageCost)

		// Interrupted Attempt 1 (no ObservedExitAt, bounded by UpperBoundAt = 10:10): same 25k!
		interrupted1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:      "codex",
			ExecutionDir: workdir,
			StartedAt:    time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
			UpperBoundAt: time.Date(2026, 10, 1, 10, 10, 0, 0, time.UTC),
			Env:          map[string]string{"CODEX_HOME": root},
		})
		assert.Equal(t, attempt1.Usage, interrupted1.Usage)

		// Resumed Attempt 2 (10:10 -> 10:15): only 10:11 turn (10:12 is duplicate, 10:25 is after exit)
		attempt2 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 10, 1, 10, 10, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 10, 1, 10, 15, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
			Launch: &taskstate.AgentLaunch{
				Mode:          taskstate.AgentLaunchResumed,
				SourceSession: attempt1.Session,
			},
		})
		require.NotNil(t, attempt2.Usage)
		assert.Equal(t, taskstate.UsageCaptureCaptured, attempt2.UsageCapture.Status)
		assert.Equal(t, "matched_resumed_codex_session", attempt2.UsageCapture.Reason)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 20_000, CachedInputTokens: 16_000, OutputTokens: 800, ReasoningOutputTokens: 200, TotalTokens: 20_800,
		}, attempt2.Usage)
		// 4k non-read @ $12.50 (50k) + 16k cached @ $1 (16k) + 800 out @ $50 (40k) = 106_000
		require.NotNil(t, attempt2.UsageCost)
		assert.Equal(t, int64(106_000), attempt2.UsageCost.AmountMicroUSD)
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
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
		require.NotNil(t, got.UsageCost)
	})
}

func TestCaptureCodexUsageDisambiguatesClosestAndRejectsUnsafeAmbiguity(t *testing.T) {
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

func TestCaptureCodexUsageMatchesCWDAndHonorsReportedCacheWrites(t *testing.T) {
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

func TestCaptureCodexUsageDoesNotDoubleCountPartialTotalRepeats(t *testing.T) {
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
