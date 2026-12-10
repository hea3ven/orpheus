package agent_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUsageCollectorPiSessionFixtures(t *testing.T) {
	t.Run("captures standard assistant and compaction usage and ignores post-start rename", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
		require.NoError(t, os.MkdirAll(workdir, 0o755))
		dest := filepath.Join(root, "project", "2026-12-03T10-00-01-000Z_pi-standard.jsonl")
		copySessionFixture(t, filepath.Join("pi", "fresh_standard_with_compaction.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			SessionName:    "(op-1) Feature",
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		})

		require.NotNil(t, got.Session)
		require.NotNil(t, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, "pi-standard", got.Session.ID)
		assert.Equal(t, dest, got.Session.LogPath)
		assert.Equal(t, "openai-codex/gpt-6.2-sol", got.Model)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
		assert.Equal(t, "matched_pi_session", got.UsageCapture.Reason)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 4500, CachedInputTokens: 2000, OutputTokens: 450, ReasoningOutputTokens: 70, TotalTokens: 6950,
		}, got.Usage)
		assert.Equal(t, agent.UsageCostKindPiReportedEstimated, got.UsageCost.Kind)
		assert.Equal(t, int64(6440), got.UsageCost.AmountMicroUSD)
	})

	t.Run("preserves measured zero usage and zero Harness-Reported Cost on aborted session", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "project", "2026-12-03T10-00-01-000Z_pi-aborted-zero.jsonl")
		copySessionFixture(t, filepath.Join("pi", "fresh_aborted_zero_usage.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			SessionName:    "(op-2) Aborted",
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		})

		require.NotNil(t, got.Session)
		require.Equal(t, &taskstate.AgentUsage{}, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, int64(0), got.UsageCost.AmountMicroUSD)
		assert.Equal(t, agent.UsageCostKindPiReportedEstimated, got.UsageCost.Kind)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	})

	t.Run("excludes forked sessions with parentSession from fresh matching", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		copySessionFixture(t, filepath.Join("pi", "fresh_forked_session.jsonl"),
			filepath.Join(root, "project", "2026-12-03T10-00-01-000Z_pi-forked.jsonl"), workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			SessionName:    "(op-1) Feature",
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		})

		assert.Nil(t, got.Session)
		assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
		assert.Equal(t, "no_matching_pi_session", got.UsageCapture.Reason)
	})

	t.Run("captures multi-model Pi session and latest observed model", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "project", "2026-12-03T10-00-01-000Z_pi-multi-model.jsonl")
		copySessionFixture(t, filepath.Join("pi", "fresh_multi_model.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			SessionName:    "(op-3) Multi",
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		})

		require.NotNil(t, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, "openai-codex/gpt-6.2-sol", got.Model)
		assert.Equal(t, 1350, got.Usage.TotalTokens)
		assert.Equal(t, int64(2360), got.UsageCost.AmountMicroUSD)
	})

	t.Run("slices fresh, interrupted, and resumed windows from one shared Pi log", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "project", "2026-12-03T10-00-01-000Z_pi-resumed.jsonl")
		copySessionFixture(t, filepath.Join("pi", "resumed_shared_session.jsonl"), dest, workdir)
		collector := agent.NewUsageCollector()

		attempt1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			SessionName:    "(op-4) Resumed",
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC),
			Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		})
		require.NotNil(t, attempt1.Usage)
		assert.Equal(t, 1100, attempt1.Usage.TotalTokens)
		require.NotNil(t, attempt1.UsageCost)
		assert.Equal(t, int64(3000), attempt1.UsageCost.AmountMicroUSD)

		// Interrupted Attempt 1 bounded by Attempt 2's StartedAt (10:10).
		interrupted1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:      "pi",
			ExecutionDir: workdir,
			SessionName:  "(op-4) Resumed",
			StartedAt:    time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			UpperBoundAt: time.Date(2026, 12, 3, 10, 10, 0, 0, time.UTC),
			Env:          map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		})
		assert.Equal(t, attempt1.Usage, interrupted1.Usage)

		// Resumed Attempt 2 (10:10 -> 10:15): only 10:11 message (10:25 is after exit).
		attempt2 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 12, 3, 10, 10, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC),
			Launch: &taskstate.AgentLaunch{
				Mode:          taskstate.AgentLaunchResumed,
				SourceSession: attempt1.Session,
			},
		})
		require.NotNil(t, attempt2.Usage)
		assert.Equal(t, "matched_resumed_pi_session", attempt2.UsageCapture.Reason)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 500, CachedInputTokens: 900, OutputTokens: 200, TotalTokens: 1600,
		}, attempt2.Usage)
		require.NotNil(t, attempt2.UsageCost)
		assert.Equal(t, int64(3330), attempt2.UsageCost.AmountMicroUSD)
	})

	t.Run("tolerates truncated trailing JSON line and recovers interrupted Pi run", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "project", "2026-12-03T10-00-01-000Z_pi-truncated.jsonl")
		copySessionFixture(t, filepath.Join("pi", "truncated_trailing_line.jsonl"), dest, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:      "pi",
			ExecutionDir: workdir,
			SessionName:  "(op-5) Killed",
			StartedAt:    time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			// Zero ObservedExitAt: interrupted run without a later resume.
			Env: map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		})

		require.NotNil(t, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, 1700, got.Usage.TotalTokens)
		assert.Equal(t, int64(4050), got.UsageCost.AmountMicroUSD)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	})

	t.Run("reads explicit SessionPath directly without scanning Pi session dir", func(t *testing.T) {
		workdir := testutil.CanonicalTempDir(t)
		explicitPath := filepath.Join(testutil.CanonicalTempDir(t), "repos", "alpha", "sessions", "op-1", "run-1.jsonl")
		copySessionFixture(t, filepath.Join("pi", "fresh_standard_with_compaction.jsonl"), explicitPath, workdir)

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			SessionPath:    explicitPath,
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": filepath.Join(testutil.CanonicalTempDir(t), "empty")},
		})

		require.NotNil(t, got.Session)
		assert.Equal(t, "pi-standard", got.Session.ID)
		assert.Equal(t, explicitPath, got.Session.LogPath)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
		require.NotNil(t, got.Usage)
		assert.Equal(t, 6950, got.Usage.TotalTokens)
	})
}

