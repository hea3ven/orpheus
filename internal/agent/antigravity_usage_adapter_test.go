//go:build adapter

package agent_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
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
	_ "modernc.org/sqlite"
)

type antigravitySummaryFixture struct {
	conversationID       string
	workspaceDirs        []string
	rawWorkspaceURIs     string
	parentConversationID string
	nestingDepth         int
}

func writeAntigravityFixtureDB(t *testing.T, root string, rows []antigravitySummaryFixture) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(root, 0o755))
	dbPath := filepath.Join(root, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		workspace_uris TEXT NOT NULL DEFAULT '',
		parent_conversation_id TEXT NOT NULL DEFAULT '',
		nesting_depth INTEGER NOT NULL DEFAULT 0
	)`)
	require.NoError(t, err)

	for _, row := range rows {
		rawURIs := row.rawWorkspaceURIs
		if rawURIs == "" && len(row.workspaceDirs) > 0 {
			uris := make([]string, 0, len(row.workspaceDirs))
			for _, dir := range row.workspaceDirs {
				uris = append(uris, (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir)}).String())
			}
			encoded, err := json.Marshal(uris)
			require.NoError(t, err)
			rawURIs = string(encoded)
		}
		_, err = db.Exec(
			`INSERT OR REPLACE INTO conversation_summaries (conversation_id, workspace_uris, parent_conversation_id, nesting_depth) VALUES (?, ?, ?, ?)`,
			row.conversationID, rawURIs, row.parentConversationID, row.nestingDepth,
		)
		require.NoError(t, err)
	}
	return dbPath
}

type antigravityParentFixture struct {
	conversationID string
	parentID       string
}

func writeAntigravityFixtureDBWithParents(
	t *testing.T,
	root string,
	rows []antigravitySummaryFixture,
	parents []antigravityParentFixture,
) string {
	t.Helper()
	dbPath := writeAntigravityFixtureDB(t, root, rows)
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS conversation_parents (
		conversation_id TEXT PRIMARY KEY,
		parent_id TEXT NOT NULL
	) WITHOUT ROWID`)
	require.NoError(t, err)

	for _, link := range parents {
		_, err = db.Exec(
			`INSERT OR REPLACE INTO conversation_parents (conversation_id, parent_id) VALUES (?, ?)`,
			link.conversationID, link.parentID,
		)
		require.NoError(t, err)
	}
	return dbPath
}

func writeAntigravityTranscript(t *testing.T, root, convID string, createdAt time.Time, prompt string) string {
	t.Helper()
	logPath := filepath.Join(root, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o755))
	step0 := map[string]any{
		"step_index": 0,
		"source":     "USER_EXPLICIT",
		"type":       "USER_INPUT",
		"status":     "DONE",
		"created_at": createdAt.UTC().Format(time.RFC3339),
		"content":    "<USER_REQUEST>\n" + prompt + "\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nlocal\n</ADDITIONAL_METADATA>",
	}
	line0, err := json.Marshal(step0)
	require.NoError(t, err)
	line1 := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + createdAt.Add(time.Second).UTC().Format(time.RFC3339) + `","model":"gemini-4-neon-high","input_tokens":100,"cache_read_tokens":0,"output_tokens":20}`
	require.NoError(t, os.WriteFile(logPath, append(line0, "\n"+line1+"\n"...), 0o600))
	return logPath
}

