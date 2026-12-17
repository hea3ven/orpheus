//go:build integration

package agent_test

import (
	"bytes"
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

func TestIntegrationAdapterContractUsageCollectorRollsUpSubagentSessions(t *testing.T) {
	assertUnresolved := func(t *testing.T, got taskstate.RecordRunUsageOptions, detail string) {
		t.Helper()
		assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
		assert.Contains(t, got.UsageCapture.Reason, detail)
		assert.Nil(t, got.Usage)
		assert.Nil(t, got.UsageCost)
	}

	t.Run("codex filesystem rollouts across fresh, interrupted, and resumed attempts", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)

		workdir := testutil.CanonicalTempDir(t)
		codexHome := testutil.CanonicalTempDir(t)
		linkRoot := testutil.CanonicalTempDir(t)
		symlinkWorkdir := filepath.Join(linkRoot, "worktree-link")
		must.NoError(os.Symlink(workdir, symlinkWorkdir))

		codexDayDir := filepath.Join(codexHome, "sessions", "2026", "11", "20")
		parentLog := filepath.Join(codexDayDir, "rollout-parent.jsonl")
		child1Log := filepath.Join(codexDayDir, "rollout-sub-1.jsonl")
		copySessionFixture(t, filepath.Join("codex", "parent_with_subagents.jsonl"), parentLog, workdir)
		copySessionFixture(t, filepath.Join("codex", "subagent_child_attempt1.jsonl"), child1Log, workdir)
		grandchildLog := filepath.Join(codexDayDir, "rollout-sub-1-a.jsonl")
		copySessionFixture(t, filepath.Join("codex", "subagent_grandchild_attempt1.jsonl"), grandchildLog, workdir)
		copySessionFixture(t, filepath.Join("codex", "subagent_child_attempt2.jsonl"), filepath.Join(codexDayDir, "rollout-sub-2.jsonl"), workdir)

		symlinkLog := filepath.Join(linkRoot, "rollout-parent-link.jsonl")
		must.NoError(os.Symlink(parentLog, symlinkLog))

		same, err := agent.SameCanonicalSession(
			&taskstate.AgentSession{ID: "codex-parent-root", LogPath: parentLog},
			&taskstate.AgentSession{ID: "codex-parent-root", LogPath: symlinkLog},
		)
		must.NoError(err)
		is.True(same, "canonical session comparison must match symlinked rollout paths")

		collector := agent.NewUsageCollector()
		env := map[string]string{"CODEX_HOME": codexHome}
		start1 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
		exit1 := time.Date(2026, 11, 20, 10, 5, 0, 0, time.UTC)
		start2 := time.Date(2026, 11, 20, 10, 10, 0, 0, time.UTC)
		start3 := time.Date(2026, 11, 20, 10, 20, 0, 0, time.UTC)
		exit3 := time.Date(2026, 11, 20, 10, 26, 0, 0, time.UTC)

		// Attempt 1 (fresh, 10:00 -> 10:05) discovered via symlinked execution directory.
		attempt1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6.2-astra",
			ExecutionDirs:  []string{symlinkWorkdir},
			StartedAt:      start1,
			ObservedExitAt: exit1,
			Env:            env,
		})
		must.NotNil(attempt1.Session)
		is.Equal("codex-parent-root", attempt1.Session.ID)
		is.Equal(parentLog, attempt1.Session.LogPath)
		is.Equal("gpt-6.2-astra", attempt1.Model)
		is.Equal(taskstate.UsageCaptureCaptured, attempt1.UsageCapture.Status)
		is.Equal(1, attempt1.UsageCapture.CandidateCount)
		is.Equal(&taskstate.AgentUsage{
			InputTokens: 38_000, CachedInputTokens: 20_000, OutputTokens: 3_000, ReasoningOutputTokens: 300, TotalTokens: 41_000,
		}, attempt1.Usage)
		must.NotNil(attempt1.UsageCost)
		is.Equal(int64(136_380), attempt1.UsageCost.AmountMicroUSD)
		must.Len(attempt1.UsageCost.PricingContributors, 3)

		// Attempt 2 (interrupted resumed, bounded by UpperBoundAt = start3).
		attempt2 := collector.Capture(agent.UsageCaptureOptions{
			Harness:       "codex",
			Model:         "gpt-6.2-astra",
			ExecutionDirs: []string{workdir},
			SessionPath:   parentLog,
			StartedAt:     start2,
			UpperBoundAt:  start3,
			Env:           env,
			Launch: &taskstate.AgentLaunch{
				Mode:          taskstate.AgentLaunchResumed,
				SourceSession: attempt1.Session,
			},
		})
		must.NotNil(attempt2.Session)
		is.Equal(attempt1.Session, attempt2.Session)
		is.Equal("gpt-6.2-astra", attempt2.Model)
		is.Equal(&taskstate.AgentUsage{
			InputTokens: 28_000, CachedInputTokens: 20_000, OutputTokens: 1_900, ReasoningOutputTokens: 300, TotalTokens: 29_900,
		}, attempt2.Usage)
		must.NotNil(attempt2.UsageCost)
		is.Equal(int64(67_600), attempt2.UsageCost.AmountMicroUSD)
		must.Len(attempt2.UsageCost.PricingContributors, 3)

		// Attempt 3 (resumed, 10:20 -> 10:26): parent turn 3 + child2 turn 2 only.
		attempt3 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "codex",
			Model:          "gpt-6.2-astra",
			ExecutionDirs:  []string{workdir},
			SessionPath:    parentLog,
			StartedAt:      start3,
			ObservedExitAt: exit3,
			Env:            env,
			Launch: &taskstate.AgentLaunch{
				Mode:          taskstate.AgentLaunchResumed,
				SourceSession: attempt1.Session,
			},
		})
		must.NotNil(attempt3.Session)
		is.Equal(attempt1.Session, attempt3.Session)
		is.Equal("gpt-6.2-astra", attempt3.Model)
		is.Equal(&taskstate.AgentUsage{
			InputTokens: 28_000, CachedInputTokens: 19_000, OutputTokens: 2_000, ReasoningOutputTokens: 400, TotalTokens: 30_000,
		}, attempt3.Usage)
		must.NotNil(attempt3.UsageCost)
		is.Equal(int64(116_400), attempt3.UsageCost.AmountMicroUSD)
		must.Len(attempt3.UsageCost.PricingContributors, 2)

		// Subagent rollouts remain rejected for direct capture and follow-up resume on disk.
		directSub := collector.Capture(agent.UsageCaptureOptions{
			Harness:      "codex",
			ExecutionDir: workdir,
			SessionPath:  child1Log,
			StartedAt:    start1,
			Env:          env,
		})
		is.Nil(directSub.Usage)
		is.Equal("codex_session_is_subagent", directSub.UsageCapture.Reason)

		codexCmd := resumeTestCommand("codex", true)
		_, codexLaunch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
			Command:      codexCmd,
			State:        resumeTestState(1, "implementer", "codex", taskstate.AgentSession{ID: "codex-sub-1", LogPath: child1Log}),
			ExecutionDir: workdir,
			Env:          env,
		})
		must.NotNil(codexLaunch)
		is.Equal(taskstate.AgentLaunchFresh, codexLaunch.Mode)
		is.Contains(codexLaunch.FallbackReason, "child subagent rollout")

		recalculate := agent.UsageCaptureOptions{
			Harness: "codex", ExecutionDir: workdir, SessionPath: parentLog,
			StartedAt: start1, ObservedExitAt: exit1, Env: env, ForRecalculation: true,
		}
		complete := collector.Capture(recalculate)
		must.NotNil(complete.Usage)
		is.Equal(41_000, complete.Usage.TotalTokens)

		// A malformed child token_count must not be discarded while the
		// remaining turns still appear usable.
		child, err := os.ReadFile(child1Log)
		must.NoError(err)
		badCount := `{"timestamp":"2026-11-20T10:03:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"output_tokens":"invalid"}}}}`
		must.NoError(os.WriteFile(child1Log, append(child, "\n"+badCount+"\n"...), 0o600))
		assertUnresolved(t, collector.Capture(recalculate), "invalid")

		// Once indexed, a lost child rollout must not yield a partial replacement.
		must.NoError(os.Remove(child1Log))
		assertUnresolved(t, collector.Capture(recalculate), "rollout-sub-1.jsonl")

		// On the next invocation only the grandchild's replayed metadata
		// establishes the missing parent's link to this particular root.
		otherLog := filepath.Join(codexDayDir, "other-root.jsonl")
		copySessionFixture(t, filepath.Join("codex", "fresh_multi_model_turns.jsonl"), otherLog, workdir)
		next := agent.NewUsageCollector()
		assertUnresolved(t, next.Capture(recalculate), "codex-sub-1")

		other := recalculate
		other.SessionPath = otherLog
		unrelated := next.Capture(other)
		must.NotNil(unrelated.Usage)
		is.Equal(31_500, unrelated.Usage.TotalTokens)

		// Two restored copies of the same child must not count its 11,000
		// tokens twice or prevent recalculation of an unrelated root.
		copySessionFixture(t, filepath.Join("codex", "subagent_child_attempt1.jsonl"), child1Log, workdir)
		childCopy := filepath.Join(codexDayDir, "child-copy.jsonl")
		copySessionFixture(t, filepath.Join("codex", "subagent_child_attempt1.jsonl"), childCopy, workdir)
		restored := agent.NewUsageCollector()
		assertUnresolved(t, restored.Capture(recalculate), "codex-sub-1")
		unrelated = restored.Capture(other)
		must.NotNil(unrelated.Usage)
		is.Equal(31_500, unrelated.Usage.TotalTokens)

		// The grandchild still replays codex-sub-1 under codex-parent-root,
		// but the standalone rollout now assigns it to codex-multi-model.
		must.NoError(os.Remove(childCopy))
		moved := bytes.ReplaceAll(child, []byte("codex-parent-root"), []byte("codex-multi-model"))
		must.NoError(os.WriteFile(child1Log, moved, 0o600))
		third := recalculate
		third.SessionPath = filepath.Join(codexDayDir, "third-root.jsonl")
		writeCodexSessionLogAt(t, third.SessionPath, workdir, "third-root", start1)
		assertConflict := func() {
			t.Helper()
			conflicting := agent.NewUsageCollector()
			assertUnresolved(t, conflicting.Capture(recalculate), "codex-sub-1")
			assertUnresolved(t, conflicting.Capture(other), "codex-sub-1")
			unaffected := conflicting.Capture(third)
			must.NotNil(unaffected.Usage)
			is.Equal(190, unaffected.Usage.TotalTokens)
			ordinary := recalculate
			ordinary.ForRecalculation = false
			parentOnly := conflicting.Capture(ordinary)
			must.NotNil(parentOnly.Usage)
			is.Equal(21_000, parentOnly.Usage.TotalTokens)
		}
		assertConflict()

		// Without a grandchild, either the fork source or the copied header
		// alone can contradict the leaf's declared parent.
		must.NoError(os.Remove(grandchildLog))
		leaf := bytes.Replace(child, []byte(`"parent_thread_id":"codex-parent-root"`), []byte(`"parent_thread_id":"codex-multi-model"`), 1)
		for _, log := range [][]byte{
			leaf,
			bytes.Replace(leaf, []byte(`"forked_from_id":"codex-parent-root",`), nil, 1),
			bytes.Replace(leaf, []byte(`"id":"codex-parent-root"`), []byte(`"id":"codex-multi-model"`), 1),
		} {
			must.NoError(os.WriteFile(child1Log, log, 0o600))
			assertConflict()
		}
	})

	t.Run("antigravity sqlite and transcript files across fresh and resumed attempts", func(t *testing.T) {
		is := assert.New(t)
		must := require.New(t)

		workdir := testutil.CanonicalTempDir(t)
		agyDir := testutil.CanonicalTempDir(t)
		linkRoot := testutil.CanonicalTempDir(t)
		symlinkWorkdir := filepath.Join(linkRoot, "worktree-link")
		must.NoError(os.Symlink(workdir, symlinkWorkdir))

		writeAntigravityFixtureDBWithParents(t, agyDir, []antigravitySummaryFixture{
			{conversationID: "agy-parent-root", workspaceDirs: []string{workdir}},
			{conversationID: "agy-sub-1", workspaceDirs: []string{workdir}, parentConversationID: "agy-parent-root", nestingDepth: 1},
			{conversationID: "agy-sub-2", workspaceDirs: []string{workdir}},
		}, []antigravityParentFixture{
			{conversationID: "agy-sub-1", parentID: "agy-parent-root"},
			{conversationID: "agy-sub-1-a", parentID: "agy-sub-1"},
			{conversationID: "agy-sub-2", parentID: "agy-parent-root"},
			{conversationID: "agy-sub-missing", parentID: "agy-parent-root"},
		})

		agyTranscript := func(convID string) string {
			return filepath.Join(agyDir, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
		}
		parentLog := agyTranscript("agy-parent-root")
		child2Log := agyTranscript("agy-sub-2")
		grandchildLog := agyTranscript("agy-sub-1-a")
		copySessionFixture(t, filepath.Join("antigravity", "parent_with_subagents.jsonl"), parentLog, workdir)
		copySessionFixture(t, filepath.Join("antigravity", "subagent_child_hydrogen.jsonl"), agyTranscript("agy-sub-1"), workdir)
		copySessionFixture(t, filepath.Join("antigravity", "subagent_grandchild_carbon_claude.jsonl"), grandchildLog, workdir)
		copySessionFixture(t, filepath.Join("antigravity", "subagent_child_attempt2.jsonl"), child2Log, workdir)

		symlinkLog := filepath.Join(linkRoot, "transcript-link.jsonl")
		must.NoError(os.Symlink(parentLog, symlinkLog))

		same, err := agent.SameCanonicalSession(
			&taskstate.AgentSession{ID: "agy-parent-root", LogPath: parentLog},
			&taskstate.AgentSession{ID: "agy-parent-root", LogPath: symlinkLog},
		)
		must.NoError(err)
		is.True(same, "canonical session comparison must match symlinked transcript paths")

		collector := agent.NewUsageCollector()
		env := map[string]string{"ANTIGRAVITY_CLI_DIR": agyDir}
		start1 := time.Date(2026, 12, 5, 10, 0, 0, 650_000_000, time.UTC)
		exit1 := time.Date(2026, 12, 5, 10, 5, 0, 0, time.UTC)
		start2 := time.Date(2026, 12, 5, 10, 10, 0, 400_000_000, time.UTC)
		exit2 := time.Date(2026, 12, 5, 10, 15, 0, 0, time.UTC)

		// Attempt 1 (fresh, 10:00:00.650 -> 10:05) discovered via symlinked execution directory.
		fresh := agent.UsageCaptureOptions{
			Harness:        "antigravity",
			Model:          "gemini-4-neon",
			ExecutionDirs:  []string{symlinkWorkdir},
			SessionName:    "Implementing op-20 Subagents",
			StartedAt:      start1,
			ObservedExitAt: exit1,
			Env:            env,
		}
		attempt1 := collector.Capture(fresh)
		must.NotNil(attempt1.Session)
		is.Equal("agy-parent-root", attempt1.Session.ID)
		is.Equal(parentLog, attempt1.Session.LogPath)
		is.Equal("gemini-4-neon-high", attempt1.Model)
		is.Equal(taskstate.UsageCaptureCaptured, attempt1.UsageCapture.Status)
		is.Equal(1, attempt1.UsageCapture.CandidateCount)
		is.Equal(&taskstate.AgentUsage{
			InputTokens: 24_000, CachedInputTokens: 13_000, OutputTokens: 1_600, TotalTokens: 38_600,
		}, attempt1.Usage)
		must.NotNil(attempt1.UsageCost)
		is.Equal(int64(84_550), attempt1.UsageCost.AmountMicroUSD)
		must.Len(attempt1.UsageCost.PricingContributors, 4)

		// Attempt 2 (resumed, 10:10:00.400 -> 10:15).
		attempt2 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			Model:          "gemini-4-neon",
			ExecutionDirs:  []string{workdir},
			SessionName:    "Implementing op-20 Subagents",
			SessionPath:    parentLog,
			StartedAt:      start2,
			ObservedExitAt: exit2,
			Env:            env,
			Launch: &taskstate.AgentLaunch{
				Mode:          taskstate.AgentLaunchResumed,
				SourceSession: attempt1.Session,
			},
		})
		must.NotNil(attempt2.Session)
		is.Equal(attempt1.Session, attempt2.Session)
		is.Equal("gemini-4-neon-high", attempt2.Model)
		is.Equal(&taskstate.AgentUsage{
			InputTokens: 7_000, CachedInputTokens: 19_000, OutputTokens: 800, TotalTokens: 26_800,
		}, attempt2.Usage)
		must.NotNil(attempt2.UsageCost)
		is.Equal(int64(33_800), attempt2.UsageCost.AmountMicroUSD)
		must.Len(attempt2.UsageCost.PricingContributors, 3)

		// Ordinary capture above tolerates the absent child, but neither a
		// discovered nor a recorded root is safe to use for replacement.
		fresh.ForRecalculation = true
		assertUnresolved(t, collector.Capture(fresh), "agy-sub-missing")
		fresh.SessionPath = parentLog
		assertUnresolved(t, collector.Capture(fresh), "agy-sub-missing")
		writeAntigravityTranscript(t, agyDir, "agy-sub-missing", start1.Add(time.Minute), "restored child")
		complete := collector.Capture(fresh)
		must.NotNil(complete.Usage)
		is.Equal(38_720, complete.Usage.TotalTokens)

		// An empty or wholly truncated log is not evidence of zero usage.
		// A truncated tail after complete records must still allow replacement.
		raw, err := os.ReadFile(grandchildLog)
		must.NoError(err)
		for _, content := range []string{"", "{"} {
			must.NoError(os.WriteFile(grandchildLog, []byte(content), 0o600))
			assertUnresolved(t, collector.Capture(fresh), "agy-sub-1-a")
		}
		ordinary := fresh
		ordinary.ForRecalculation = false
		partial := collector.Capture(ordinary)
		must.NotNil(partial.Usage)
		is.Equal(29_220, partial.Usage.TotalTokens)

		// A malformed count alongside a valid turn must not yield a partial sum.
		badCount := bytes.Replace(raw, []byte(`"input_tokens":4000`), []byte(`"input_tokens":"invalid"`), 1)
		must.NoError(os.WriteFile(grandchildLog, badCount, 0o600))
		assertUnresolved(t, collector.Capture(fresh), "invalid")
		partial = collector.Capture(ordinary)
		must.NotNil(partial.Usage)
		is.Equal(32_420, partial.Usage.TotalTokens)

		must.NoError(os.WriteFile(grandchildLog, append(raw, '\n', '{'), 0o600))
		withTail := collector.Capture(fresh)
		must.NotNil(withTail.Usage)
		is.Equal(38_720, withTail.Usage.TotalTokens)

		// A bad root checkpoint affects only the execution that contains it.
		parent, err := os.ReadFile(parentLog)
		must.NoError(err)
		checkpoint := `{"type":"CHECKPOINT","created_at":"2026-12-05T10:12:00Z","cache_read_tokens":-1}`
		must.NoError(os.WriteFile(parentLog, append(parent, "\n"+checkpoint+"\n"...), 0o600))
		resumed := fresh
		resumed.StartedAt, resumed.ObservedExitAt = start2, exit2
		resumed.Launch = &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: attempt1.Session}
		assertUnresolved(t, collector.Capture(resumed), "invalid")
		earlier := collector.Capture(fresh)
		must.NotNil(earlier.Usage)
		is.Equal(38_720, earlier.Usage.TotalTokens)

		// conversation_parents child remains rejected for direct capture and follow-up resume on disk.
		directSub := collector.Capture(agent.UsageCaptureOptions{
			Harness:      "antigravity",
			ExecutionDir: workdir,
			SessionPath:  child2Log,
			StartedAt:    start2,
			Env:          env,
		})
		is.Nil(directSub.Usage)
		is.Equal("antigravity_session_is_subagent", directSub.UsageCapture.Reason)

		agyCmd := resumeTestCommand("antigravity", true)
		_, agyLaunch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
			Command:      agyCmd,
			State:        resumeTestState(1, "implementer", "antigravity", taskstate.AgentSession{ID: "agy-sub-2", LogPath: child2Log}),
			ExecutionDir: workdir,
			Env:          env,
		})
		must.NotNil(agyLaunch)
		is.Equal(taskstate.AgentLaunchFresh, agyLaunch.Mode)
		is.Contains(agyLaunch.FallbackReason, "child subagent conversation")

		// The parent table now disagrees with the summary about agy-sub-1.
		// Neither root can safely claim its subtree; a third root is unaffected.
		writeAntigravityFixtureDBWithParents(t, agyDir, []antigravitySummaryFixture{
			{conversationID: "second-root", workspaceDirs: []string{workdir}},
			{conversationID: "unrelated-root", workspaceDirs: []string{workdir}},
		}, []antigravityParentFixture{{conversationID: "agy-sub-1", parentID: "second-root"}})
		second := fresh
		second.SessionPath = writeAntigravityTranscript(t, agyDir, "second-root", start1, "second")
		unrelated := fresh
		unrelated.SessionPath = writeAntigravityTranscript(t, agyDir, "unrelated-root", start1, "other")
		conflicting := agent.NewUsageCollector()
		assertUnresolved(t, conflicting.Capture(fresh), "agy-sub-1")
		assertUnresolved(t, conflicting.Capture(second), "agy-sub-1")
		unaffected := conflicting.Capture(unrelated)
		must.NotNil(unaffected.Usage)
		is.Equal(120, unaffected.Usage.TotalTokens)
		bestEffort := conflicting.Capture(ordinary)
		must.NotNil(bestEffort.Usage)
		is.Equal(14_620, bestEffort.Usage.TotalTokens, "ordinary capture still prefers conversation_parents")

		// A new invocation cannot attribute descendants from the parent
		// transcript alone. Ordinary direct capture remains best effort.
		must.NoError(os.Remove(filepath.Join(agyDir, "conversation_summaries.db")))
		next := agent.NewUsageCollector()
		assertUnresolved(t, next.Capture(fresh), "conversation_summaries.db")
		parentOnly := next.Capture(ordinary)
		must.NotNil(parentOnly.Usage)
		is.Equal(14_500, parentOnly.Usage.TotalTokens)

		// A rebuilt index can be readable but cover only newer conversations.
		writeAntigravityFixtureDB(t, agyDir, []antigravitySummaryFixture{
			{conversationID: "new-conversation", workspaceDirs: []string{workdir}},
		})
		rebuilt := agent.NewUsageCollector()
		assertUnresolved(t, rebuilt.Capture(fresh), "agy-parent-root")
		parentOnly = rebuilt.Capture(ordinary)
		must.NotNil(parentOnly.Usage)
		is.Equal(14_500, parentOnly.Usage.TotalTokens)
	})
}