func TestCapturePiUsageReportsAmbiguousMatchesWithoutTimingTieBreak(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	workdir := testutil.CanonicalTempDir(t)
	startedAt := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	copySessionFixture(t, filepath.Join("pi", "fresh_standard_with_compaction.jsonl"),
		filepath.Join(root, "one.jsonl"), workdir)
	copySessionFixture(t, filepath.Join("pi", "fresh_multi_model.jsonl"),
		filepath.Join(root, "two.jsonl"), workdir)

	got := agent.CaptureUsage(agent.UsageCaptureOptions{
		Harness:        "pi",
		ExecutionDir:   workdir,
		StartedAt:      startedAt,
		ObservedExitAt: startedAt.Add(time.Minute),
		Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
	})
	assert.Nil(t, got.Session)
	assert.Nil(t, got.Usage)
	assert.Equal(t, taskstate.UsageCaptureAmbiguous, got.UsageCapture.Status)
	assert.Equal(t, "multiple_matching_pi_sessions", got.UsageCapture.Reason)
	assert.Equal(t, 2, got.UsageCapture.CandidateCount)

	// Matching session name selects cleanly.
	named := agent.CaptureUsage(agent.UsageCaptureOptions{
		Harness:        "pi",
		ExecutionDir:   workdir,
		SessionName:    "(op-3) Multi",
		StartedAt:      startedAt,
		ObservedExitAt: startedAt.Add(time.Minute),
		Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
	})
	require.NotNil(t, named.Session)
	assert.Equal(t, "pi-multi-model", named.Session.ID)
	assert.Equal(t, taskstate.UsageCaptureCaptured, named.UsageCapture.Status)
}