func TestIntegrationAdapterContractAntigravitySessionMatching(t *testing.T) {
	t.Run("uniquely matches top-level conversation and ignores subagents", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := filepath.Join(testutil.CanonicalTempDir(t), "my worktree")
		require.NoError(t, os.MkdirAll(workdir, 0o755))
		startedAt := time.Date(2026, 12, 10, 15, 38, 40, 650_000_000, time.UTC)
		sessionName := "Implementing op-1 Feature"
		prompt := sessionName + " - " + agent.RenderBootstrapPrompt()

		writeAntigravityFixtureDB(t, root, []antigravitySummaryFixture{
			{conversationID: "conv-top", workspaceDirs: []string{workdir}},
			{conversationID: "conv-sub-parent", workspaceDirs: []string{workdir}, parentConversationID: "conv-top"},
			{conversationID: "conv-sub-depth", workspaceDirs: []string{workdir}, nestingDepth: 1},
			{conversationID: "conv-other-task", workspaceDirs: []string{workdir}},
			{conversationID: "conv-other-dir", workspaceDirs: []string{filepath.Join(workdir, "other")}},
		})
		// Step 0 timestamp is truncated to whole seconds (0.65s before StartedAt), matching real agy logs.
		expectedLog := writeAntigravityTranscript(t, root, "conv-top", startedAt.Truncate(time.Second), prompt)
		writeAntigravityTranscript(t, root, "conv-sub-parent", startedAt.Truncate(time.Second), prompt)
		writeAntigravityTranscript(t, root, "conv-sub-depth", startedAt.Truncate(time.Second), prompt)
		writeAntigravityTranscript(t, root, "conv-other-task", startedAt.Truncate(time.Second), "Implementing op-10 Feature - "+agent.RenderBootstrapPrompt())
		writeAntigravityTranscript(t, root, "conv-other-dir", startedAt.Truncate(time.Second), prompt)

		// Verify read-only access succeeds even when the DB file is read-only.
		require.NoError(t, os.Chmod(filepath.Join(root, "conversation_summaries.db"), 0o400))
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "conversation_summaries.db"), 0o600) })

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			Model:          "gemini-4-neon",
			ExecutionDir:   workdir,
			SessionName:    sessionName,
			StartedAt:      startedAt,
			ObservedExitAt: startedAt.Add(time.Minute),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})

		require.NotNil(t, got.Session)
		assert.Equal(t, "conv-top", got.Session.ID)
		assert.Equal(t, expectedLog, got.Session.LogPath)
		assert.Equal(t, "gemini-4-neon-high", got.Model)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 200, CachedInputTokens: 0, OutputTokens: 40, TotalTokens: 240,
		}, got.Usage, "matched root session rolls up linked child conv-sub-parent while ignoring orphan conv-sub-depth")
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, work.UsageCostKindEstimatedAPIEquivalent, got.UsageCost.Kind)
		assert.Equal(t, int64(1_200), got.UsageCost.AmountMicroUSD)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
		assert.Equal(t, "matched_antigravity_session", got.UsageCapture.Reason)
		assert.Equal(t, 1, got.UsageCapture.CandidateCount)
	})

	t.Run("ignores subagent conversations when no top-level match exists", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		startedAt := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
		sessionName := "Reviewing op-2 Check"
		prompt := sessionName + " - " + agent.RenderBootstrapPrompt()

		writeAntigravityFixtureDBWithParents(t, root, []antigravitySummaryFixture{
			{conversationID: "sub-1", workspaceDirs: []string{workdir}, parentConversationID: "parent-1"},
			{conversationID: "sub-2", workspaceDirs: []string{workdir}, nestingDepth: 2},
			{conversationID: "sub-3-table", workspaceDirs: []string{workdir}},
		}, []antigravityParentFixture{
			{conversationID: "sub-3-table", parentID: "parent-1"},
			{conversationID: "sub-4-parents-only", parentID: "parent-1"},
		})
		writeAntigravityTranscript(t, root, "sub-1", startedAt, prompt)
		writeAntigravityTranscript(t, root, "sub-2", startedAt, prompt)
		sub3Log := writeAntigravityTranscript(t, root, "sub-3-table", startedAt, prompt)
		sub4Log := writeAntigravityTranscript(t, root, "sub-4-parents-only", startedAt, prompt)

		got := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    sessionName,
			StartedAt:      startedAt,
			ObservedExitAt: startedAt.Add(time.Minute),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})

		assert.Nil(t, got.Session)
		assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
		assert.Equal(t, "no_matching_antigravity_session", got.UsageCapture.Reason)

		// Direct capture against a conversation_parents child must also be rejected as subagent.
		for _, logPath := range []string{sub3Log, sub4Log} {
			direct := agent.CaptureUsage(agent.UsageCaptureOptions{
				Harness:        "antigravity",
				ExecutionDir:   workdir,
				SessionPath:    logPath,
				StartedAt:      startedAt,
				ObservedExitAt: startedAt.Add(time.Minute),
				Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
			})
			assert.Nil(t, direct.Usage)
			assert.Equal(t, "antigravity_session_is_subagent", direct.UsageCapture.Reason)
		}
	})

	t.Run("reports ambiguity with candidate details without setting Session", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		startedAt := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
		sessionName := "sync-conflict-op-3"
		prompt := sessionName + " - " + agent.RenderBootstrapPrompt()

		writeAntigravityFixtureDB(t, root, []antigravitySummaryFixture{
			{conversationID: "conv-a", workspaceDirs: []string{workdir}},
			{conversationID: "conv-b", workspaceDirs: []string{workdir}},
			{conversationID: "conv-sub", workspaceDirs: []string{workdir}, parentConversationID: "conv-a", nestingDepth: 1},
		})
		logA := writeAntigravityTranscript(t, root, "conv-a", startedAt.Add(time.Second), prompt)
		logB := writeAntigravityTranscript(t, root, "conv-b", startedAt.Add(5*time.Second), prompt)
		writeAntigravityTranscript(t, root, "conv-sub", startedAt.Add(2*time.Second), prompt)

		got := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    sessionName,
			StartedAt:      startedAt,
			ObservedExitAt: startedAt.Add(time.Minute),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})

		assert.Nil(t, got.Session)
		assert.Equal(t, taskstate.UsageCaptureAmbiguous, got.UsageCapture.Status)
		assert.Equal(t, "multiple_matching_antigravity_sessions", got.UsageCapture.Reason)
		assert.Equal(t, 2, got.UsageCapture.CandidateCount)
		require.Len(t, got.Candidates, 2)
		assert.Equal(t, "conv-a", got.Candidates[0].SessionID)
		assert.Equal(t, logA, got.Candidates[0].LogPath)
		assert.Equal(t, sessionName, got.Candidates[0].SessionName)
		assert.Equal(t, workdir, got.Candidates[0].CWD)
		assert.Equal(t, int64(1000), got.Candidates[0].StartOffsetMillis)
		assert.Equal(t, "conv-b", got.Candidates[1].SessionID)
		assert.Equal(t, logB, got.Candidates[1].LogPath)
		assert.Equal(t, int64(5000), got.Candidates[1].StartOffsetMillis)
	})

	t.Run("resolves default storage under isolated HOME", func(t *testing.T) {
		home := testutil.CanonicalTempDir(t)
		root := filepath.Join(home, ".gemini", "antigravity-cli")
		workdir := testutil.CanonicalTempDir(t)
		startedAt := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)
		sessionName := "Implementing op-4 Home"

		writeAntigravityFixtureDB(t, root, []antigravitySummaryFixture{
			{conversationID: "conv-home", workspaceDirs: []string{workdir}},
		})
		expectedLog := writeAntigravityTranscript(t, root, "conv-home", startedAt, sessionName+" - "+agent.RenderBootstrapPrompt())

		got := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    sessionName,
			StartedAt:      startedAt,
			ObservedExitAt: startedAt.Add(time.Minute),
			Env:            map[string]string{"HOME": home},
		})

		require.NotNil(t, got.Session)
		assert.Equal(t, "conv-home", got.Session.ID)
		assert.Equal(t, expectedLog, got.Session.LogPath)
	})

	t.Run("direct resumed capture validates log and preserves source session on failure", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		startedAt := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)

		writeAntigravityFixtureDB(t, root, []antigravitySummaryFixture{
			{conversationID: "conv-resumed", workspaceDirs: []string{workdir}},
			{conversationID: "conv-wrong-dir", workspaceDirs: []string{filepath.Join(workdir, "other")}},
		})
		logPath := writeAntigravityTranscript(t, root, "conv-resumed", startedAt.Add(-5*time.Minute), "Implementing op-5 - "+agent.RenderBootstrapPrompt())
		wrongDirLog := writeAntigravityTranscript(t, root, "conv-wrong-dir", startedAt.Add(-5*time.Minute), "Implementing op-5 - "+agent.RenderBootstrapPrompt())

		source := &taskstate.AgentSession{ID: "conv-resumed", LogPath: logPath}
		got := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			StartedAt:      startedAt,
			ObservedExitAt: startedAt.Add(time.Minute),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
			Launch:         &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: source},
		})
		require.Equal(t, source, got.Session)
		assert.Nil(t, got.Usage)
		assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
		assert.Equal(t, "resumed_session_has_no_incremental_usage", got.UsageCapture.Reason)

		wrongDirSource := &taskstate.AgentSession{ID: "conv-wrong-dir", LogPath: wrongDirLog}
		mismatch := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			StartedAt:      startedAt,
			ObservedExitAt: startedAt.Add(time.Minute),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
			Launch:         &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: wrongDirSource},
		})
		assert.Equal(t, wrongDirSource, mismatch.Session)
		assert.Equal(t, "antigravity_session_cwd_mismatch", mismatch.UsageCapture.Reason)

		require.NoError(t, os.Remove(logPath))
		missing := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			StartedAt:      startedAt,
			ObservedExitAt: startedAt.Add(time.Minute),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
			Launch:         &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: source},
		})
		assert.Equal(t, source, missing.Session)
		assert.Contains(t, missing.UsageCapture.Reason, "read_antigravity_session_failed")
	})

	t.Run("handles missing or corrupt storage and invalid env cleanly", func(t *testing.T) {
		workdir := testutil.CanonicalTempDir(t)
		startedAt := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)

		emptyRoot := testutil.CanonicalTempDir(t)
		missingDB := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness: "antigravity", ExecutionDir: workdir, StartedAt: startedAt,
			Env: map[string]string{"ANTIGRAVITY_CLI_DIR": emptyRoot},
		})
		assert.Nil(t, missingDB.Session)
		assert.Equal(t, "no_matching_antigravity_session", missingDB.UsageCapture.Reason)

		corruptRoot := testutil.CanonicalTempDir(t)
		require.NoError(t, os.WriteFile(filepath.Join(corruptRoot, "conversation_summaries.db"), []byte("not-sqlite"), 0o600))
		corrupt := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness: "antigravity", ExecutionDir: workdir, StartedAt: startedAt,
			Env: map[string]string{"ANTIGRAVITY_CLI_DIR": corruptRoot},
		})
		assert.Nil(t, corrupt.Session)
		assert.Contains(t, corrupt.UsageCapture.Reason, "read_antigravity_sessions_failed")

		badEnv := agent.CaptureUsage(agent.UsageCaptureOptions{
			Harness: "antigravity", ExecutionDir: workdir, StartedAt: startedAt,
			Env: map[string]string{"ANTIGRAVITY_CLI_DIR": "relative/path"},
		})
		assert.Nil(t, badEnv.Session)
		assert.Contains(t, badEnv.UsageCapture.Reason, "antigravity_home_unavailable")
	})
}

