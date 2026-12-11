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
		copySessionFixture(t, filepath.Join("codex", "subagent_grandchild_attempt1.jsonl"), grandchildPath, workdir)
		copySessionFixture(t, filepath.Join("codex", "subagent_child_attempt2.jsonl"), child2Path, workdir)

		// Unrelated subagent in the same directory and time window must NOT be rolled up.
		unrelatedPath := filepath.Join(dayDir, "rollout-unrelated-sub.jsonl")
		unrelated := `{"timestamp":"2026-11-20T10:01:20.000Z","type":"session_meta","payload":{"id":"codex-sub-unrelated","timestamp":"2026-11-20T10:01:20.000Z","cwd":` + strconv.Quote(workdir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"other-parent","depth":1}}},"thread_source":"subagent"}}
{"timestamp":"2026-11-20T10:01:21.000Z","type":"turn_context","payload":{"model":"gpt-6.2-astra"}}
{"timestamp":"2026-11-20T10:01:25.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":99999,"cached_input_tokens":0,"output_tokens":9999,"total_tokens":109998}}}}
`
		require.NoError(t, os.WriteFile(unrelatedPath, []byte(unrelated), 0o600))

		collector := agent.NewUsageCollector()

		// Fresh Attempt 1 (10:00 -> 10:05): parent + child1 (turn 1) + grandchild1a.
		attempt1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6.2-astra",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 11, 20, 10, 5, 0, 0, time.UTC),
			Env:            map[string]string{"CODEX_HOME": root},
		})
		require.NotNil(t, attempt1.Session)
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
