//go:build integration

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

func TestIntegrationAdapterContractUsageCollectorRollsUpSubagentSessions(t *testing.T) {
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
		copySessionFixture(t, filepath.Join("codex", "subagent_grandchild_attempt1.jsonl"), filepath.Join(codexDayDir, "rollout-sub-1-a.jsonl"), workdir)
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
			{conversationID: "agy-sub-1-a", parentID: "agy-sub-1"},
			{conversationID: "agy-sub-2", parentID: "agy-parent-root"},
			{conversationID: "agy-sub-missing", parentID: "agy-parent-root"},
		})

		agyTranscript := func(convID string) string {
			return filepath.Join(agyDir, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
		}
		parentLog := agyTranscript("agy-parent-root")
		child2Log := agyTranscript("agy-sub-2")
		copySessionFixture(t, filepath.Join("antigravity", "parent_with_subagents.jsonl"), parentLog, workdir)
		copySessionFixture(t, filepath.Join("antigravity", "subagent_child_hydrogen.jsonl"), agyTranscript("agy-sub-1"), workdir)
		copySessionFixture(t, filepath.Join("antigravity", "subagent_grandchild_carbon_claude.jsonl"), agyTranscript("agy-sub-1-a"), workdir)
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
		attempt1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			Model:          "gemini-4-neon",
			ExecutionDirs:  []string{symlinkWorkdir},
			SessionName:    "Implementing op-20 Subagents",
			StartedAt:      start1,
			ObservedExitAt: exit1,
			Env:            env,
		})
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
	})
}