func installAntigravityFixture(t *testing.T, root, workdir, convID, fixtureName string) string {
	t.Helper()
	writeAntigravityFixtureDB(t, root, []antigravitySummaryFixture{
		{conversationID: convID, workspaceDirs: []string{workdir}},
	})
	dest := filepath.Join(root, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
	copySessionFixture(t, filepath.Join("antigravity", fixtureName), dest, workdir)
	return dest
}

func TestIntegrationAdapterContractAntigravitySessionFixtures(t *testing.T) {
	t.Run("multiturn additive usage and effort-suffix Gemini 4 Neon pricing", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := installAntigravityFixture(t, root, workdir, "agy-multiturn", "fresh_standard_multiturn.jsonl")

		opts := agent.UsageCaptureOptions{
			Harness:        "antigravity",
			Model:          "gemini-4-neon",
			ExecutionDir:   workdir,
			SessionName:    "Implementing op-1 Multiturn",
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 500_000_000, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		}
		got := agent.CaptureUsage(opts)

		require.NotNil(t, got.Session)
		assert.Equal(t, "agy-multiturn", got.Session.ID)
		assert.Equal(t, dest, got.Session.LogPath)
		assert.Equal(t, "gemini-4-neon-high", got.Model)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
		assert.Equal(t, "matched_antigravity_session", got.UsageCapture.Reason)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 12_000, CachedInputTokens: 10_000, OutputTokens: 800, TotalTokens: 22_800,
		}, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, work.UsageCostKindEstimatedAPIEquivalent, got.UsageCost.Kind)
		assert.Equal(t, int64(49_500), got.UsageCost.AmountMicroUSD)
		require.NotNil(t, got.UsageCost.Pricing)
		assert.Equal(t, "google", got.UsageCost.Pricing.Provider)
		assert.Equal(t, "gemini-4-neon", got.UsageCost.Pricing.Model)
		checkFinalUsageRecord(t, opts, dest, "2026-12-05T10:00:10Z", 10_500)
	})

	t.Run("includes CHECKPOINT compaction tokens inheriting prior model", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		installAntigravityFixture(t, root, workdir, "agy-checkpoint", "fresh_with_checkpoint.jsonl")

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    "Implementing op-2 Checkpoint",
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})

		require.NotNil(t, got.Usage)
		assert.Equal(t, "gemini-4-hydrogen-medium", got.Model)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 12_000, CachedInputTokens: 9_000, OutputTokens: 1_200, TotalTokens: 22_200,
		}, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, int64(27_675), got.UsageCost.AmountMicroUSD)
		assert.Equal(t, "gemini-4-hydrogen", got.UsageCost.Pricing.Model)
	})

	t.Run("slices fresh, interrupted, and resumed windows from one shared transcript", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := installAntigravityFixture(t, root, workdir, "agy-resumed", "resumed_shared_session.jsonl")
		collector := agent.NewUsageCollector()

		// Fresh Attempt 1 (10:00:00.650Z -> 10:05:00Z): steps 1 + 2 only.
		attempt1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    "Implementing op-3 Resumed",
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 650_000_000, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 5, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		require.NotNil(t, attempt1.Usage)
		assert.Equal(t, "gemini-4-carbon-high", attempt1.Model)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 12_000, CachedInputTokens: 10_000, OutputTokens: 900, TotalTokens: 22_900,
		}, attempt1.Usage)
		require.NotNil(t, attempt1.UsageCost)
		assert.Equal(t, int64(68_000), attempt1.UsageCost.AmountMicroUSD)
		assert.Equal(t, "2026-12-01", attempt1.UsageCost.Pricing.EffectiveDate)

		// Interrupted Attempt 1 reading recorded Session.LogPath directly (no ObservedExitAt, UpperBoundAt = 10:10:00.400Z).
		interrupted1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:      "antigravity",
			ExecutionDir: workdir,
			SessionPath:  dest,
			StartedAt:    time.Date(2026, 12, 5, 10, 0, 0, 650_000_000, time.UTC),
			UpperBoundAt: time.Date(2026, 12, 5, 10, 10, 0, 400_000_000, time.UTC),
			Env:          map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		assert.Equal(t, attempt1.Usage, interrupted1.Usage)
		assert.Equal(t, attempt1.UsageCost.AmountMicroUSD, interrupted1.UsageCost.AmountMicroUSD)

		// Resumed Attempt 2 (10:10:00.400Z -> 10:15:00Z): includes 10:10:00Z step 4 + 10:11:00Z CHECKPOINT, excludes 10:25:00Z.
		resume := agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 12, 5, 10, 10, 0, 400_000_000, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 15, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
			Launch: &taskstate.AgentLaunch{
				Mode:          taskstate.AgentLaunchResumed,
				SourceSession: attempt1.Session,
			},
		}
		attempt2 := collector.Capture(resume)
		require.NotNil(t, attempt2.Usage)
		assert.Equal(t, taskstate.UsageCaptureCaptured, attempt2.UsageCapture.Status)
		assert.Equal(t, "matched_resumed_antigravity_session", attempt2.UsageCapture.Reason)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 4_000, CachedInputTokens: 26_000, OutputTokens: 800, TotalTokens: 30_800,
		}, attempt2.Usage)
		require.NotNil(t, attempt2.UsageCost)
		assert.Equal(t, int64(37_200), attempt2.UsageCost.AmountMicroUSD)

		// A checkpoint without a timestamp cannot be assigned to either run.
		raw, err := os.ReadFile(dest)
		require.NoError(t, err)
		undated := bytes.Replace(raw, []byte(`"created_at":"2026-12-05T10:11:00Z",`), nil, 1)
		require.NoError(t, os.WriteFile(dest, undated, 0o600))
		assert.Equal(t, taskstate.UsageCaptureCaptured, collector.Capture(resume).UsageCapture.Status)
		resume.ForRecalculation = true
		unplaced := collector.Capture(resume)
		assert.Equal(t, taskstate.UsageCaptureUnknown, unplaced.UsageCapture.Status)
		assert.Contains(t, unplaced.UsageCapture.Reason, "timestamp")
		assert.Nil(t, unplaced.Usage)
		assert.Nil(t, unplaced.UsageCost)
	})

	t.Run("tolerates unterminated truncated tail and rejects newline-terminated malformed final record", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := installAntigravityFixture(t, root, workdir, "agy-truncated", "truncated_trailing_line.jsonl")
		raw, err := os.ReadFile(dest)
		require.NoError(t, err)
		require.False(t, bytes.HasSuffix(raw, []byte("\n")), "truncated fixture must remain unterminated")

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:      "antigravity",
			ExecutionDir: workdir,
			SessionName:  "Implementing op-4 Interrupted",
			StartedAt:    time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			Env:          map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})

		require.NotNil(t, got.Usage)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
		assert.Equal(t, "gemini-4-neon-low", got.Model)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 5_000, CachedInputTokens: 2_000, OutputTokens: 300, TotalTokens: 7_300,
		}, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, int64(19_800), got.UsageCost.AmountMicroUSD)

		// Terminating that malformed final record with a newline makes it a complete corrupt JSONL record,
		// which must be rejected even at EOF with no following lines.
		corruptRoot := testutil.CanonicalTempDir(t)
		writeAntigravityFixtureDB(t, corruptRoot, []antigravitySummaryFixture{
			{conversationID: "agy-corrupt-final", workspaceDirs: []string{workdir}},
		})
		corruptDest := filepath.Join(corruptRoot, "brain", "agy-corrupt-final", ".system_generated", "logs", "transcript.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(corruptDest), 0o755))
		require.NoError(t, os.WriteFile(corruptDest, append(bytes.Clone(raw), '\n'), 0o600))

		corrupt := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:      "antigravity",
			ExecutionDir: workdir,
			SessionName:  "Implementing op-4 Interrupted",
			StartedAt:    time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			Env:          map[string]string{"ANTIGRAVITY_CLI_DIR": corruptRoot},
		})
		assert.Nil(t, corrupt.Session)
		assert.Nil(t, corrupt.Usage)
		assert.Nil(t, corrupt.UsageCost)
		assert.Equal(t, taskstate.UsageCaptureUnknown, corrupt.UsageCapture.Status)
		assert.Contains(t, corrupt.UsageCapture.Reason, "read_antigravity_session_failed")
		assert.Contains(t, corrupt.UsageCapture.Reason, "decode antigravity transcript record")

		// Direct SessionPath capture must likewise reject a newline-terminated malformed final record.
		directCorrupt := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:      "antigravity",
			ExecutionDir: workdir,
			SessionPath:  corruptDest,
			StartedAt:    time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			Env:          map[string]string{"ANTIGRAVITY_CLI_DIR": corruptRoot},
		})
		assert.Nil(t, directCorrupt.Usage)
		assert.Nil(t, directCorrupt.UsageCost)
		assert.Equal(t, taskstate.UsageCaptureUnknown, directCorrupt.UsageCapture.Status)
		assert.Contains(t, directCorrupt.UsageCapture.Reason, "read_antigravity_session_failed")
		assert.Contains(t, directCorrupt.UsageCapture.Reason, "decode antigravity transcript record")
	})

	t.Run("prices Claude 5.5 turns with effort suffixes and 1.25x cache-write threshold", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		installAntigravityFixture(t, root, workdir, "agy-claude", "fresh_effort_suffix_claude.jsonl")

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    "Implementing op-5 Claude Effort",
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})

		require.NotNil(t, got.Usage)
		assert.Equal(t, "claude-sonnet-5-5-max", got.Model)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 1_400, CachedInputTokens: 2_000, OutputTokens: 300, TotalTokens: 3_700,
		}, got.Usage)
		require.NotNil(t, got.UsageCost)
		assert.Equal(t, int64(8_300), got.UsageCost.AmountMicroUSD)
		require.NotNil(t, got.UsageCost.Pricing)
		assert.Equal(t, "anthropic", got.UsageCost.Pricing.Provider)
		assert.Equal(t, "aggregate", got.UsageCost.Pricing.Model)
		assert.Equal(t, "standard", got.UsageCost.Pricing.ServiceTier)
		assert.Empty(t, got.UsageCost.Pricing.EffectiveDate)
		assert.Empty(t, got.UsageCost.Pricing.InputUSDPerMillionTokens)
		assert.Empty(t, got.UsageCost.Pricing.CachedUSDPerMillionTokens)
		assert.Empty(t, got.UsageCost.Pricing.OutputUSDPerMillionTokens)
		assert.Equal(t, "Anthropic API pricing", got.UsageCost.Pricing.Source)
		require.Len(t, got.UsageCost.PricingContributors, 2)
		assert.Equal(t, "anthropic", got.UsageCost.PricingContributors[0].Provider)
		assert.Equal(t, "claude-opus-5-5", got.UsageCost.PricingContributors[0].Model)
		assert.Equal(t, "2026-09-22", got.UsageCost.PricingContributors[0].EffectiveDate)
		assert.Equal(t, "4", got.UsageCost.PricingContributors[0].InputUSDPerMillionTokens)
		assert.Equal(t, "0.2", got.UsageCost.PricingContributors[0].CachedUSDPerMillionTokens)
		assert.Equal(t, "20", got.UsageCost.PricingContributors[0].OutputUSDPerMillionTokens)
		assert.Equal(t, "anthropic", got.UsageCost.PricingContributors[1].Provider)
		assert.Equal(t, "claude-sonnet-5-5", got.UsageCost.PricingContributors[1].Model)
		assert.Equal(t, "2026-09-28", got.UsageCost.PricingContributors[1].EffectiveDate)
		assert.Equal(t, "2", got.UsageCost.PricingContributors[1].InputUSDPerMillionTokens)
		assert.Equal(t, "0.1", got.UsageCost.PricingContributors[1].CachedUSDPerMillionTokens)
		assert.Equal(t, "10", got.UsageCost.PricingContributors[1].OutputUSDPerMillionTokens)
		assert.Contains(t, got.UsageCost.Notes, "5m cache-write rate (1.25x input)")
		assert.Contains(t, got.UsageCost.Notes, "multiple turn models")

		// Verify the exact 512-token inclusive Anthropic cache-write boundary independently
		// of the 3,000-token multi-model fixture above (catching regression to 1,024 or >512).
		for _, tc := range []struct {
			name               string
			convID             string
			inputTokens        int
			cacheReadTokens    int
			wantAmount         int64
			wantCacheWriteNote bool
		}{
			{
				name:               "below 512 threshold uses ordinary input rate without caveat",
				convID:             "agy-claude-511",
				inputTokens:        311,
				cacheReadTokens:    200,   // total input = 511 < 512
				wantAmount:         3_284, // 311*$4 (1_244) + 200*$0.20 (40) + 100*$20 (2_000)
				wantCacheWriteNote: false,
			},
			{
				name:               "at inclusive 512 threshold applies 1.25x cache-write rate and caveat",
				convID:             "agy-claude-512",
				inputTokens:        312,
				cacheReadTokens:    200,   // total input = 512 >= 512 (and < 1,024)
				wantAmount:         3_600, // 312*$5 (1_560) + 200*$0.20 (40) + 100*$20 (2_000)
				wantCacheWriteNote: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dest := filepath.Join(root, "brain", tc.convID, ".system_generated", "logs", "transcript.jsonl")
				require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
				content := fmt.Sprintf(
					`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-05T10:00:00Z","content":"<USER_REQUEST>\nImplementing op-5 boundary\n</USER_REQUEST>"}`+"\n"+
						`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-05T10:00:05Z","model":"claude-opus-5-5-xhigh","input_tokens":%d,"cache_read_tokens":%d,"output_tokens":100}`+"\n",
					tc.inputTokens, tc.cacheReadTokens,
				)
				require.NoError(t, os.WriteFile(dest, []byte(content), 0o600))

				boundary := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
					Harness:        "antigravity",
					ExecutionDir:   workdir,
					SessionPath:    dest,
					StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
					ObservedExitAt: time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC),
					Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
				})

				require.NotNil(t, boundary.Usage)
				require.NotNil(t, boundary.UsageCost)
				assert.Equal(t, tc.wantAmount, boundary.UsageCost.AmountMicroUSD)
				require.NotNil(t, boundary.UsageCost.Pricing)
				assert.Equal(t, "anthropic", boundary.UsageCost.Pricing.Provider)
				assert.Equal(t, "claude-opus-5-5", boundary.UsageCost.Pricing.Model)
				if tc.wantCacheWriteNote {
					assert.Contains(t, boundary.UsageCost.Notes, "5m cache-write rate (1.25x input)")
				} else {
					assert.NotContains(t, boundary.UsageCost.Notes, "5m cache-write rate (1.25x input)")
					assert.NotContains(t, boundary.UsageCost.Notes, "cache-write")
				}
			})
		}
	})

	t.Run("preserves all distinct contributors across mixed providers without duplicating repeated models", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		installAntigravityFixture(t, root, workdir, "agy-mixed-providers", "fresh_mixed_providers.jsonl")

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    "Implementing op-10 Mixed Providers",
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})

		require.NotNil(t, got.Usage)
		assert.Equal(t, "gemini-4-neon-low", got.Model)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 4_000, CachedInputTokens: 2_000, OutputTokens: 350, TotalTokens: 6_350,
		}, got.Usage)
		require.NotNil(t, got.UsageCost)
		// Turn 1 (gemini-4-neon $3/$0.15/$15): 2k*3 (6000) + 1k*0.15 (150) + 100*15 (1500) = 7_650
		// Turn 2 (claude-opus-5-5 $4/$5 CW/$0.20/$20, totalIn=2000>=512): 1k*5 (5000) + 1k*0.20 (200) + 200*20 (4000) = 9_200
		// Turn 3 (gemini-4-neon $3/$0.15/$15): 1k*3 (3000) + 50*15 (750) = 3_750
		// Total = 20_600 micro-USD.
		assert.Equal(t, int64(20_600), got.UsageCost.AmountMicroUSD)
		assert.Equal(t, "Google Gemini API pricing; Anthropic API pricing", got.UsageCost.Source)
		require.NotNil(t, got.UsageCost.Pricing)
		assert.Equal(t, "aggregate", got.UsageCost.Pricing.Provider)
		assert.Equal(t, "aggregate", got.UsageCost.Pricing.Model)
		assert.Equal(t, "standard", got.UsageCost.Pricing.ServiceTier)
		assert.Empty(t, got.UsageCost.Pricing.EffectiveDate)
		assert.Empty(t, got.UsageCost.Pricing.InputUSDPerMillionTokens)
		assert.Empty(t, got.UsageCost.Pricing.CachedUSDPerMillionTokens)
		assert.Empty(t, got.UsageCost.Pricing.OutputUSDPerMillionTokens)
		assert.Equal(t, "Google Gemini API pricing; Anthropic API pricing", got.UsageCost.Pricing.Source)
		assert.Equal(t,
			"https://ai.google.dev/gemini-api/docs/pricing; https://platform.claude.com/docs/en/about-claude/pricing",
			got.UsageCost.Pricing.SourceURL,
		)
		require.Len(t, got.UsageCost.PricingContributors, 2)
		assert.Equal(t, "google", got.UsageCost.PricingContributors[0].Provider)
		assert.Equal(t, "gemini-4-neon", got.UsageCost.PricingContributors[0].Model)
		assert.Equal(t, "2026-11-18", got.UsageCost.PricingContributors[0].EffectiveDate)
		assert.Equal(t, "3", got.UsageCost.PricingContributors[0].InputUSDPerMillionTokens)
		assert.Equal(t, "0.15", got.UsageCost.PricingContributors[0].CachedUSDPerMillionTokens)
		assert.Equal(t, "15", got.UsageCost.PricingContributors[0].OutputUSDPerMillionTokens)
		assert.Equal(t, "Google Gemini API pricing", got.UsageCost.PricingContributors[0].Source)
		assert.Equal(t, "anthropic", got.UsageCost.PricingContributors[1].Provider)
		assert.Equal(t, "claude-opus-5-5", got.UsageCost.PricingContributors[1].Model)
		assert.Equal(t, "2026-09-22", got.UsageCost.PricingContributors[1].EffectiveDate)
		assert.Equal(t, "4", got.UsageCost.PricingContributors[1].InputUSDPerMillionTokens)
		assert.Equal(t, "0.2", got.UsageCost.PricingContributors[1].CachedUSDPerMillionTokens)
		assert.Equal(t, "20", got.UsageCost.PricingContributors[1].OutputUSDPerMillionTokens)
		assert.Equal(t, "Anthropic API pricing", got.UsageCost.PricingContributors[1].Source)
		assert.Contains(t, got.UsageCost.Notes, "5m cache-write rate (1.25x input)")
		assert.Contains(t, got.UsageCost.Notes, "multiple turn models")
	})

	t.Run("captures usage for unpriced orchestrator model while leaving cost unknown", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		installAntigravityFixture(t, root, workdir, "agy-unpriced", "fresh_unpriced_model.jsonl")

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    "Implementing op-6 Unpriced",
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})

		require.NotNil(t, got.Session)
		require.NotNil(t, got.Usage)
		assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
		assert.Equal(t, "gemini-pro-orchestrator-high", got.Model)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 4_000, CachedInputTokens: 1_000, OutputTokens: 250, TotalTokens: 5_250,
		}, got.Usage)
		assert.Nil(t, got.UsageCost)
		assert.Equal(t, agent.UsageCostUnknownPricingMetadataMissing, got.UsageCostUnknownReason)

		mixedRoot := testutil.CanonicalTempDir(t)
		installAntigravityFixture(t, mixedRoot, workdir, "agy-unpriced-then-priced", "fresh_unpriced_then_priced.jsonl")

		mixed := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    "Implementing op-6 Mixed Unpriced",
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": mixedRoot},
		})

		require.NotNil(t, mixed.Session)
		require.NotNil(t, mixed.Usage)
		assert.Equal(t, taskstate.UsageCaptureCaptured, mixed.UsageCapture.Status)
		assert.Equal(t, "gemini-4-neon-high", mixed.Model)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 6_000, CachedInputTokens: 4_000, OutputTokens: 400, TotalTokens: 10_400,
		}, mixed.Usage)
		assert.Nil(t, mixed.UsageCost)
		assert.Equal(t, agent.UsageCostUnknownPricingMetadataMissing, mixed.UsageCostUnknownReason)
	})

	t.Run("leaves session with no token-bearing steps as unknown usage", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		installAntigravityFixture(t, root, workdir, "agy-notokens", "fresh_no_token_usage.jsonl")

		got := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionName:    "Implementing op-7 NoTokens",
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})

		require.NotNil(t, got.Session)
		assert.Equal(t, "agy-notokens", got.Session.ID)
		assert.Nil(t, got.Usage)
		assert.Nil(t, got.UsageCost)
		assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
		assert.Equal(t, "matching_antigravity_session_has_no_token_usage", got.UsageCapture.Reason)
	})

	t.Run("reads recorded Session.LogPath directly without DB and rejects mid-file corruption", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		// Write transcript directly without creating conversation_summaries.db.
		dest := filepath.Join(root, "brain", "agy-direct", ".system_generated", "logs", "transcript.jsonl")
		copySessionFixture(t, filepath.Join("antigravity", "fresh_standard_multiturn.jsonl"), dest, workdir)

		direct := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionPath:    dest,
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		require.NotNil(t, direct.Session)
		assert.Equal(t, "agy-direct", direct.Session.ID)
		assert.Equal(t, dest, direct.Session.LogPath)
		assert.Equal(t, taskstate.UsageCaptureCaptured, direct.UsageCapture.Status)
		require.NotNil(t, direct.Usage)
		assert.Equal(t, 22_800, direct.Usage.TotalTokens)
		require.NotNil(t, direct.UsageCost)
		assert.Equal(t, int64(49_500), direct.UsageCost.AmountMicroUSD)

		// Mid-file malformed JSON followed by another line must fail rather than dropping corrupt lines.
		corruptDest := filepath.Join(root, "brain", "agy-corrupt", ".system_generated", "logs", "transcript.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(corruptDest), 0o755))
		corruptContent := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-05T10:00:00Z","content":"<USER_REQUEST>\nImplementing op-8\n</USER_REQUEST>"}` + "\n" +
			`{"step_index":1,"type":"PLANNER_RESPONSE",BROKEN` + "\n" +
			`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-05T10:00:10Z","model":"gemini-4-neon-high","input_tokens":100,"cache_read_tokens":0,"output_tokens":20}` + "\n"
		require.NoError(t, os.WriteFile(corruptDest, []byte(corruptContent), 0o600))

		corrupt := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:      "antigravity",
			ExecutionDir: workdir,
			SessionPath:  corruptDest,
			StartedAt:    time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			Env:          map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		assert.Nil(t, corrupt.Usage)
		assert.Equal(t, taskstate.UsageCaptureUnknown, corrupt.UsageCapture.Status)
		assert.Contains(t, corrupt.UsageCapture.Reason, "read_antigravity_session_failed")
	})

	t.Run("selects gemini-4-carbon pre/post Dec 1 2026 rate by execution UTC start date", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		dest := filepath.Join(root, "brain", "agy-carbon", ".system_generated", "logs", "transcript.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		content := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-30T23:55:00Z","content":"<USER_REQUEST>\nImplementing op-9\n</USER_REQUEST>"}` + "\n" +
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T23:55:05Z","model":"gemini-4-carbon-high","input_tokens":10000,"cache_read_tokens":5000,"output_tokens":500}` + "\n"
		require.NoError(t, os.WriteFile(dest, []byte(content), 0o600))

		preDec := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionPath:    dest,
			StartedAt:      time.Date(2026, 11, 30, 23, 55, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 11, 30, 23, 56, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		require.NotNil(t, preDec.UsageCost)
		// Pre-Dec 1 ($2/$0.10/$10): 10k*2 (20k) + 5k*0.10 (500) + 500*10 (5k) = 25_500 micro-USD.
		assert.Equal(t, int64(25_500), preDec.UsageCost.AmountMicroUSD)
		assert.Equal(t, "2026-10-28", preDec.UsageCost.Pricing.EffectiveDate)

		postDecDest := filepath.Join(root, "brain", "agy-carbon-post", ".system_generated", "logs", "transcript.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(postDecDest), 0o755))
		postContent := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-01T00:05:00Z","content":"<USER_REQUEST>\nImplementing op-9\n</USER_REQUEST>"}` + "\n" +
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-01T00:05:05Z","model":"gemini-4-carbon-high","input_tokens":10000,"cache_read_tokens":5000,"output_tokens":500}` + "\n"
		require.NoError(t, os.WriteFile(postDecDest, []byte(postContent), 0o600))

		postDec := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			ExecutionDir:   workdir,
			SessionPath:    postDecDest,
			StartedAt:      time.Date(2026, 12, 1, 0, 5, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 1, 0, 6, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		require.NotNil(t, postDec.UsageCost)
		// Post-Dec 1 ($4/$0.20/$20): 10k*4 (40k) + 5k*0.20 (1k) + 500*20 (10k) = 51_000 micro-USD.
		assert.Equal(t, int64(51_000), postDec.UsageCost.AmountMicroUSD)
		assert.Equal(t, "2026-12-01", postDec.UsageCost.Pricing.EffectiveDate)
	})

	t.Run("rolls up transitive subagents across conversation_parents and parent_conversation_id with mixed models and resumed windows", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)

		writeAntigravityFixtureDBWithParents(t, root, []antigravitySummaryFixture{
			{conversationID: "agy-parent-root", workspaceDirs: []string{workdir}},
			{conversationID: "agy-sub-1", workspaceDirs: []string{workdir}, parentConversationID: "agy-parent-root", nestingDepth: 1},
			// Present in summaries with empty parent_conversation_id and depth 0, but linked in conversation_parents.
			{conversationID: "agy-sub-2", workspaceDirs: []string{workdir}},
			{conversationID: "agy-other-root", workspaceDirs: []string{workdir}},
			{conversationID: "agy-sub-other", workspaceDirs: []string{workdir}, parentConversationID: "agy-other-root", nestingDepth: 1},
		}, []antigravityParentFixture{
			// Depth-2 grandchild only in conversation_parents (absent from conversation_summaries).
			{conversationID: "agy-sub-1-a", parentID: "agy-sub-1"},
			{conversationID: "agy-sub-2", parentID: "agy-parent-root"},
			// Missing transcript file on disk must be skipped cleanly.
			{conversationID: "agy-sub-missing", parentID: "agy-parent-root"},
			// Cycle edges must terminate without looping or double-counting.
			{conversationID: "agy-cycle-a", parentID: "agy-sub-1"},
			{conversationID: "agy-cycle-b", parentID: "agy-cycle-a"},
		})

		installTranscript := func(convID, fixtureName string) string {
			dest := filepath.Join(root, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
			copySessionFixture(t, filepath.Join("antigravity", fixtureName), dest, workdir)
			return dest
		}
		parentLog := installTranscript("agy-parent-root", "parent_with_subagents.jsonl")
		installTranscript("agy-sub-1", "subagent_child_hydrogen.jsonl")
		installTranscript("agy-sub-1-a", "subagent_grandchild_carbon_claude.jsonl")
		installTranscript("agy-sub-2", "subagent_child_attempt2.jsonl")
		writeAntigravityTranscript(t, root, "agy-sub-other", time.Date(2026, 12, 5, 10, 1, 0, 0, time.UTC), "unrelated subagent")

		collector := agent.NewUsageCollector()

		// Fresh Attempt 1 (10:00:00.650Z -> 10:05:00Z): parent step 1 + sub-1 steps 1&2 + grandchild 1a steps 0&1.
		attempt1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			Model:          "gemini-4-neon",
			ExecutionDir:   workdir,
			SessionName:    "Implementing op-20 Subagents",
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 650_000_000, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 5, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		require.NotNil(t, attempt1.Session)
		assert.Equal(t, "agy-parent-root", attempt1.Session.ID)
		assert.Equal(t, parentLog, attempt1.Session.LogPath)
		assert.Equal(t, "gemini-4-neon-high", attempt1.Model, "parent observed model must not be overwritten by subagents")
		assert.Equal(t, taskstate.UsageCaptureCaptured, attempt1.UsageCapture.Status)
		assert.Equal(t, "matched_antigravity_session", attempt1.UsageCapture.Reason)
		assert.Equal(t, 1, attempt1.UsageCapture.CandidateCount)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 24_000, CachedInputTokens: 13_000, OutputTokens: 1_600, TotalTokens: 38_600,
		}, attempt1.Usage)
		require.NotNil(t, attempt1.UsageCost)
		// Parent (gemini-4-neon): 38_100
		// Sub 1 (gemini-4-hydrogen, step 1 + CHECKPOINT): 16_950
		// Grandchild 1a (gemini-4-carbon post-Dec 1: 22_400 + claude-sonnet-5-5 5m CW: 7_100): 29_500
		// Total = 84_550 micro-USD.
		assert.Equal(t, int64(84_550), attempt1.UsageCost.AmountMicroUSD)
		require.NotNil(t, attempt1.UsageCost.Pricing)
		assert.Equal(t, "aggregate", attempt1.UsageCost.Pricing.Provider)
		assert.Equal(t, "aggregate", attempt1.UsageCost.Pricing.Model)
		require.Len(t, attempt1.UsageCost.PricingContributors, 4)
		assert.Equal(t, "gemini-4-neon", attempt1.UsageCost.PricingContributors[0].Model)
		assert.Equal(t, "gemini-4-hydrogen", attempt1.UsageCost.PricingContributors[1].Model)
		assert.Equal(t, "gemini-4-carbon", attempt1.UsageCost.PricingContributors[2].Model)
		assert.Equal(t, "2026-12-01", attempt1.UsageCost.PricingContributors[2].EffectiveDate)
		assert.Equal(t, "claude-sonnet-5-5", attempt1.UsageCost.PricingContributors[3].Model)
		assert.Contains(t, attempt1.UsageCost.Notes, "5m cache-write rate (1.25x input)")
		assert.Contains(t, attempt1.UsageCost.Notes, "multiple turn models")

		// Interrupted Attempt 1 via direct SessionPath with UpperBoundAt=10:10:00.400Z matches Attempt 1 exactly.
		interrupted1 := collector.Capture(agent.UsageCaptureOptions{
			Harness:      "antigravity",
			Model:        "gemini-4-neon",
			ExecutionDir: workdir,
			SessionPath:  parentLog,
			StartedAt:    time.Date(2026, 12, 5, 10, 0, 0, 650_000_000, time.UTC),
			UpperBoundAt: time.Date(2026, 12, 5, 10, 10, 0, 400_000_000, time.UTC),
			Env:          map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		assert.Equal(t, attempt1.Usage, interrupted1.Usage)
		require.NotNil(t, interrupted1.UsageCost)
		assert.Equal(t, attempt1.UsageCost.AmountMicroUSD, interrupted1.UsageCost.AmountMicroUSD)

		// Resumed Attempt 2 (10:10:00.400Z -> 10:15:00Z): parent step 2 + sub-1 step 3 + sub-2 step 1 only.
		attempt2 := collector.Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			Model:          "gemini-4-neon",
			ExecutionDir:   workdir,
			StartedAt:      time.Date(2026, 12, 5, 10, 10, 0, 400_000_000, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 15, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
			Launch: &taskstate.AgentLaunch{
				Mode:          taskstate.AgentLaunchResumed,
				SourceSession: attempt1.Session,
			},
		})
		require.NotNil(t, attempt2.Session)
		assert.Equal(t, "agy-parent-root", attempt2.Session.ID)
		assert.Equal(t, parentLog, attempt2.Session.LogPath)
		assert.Equal(t, "gemini-4-neon-high", attempt2.Model)
		assert.Equal(t, taskstate.UsageCaptureCaptured, attempt2.UsageCapture.Status)
		assert.Equal(t, "matched_resumed_antigravity_session", attempt2.UsageCapture.Reason)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 7_000, CachedInputTokens: 19_000, OutputTokens: 800, TotalTokens: 26_800,
		}, attempt2.Usage)
		require.NotNil(t, attempt2.UsageCost)
		// Parent step 2 (gemini-4-neon): 19_500
		// Sub 1 step 3 (gemini-4-hydrogen): 5_100
		// Sub 2 step 1 (claude-opus-5-5 5m CW): 9_200
		// Total = 33_800 micro-USD.
		assert.Equal(t, int64(33_800), attempt2.UsageCost.AmountMicroUSD)
		require.Len(t, attempt2.UsageCost.PricingContributors, 3)
		assert.Equal(t, "gemini-4-neon", attempt2.UsageCost.PricingContributors[0].Model)
		assert.Equal(t, "gemini-4-hydrogen", attempt2.UsageCost.PricingContributors[1].Model)
		assert.Equal(t, "claude-opus-5-5", attempt2.UsageCost.PricingContributors[2].Model)
	})

	t.Run("prices subagent with effective-dated rate and leaves unpriced or model-less subagent as unknown cost", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)

		writeAntigravityFixtureDBWithParents(t, root, []antigravitySummaryFixture{
			{conversationID: "agy-pre-root", workspaceDirs: []string{workdir}},
			{conversationID: "agy-unpriced-root", workspaceDirs: []string{workdir}},
		}, []antigravityParentFixture{
			{conversationID: "agy-pre-sub", parentID: "agy-pre-root"},
			{conversationID: "agy-unpriced-sub", parentID: "agy-unpriced-root"},
		})

		writeRaw := func(convID, content string) string {
			dest := filepath.Join(root, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
			require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
			require.NoError(t, os.WriteFile(dest, []byte(content), 0o600))
			return dest
		}
		preRootLog := writeRaw("agy-pre-root",
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-30T10:00:00Z","content":"<USER_REQUEST>\nImplementing op-21 PreDec\n</USER_REQUEST>"}`+"\n"+
				`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:00:10Z","model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":0,"output_tokens":100}`+"\n",
		)
		writeRaw("agy-pre-sub",
			`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:00:20Z","model":"gemini-4-carbon-low","input_tokens":10000,"cache_read_tokens":5000,"output_tokens":500}`+"\n",
		)

		preGot := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			Model:          "gemini-4-neon",
			ExecutionDir:   workdir,
			SessionPath:    preRootLog,
			StartedAt:      time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 11, 30, 10, 5, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		require.NotNil(t, preGot.Usage)
		assert.Equal(t, 16_600, preGot.Usage.TotalTokens)
		require.NotNil(t, preGot.UsageCost)
		// Parent (gemini-4-neon): 1k*$3 (3k) + 100*$15 (1.5k) = 4_500
		// Subagent (gemini-4-carbon pre-Dec 1: $2/$0.10/$10): 10k*$2 (20k) + 5k*$0.10 (500) + 500*$10 (5k) = 25_500
		assert.Equal(t, int64(30_000), preGot.UsageCost.AmountMicroUSD)
		require.Len(t, preGot.UsageCost.PricingContributors, 2)
		assert.Equal(t, "gemini-4-carbon", preGot.UsageCost.PricingContributors[1].Model)
		assert.Equal(t, "2026-10-28", preGot.UsageCost.PricingContributors[1].EffectiveDate)

		unpricedRootLog := writeRaw("agy-unpriced-root",
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-05T10:00:00Z","content":"<USER_REQUEST>\nImplementing op-22 UnpricedSub\n</USER_REQUEST>"}`+"\n"+
				`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-05T10:00:10Z","model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":0,"output_tokens":100}`+"\n",
		)
		writeRaw("agy-unpriced-sub",
			`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-05T10:00:20Z","input_tokens":2000,"cache_read_tokens":0,"output_tokens":200}`+"\n",
		)
		unpricedGot := agent.NewUsageCollector().Capture(agent.UsageCaptureOptions{
			Harness:        "antigravity",
			Model:          "gemini-4-neon",
			ExecutionDir:   workdir,
			SessionPath:    unpricedRootLog,
			StartedAt:      time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
			ObservedExitAt: time.Date(2026, 12, 5, 10, 5, 0, 0, time.UTC),
			Env:            map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		})
		require.NotNil(t, unpricedGot.Usage)
		assert.Equal(t, 3_300, unpricedGot.Usage.TotalTokens)
		assert.Nil(t, unpricedGot.UsageCost)
		assert.Equal(t, agent.UsageCostUnknownPricingMetadataMissing, unpricedGot.UsageCostUnknownReason)
	})
}
