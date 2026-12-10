package agent_test

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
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

func TestUsageCollectorAntigravitySessionMatching(t *testing.T) {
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
		assert.Nil(t, got.Usage)
		assert.Nil(t, got.UsageCost)
		assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
		assert.Equal(t, 1, got.UsageCapture.CandidateCount)
		assert.True(t, agent.IsSessionOnlyCapture("antigravity", got))
	})

	t.Run("ignores subagent conversations when no top-level match exists", func(t *testing.T) {
		root := testutil.CanonicalTempDir(t)
		workdir := testutil.CanonicalTempDir(t)
		startedAt := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
		sessionName := "Reviewing op-2 Check"
		prompt := sessionName + " - " + agent.RenderBootstrapPrompt()

		writeAntigravityFixtureDB(t, root, []antigravitySummaryFixture{
			{conversationID: "sub-1", workspaceDirs: []string{workdir}, parentConversationID: "parent-1"},
			{conversationID: "sub-2", workspaceDirs: []string{workdir}, nestingDepth: 2},
		})
		writeAntigravityTranscript(t, root, "sub-1", startedAt, prompt)
		writeAntigravityTranscript(t, root, "sub-2", startedAt, prompt)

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
		assert.True(t, agent.IsSessionOnlyCapture("antigravity", got))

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
		assert.False(t, agent.IsSessionOnlyCapture("antigravity", mismatch))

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
		assert.False(t, agent.IsSessionOnlyCapture("antigravity", missing))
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
