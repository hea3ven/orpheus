//go:build adapter

package agent_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractPiSessionFixtures(t *testing.T) {
	t.Run("counts interactive turns and overlapping tools despite undated usage", func(t *testing.T) {
		// First turn 02–37: bash (05–11) and codemode (09–14, arguments
		// omitted) jointly cover both question parents (07–13 with a read
		// sibling and 08–12 without one). The top-level question waits
		// 12–34. Only 14–34 is idle. Steering queued at 10 arrives at 34.
		// Second turn 50–115 includes 60s of nested question wait in 61s
		// of codemode, leaving 5s working and 1s tool.
		got := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness: "pi", SessionPath: filepath.Join("testdata", "sessions", "pi", "interactive.jsonl"),
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 2, 0, 0, time.UTC),
		})
		assert.Nil(t, got.Usage)
		assert.Nil(t, got.UsageCost)
		assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
		require.NotNil(t, got.Session)
		assert.Equal(t, "pi-interactive", got.Session.ID)
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 20000, ToolMillis: 10000}, got.Timing)
	})

	t.Run("excludes parallel result delivery delays without merging sequential calls", func(t *testing.T) {
		// 05–15: bash covers the nested question despite the later result.
		// 18–28: the last bash proves the whole batch ran in parallel,
		// including the short read. The last batch runs 5s then 3s.
		got := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness: "pi", SessionPath: filepath.Join("testdata", "sessions", "pi", "tool_batches.jsonl"),
			StartedAt: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		})
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 40000, ToolMillis: 28000}, got.Timing)
	})

	t.Run("splits later prompts after a terminating tool and groups queued follow-ups", func(t *testing.T) {
		opts := agent.UsageCaptureOptions{
			Harness: "pi", SessionPath: filepath.Join("testdata", "sessions", "pi", "follow_ups.jsonl"),
			StartedAt: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		}

		// Results finish at 05 and 04 in log order. The later prompt at
		// 10:10:00 starts six seconds of work, including two queued follow-ups.
		got := agent.CaptureUsage(opts)
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 10000, ToolMillis: 2000}, got.Timing)

		// Both queued inputs have been delivered, but not yet answered.
		opts.ObservedExitAt = time.Date(2026, 12, 3, 10, 10, 4, 0, time.UTC)
		assert.Nil(t, agent.CaptureUsage(opts).Timing)
	})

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
		assert.Nil(t, got.Timing, "historical assistant records have no timing evidence")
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

		opts := agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			SessionName:    "(op-3) Multi",
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		}
		got := agent.CaptureUsage(opts)

		require.NotNil(t, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, "openai-codex/gpt-6.2-sol", got.Model)
		assert.Equal(t, 1350, got.Usage.TotalTokens)
		assert.Equal(t, int64(2360), got.UsageCost.AmountMicroUSD)
		checkFinalUsageRecord(t, opts, dest, "2026-12-03T10:00:25.000Z", 450)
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
		// The first assistant's duration rounds 1ms past the log timestamp.
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 5000}, attempt1.Timing)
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
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 5000}, interrupted1.Timing)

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
		assert.Equal(t, &work.ExecutionTiming{WorkingMillis: 10000, ToolMillis: 2750}, attempt2.Timing)

		// The unfinished write after the 10:25 message could belong to this
		// resume but not to either of the preceding execution windows.
		attempt3 := collector.Capture(agent.UsageCaptureOptions{
			Harness: "pi", ExecutionDir: workdir,
			StartedAt: time.Date(2026, 12, 3, 10, 20, 0, 0, time.UTC),
			Launch:    &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: attempt1.Session},
		})
		assert.Nil(t, attempt3.Timing)
		require.NotNil(t, attempt3.Usage)
		assert.Equal(t, 1550, attempt3.Usage.TotalTokens)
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
		sessionsDir := filepath.Join(testutil.CanonicalTempDir(t), "repos", "alpha", "sessions", "op-1")
		implPath := filepath.Join(sessionsDir, "2026-12-03T10-00-01-000Z_impl.jsonl")
		reviewPath := filepath.Join(sessionsDir, "2026-12-03T10-00-01-000Z_review.jsonl")
		copySessionFixture(t, filepath.Join("pi", "fresh_standard_with_compaction.jsonl"), implPath, workdir)
		copySessionFixture(t, filepath.Join("pi", "fresh_multi_model.jsonl"), reviewPath, workdir)
		// Populate PI_CODING_AGENT_SESSION_DIR with both conflicting sessions in the same workdir
		// to prove direct SessionPath lookup never scans or suffers ambiguity from it.
		globalRoot := testutil.CanonicalTempDir(t)
		copySessionFixture(t, filepath.Join("pi", "fresh_standard_with_compaction.jsonl"), filepath.Join(globalRoot, "global-1.jsonl"), workdir)
		copySessionFixture(t, filepath.Join("pi", "fresh_multi_model.jsonl"), filepath.Join(globalRoot, "global-2.jsonl"), workdir)

		collector := agent.NewUsageCollector()
		implGot := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			SessionPath:    implPath,
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": globalRoot},
		})
		reviewGot := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "pi",
			ExecutionDir:   workdir,
			SessionPath:    reviewPath,
			StartedAt:      time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 3, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": globalRoot},
		})

		require.NotNil(t, implGot.Session)
		assert.Equal(t, "pi-standard", implGot.Session.ID)
		assert.Equal(t, implPath, implGot.Session.LogPath)
		assert.Equal(t, taskstate.UsageCaptureCaptured, implGot.UsageCapture.Status)
		require.NotNil(t, implGot.Usage)
		assert.Equal(t, 6950, implGot.Usage.TotalTokens)
		require.NotNil(t, implGot.UsageCost)
		assert.Equal(t, int64(6440), implGot.UsageCost.AmountMicroUSD)

		require.NotNil(t, reviewGot.Session)
		assert.Equal(t, "pi-multi-model", reviewGot.Session.ID)
		assert.Equal(t, reviewPath, reviewGot.Session.LogPath)
		assert.Equal(t, taskstate.UsageCaptureCaptured, reviewGot.UsageCapture.Status)
		require.NotNil(t, reviewGot.Usage)
		assert.Equal(t, 1350, reviewGot.Usage.TotalTokens)
		require.NotNil(t, reviewGot.UsageCost)
		assert.Equal(t, int64(2360), reviewGot.UsageCost.AmountMicroUSD)
	})

	t.Run("recovers interrupted fresh Pi session via direct SessionPath with truncated trailing line", func(t *testing.T) {
		workdir := testutil.CanonicalTempDir(t)
		explicitPath := filepath.Join(testutil.CanonicalTempDir(t), "repos", "alpha", "sessions", "op-5", "interrupted.jsonl")
		copySessionFixture(t, filepath.Join("pi", "truncated_trailing_line.jsonl"), explicitPath, workdir)
		// Unreadable/non-directory global root proves direct lookup never scans ~/.pi/agent/sessions.
		blockingFile := filepath.Join(testutil.CanonicalTempDir(t), "not-a-dir")
		require.NoError(t, os.WriteFile(blockingFile, []byte("x"), 0o644))

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:      "pi",
			ExecutionDir: workdir,
			SessionPath:  explicitPath,
			StartedAt:    time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
			Env:          map[string]string{"PI_CODING_AGENT_SESSION_DIR": blockingFile},
		})

		require.NotNil(t, got.Session)
		assert.Equal(t, "pi-truncated", got.Session.ID)
		assert.Equal(t, explicitPath, got.Session.LogPath)
		require.NotNil(t, got.Usage)
		assert.Equal(t, 1700, got.Usage.TotalTokens)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, int64(4050), got.UsageCost.AmountMicroUSD)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	})
}

func TestIntegrationAdapterContractPiUsageReportsAmbiguousMatchesWithoutTimingTieBreak(t *testing.T) {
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
