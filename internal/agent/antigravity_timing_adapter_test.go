//go:build integration

package agent_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
)

func TestIntegrationAdapterContractAntigravityConversationTiming(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	start := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	summaries := []antigravitySummaryFixture{
		{conversationID: "parent", workspaceDirs: []string{root}},
		{conversationID: "child", parentConversationID: "parent"},
	}
	summaryPath := writeAntigravityFixtureDB(t, root, summaries)
	db := writeTimedConversation(t, root, "parent", start, []agyStepFixture{
		{kind: "USER_INPUT", created: 100},
		{kind: "PLANNER_RESPONSE", created: 200, end: 2000, calls: []string{"run_command", "read_file", "ask_question"}},
		{kind: "GENERIC", tool: "run_command", created: 1200, start: 2200, end: 9200, wait: 4000, resume: 8000},
		{kind: "GENERIC", tool: "read_file", created: 1400, start: 3000, end: 5000},
		{kind: "GENERIC", tool: "ask_question", created: 1700, start: 9500, end: 15500, wait: 9510, resume: 15490},
		{kind: "PLANNER_RESPONSE", created: 15600, end: 18100},
		{kind: "USER_INPUT", created: 25200},
		{kind: "PLANNER_RESPONSE", created: 25300, end: 27200},
		{kind: "USER_INPUT", created: 30500},
		{kind: "PLANNER_RESPONSE", created: 31700, end: 34750},
	})
	child := writeTimedConversation(t, root, "child", start, []agyStepFixture{
		{kind: "USER_INPUT", created: 3500},
		{kind: "PLANNER_RESPONSE", created: 3600, end: 5900, calls: []string{"edit_file"}},
		{kind: "GENERIC", tool: "edit_file", created: 5000, start: 6000, end: 9000},
		{kind: "PLANNER_RESPONSE", created: 9100, end: 12500},
		{kind: "USER_INPUT", created: 31100},
		{kind: "PLANNER_RESPONSE", created: 31200, end: 31900, calls: []string{"read_file"}},
		{kind: "GENERIC", tool: "read_file", created: 31500, start: 32000, end: 33000},
		{kind: "PLANNER_RESPONSE", created: 33100, end: 34100},
	})
	fresh := agent.UsageCaptureOptions{
		Harness: "antigravity", ExecutionDir: root, Env: map[string]string{"ANTIGRAVITY_CLI_DIR": root},
		StartedAt: start, UpperBoundAt: start.Add(30500 * time.Millisecond),
	}
	collector := agent.NewUsageCollector()
	got := collector.Capture(fresh)
	require.NotNil(t, got.Session)
	require.NotNil(t, got.UsageCost)
	require.NotNil(t, got.Usage)
	require.Equal(t, 500, got.Usage.TotalTokens)
	// Working [0.1,12.5), [15.5,18.1), [25.2,27.2); tools [2.2,5), [6,9.2).
	require.Equal(t, &work.ExecutionTiming{WorkingMillis: 17000, ToolMillis: 6000}, got.Timing)
	assert.Equal(t, int64(11000), got.Timing.AgentMillis())

	// The transcript resumes logging after exit. A later record cannot
	// establish that the preceding window contains all of its turns.
	childLog := filepath.Join(root, "brain", "child", ".system_generated", "logs", "transcript.jsonl")
	for _, tc := range []struct {
		name, path string
		first, end int
		tokens     int
		cost       int64
	}{
		{"missing final root turn before exit", got.Session.LogPath, 6, 8, 400, 1200},
		{"missing only child turn before exit", childLog, 0, 4, 300, 900},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, err := os.ReadFile(tc.path)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, os.WriteFile(tc.path, log, 0o600)) })
			lines := bytes.SplitAfter(log, []byte("\n"))
			incomplete := bytes.Join(slices.Delete(lines, tc.first, tc.end), nil)
			require.NoError(t, os.WriteFile(tc.path, incomplete, 0o600))

			opts := fresh
			opts.ObservedExitAt = start.Add(28 * time.Second)
			partial := collector.Capture(opts)
			assert.Nil(t, partial.Timing)
			require.NotNil(t, partial.Usage)
			assert.Equal(t, tc.tokens, partial.Usage.TotalTokens)
			require.NotNil(t, partial.UsageCost)
			assert.Equal(t, tc.cost, partial.UsageCost.AmountMicroUSD)
		})
	}

	// Doctor can still price the recorded root transcript without reliable
	// attribution. Reopen with a new collector to read each index.
	direct := fresh
	direct.SessionPath = got.Session.LogPath
	checkRootOnly := func(t *testing.T) {
		partial := agent.CaptureUsage(direct)
		assert.Nil(t, partial.Timing)
		assert.Equal(t, got.Session, partial.Session)
		require.NotNil(t, partial.Usage)
		assert.Equal(t, 300, partial.Usage.TotalTokens)
		require.NotNil(t, partial.UsageCost)
		assert.Equal(t, int64(900), partial.UsageCost.AmountMicroUSD)
	}
	require.NoError(t, os.Remove(summaryPath))
	t.Run("missing summary database", checkRootOnly)
	writeAntigravityFixtureDB(t, root, []antigravitySummaryFixture{{conversationID: "unrelated"}})
	t.Run("rebuilt index without root", checkRootOnly)
	writeAntigravityFixtureDBWithParents(t, root, summaries, []antigravityParentFixture{
		{conversationID: "child", parentID: "unrelated"},
	})
	t.Run("conflicting parents for child", checkRootOnly)

	// A conflict below the child also makes the root's timeline incomplete.
	// The preferred mapping still includes the child but not the grandchild.
	writeAntigravityFixtureDBWithParents(t, root, []antigravitySummaryFixture{
		{conversationID: "grandchild", parentConversationID: "child"},
	}, []antigravityParentFixture{
		{conversationID: "child", parentID: "parent"},
		{conversationID: "grandchild", parentID: "unrelated"},
	})
	t.Run("conflicting parents for grandchild", func(t *testing.T) {
		partial := agent.CaptureUsage(direct)
		assert.Nil(t, partial.Timing)
		assert.Equal(t, got.Usage, partial.Usage)
		assert.Equal(t, got.UsageCost, partial.UsageCost)
	})
	require.NoError(t, os.Remove(summaryPath))
	writeAntigravityFixtureDB(t, root, summaries)

	// Missing or contradictory status history cannot establish active time.
	noHistory := agyClock(1, start.Add(1200*time.Millisecond))
	noHistory = append(noHistory, agyBytes(4, agyBytes(2, []byte("run_command")))...)
	noHistory = append(noHistory, agyClock(32, start.Add(2200*time.Millisecond))...)
	noHistory = append(noHistory, agyClock(8, start.Add(9200*time.Millisecond))...)
	var saved []byte
	require.NoError(t, db.QueryRow("SELECT metadata FROM steps WHERE idx=2").Scan(&saved))
	for _, tc := range []struct {
		name    string
		history []byte
	}{
		{"missing tool history", nil},
		{"running after completion", agyStepFixture{start: 10000, end: 11000}.toolHistory(start)},
		{"done before completion", agyStepFixture{start: 2200, end: 8000}.toolHistory(start)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec("UPDATE steps SET metadata=? WHERE idx=2", append(noHistory, tc.history...))
			require.NoError(t, err)
			incomplete := collector.Capture(fresh)
			assert.Nil(t, incomplete.Timing)
			assert.Equal(t, got.Usage, incomplete.Usage)
			assert.Equal(t, got.UsageCost, incomplete.UsageCost)
		})
	}
	_, err := db.Exec("UPDATE steps SET metadata=? WHERE idx=2", saved)
	require.NoError(t, err)

	resumed := fresh
	resumed.StartedAt, resumed.UpperBoundAt = fresh.UpperBoundAt, time.Time{}
	resumed.ObservedExitAt = start.Add(34750 * time.Millisecond)
	resumed.Launch = &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: got.Session}
	withChild := collector.Capture(resumed)
	require.Equal(t, &work.ExecutionTiming{WorkingMillis: 4250, ToolMillis: 1000}, withChild.Timing)

	// A stale child transcript hides the resumed tool, but the retained DB
	// still shows work in that window. The earlier capture remains complete.
	truncateAgyTranscript(t, childLog, 4)
	partial := collector.Capture(resumed)
	assert.Nil(t, partial.Timing)
	require.NotNil(t, partial.Usage)
	assert.Equal(t, 100, partial.Usage.TotalTokens)
	require.NotNil(t, partial.UsageCost)
	assert.Equal(t, int64(300), partial.UsageCost.AmountMicroUSD)
	assert.Equal(t, got.Timing, collector.Capture(fresh).Timing)

	// A missing in-window child DB invalidates timing, never transcript usage.
	require.NoError(t, child.Close())
	childPath := filepath.Join(root, "conversations", "child.db")
	require.NoError(t, os.Remove(childPath))
	missing := collector.Capture(fresh)
	assert.NoFileExists(t, childPath)
	assert.Nil(t, missing.Timing)
	assert.Equal(t, got.Usage, missing.Usage)
	assert.Equal(t, got.UsageCost, missing.UsageCost)

	// With no retained child DB, the earlier transcript alone is out of window.
	later := collector.Capture(resumed)
	require.Equal(t, &work.ExecutionTiming{WorkingMillis: 4250}, later.Timing)
	require.NotNil(t, later.Usage)
	require.Equal(t, 100, later.Usage.TotalTokens)
	resumed.ObservedExitAt = resumed.ObservedExitAt.Add(-time.Millisecond)
	assert.Nil(t, collector.Capture(resumed).Timing)
	resumed.ObservedExitAt = time.Time{}

	// The same complete transcript cannot establish completion on its own.
	require.NoError(t, db.QueryRow("SELECT metadata FROM steps WHERE idx=9").Scan(&saved))
	for _, tc := range []struct {
		name, mutation string
		args           []any
	}{
		{"unsupported step format", "UPDATE steps SET step_format=1 WHERE idx=9", nil},
		{"malformed metadata", "UPDATE steps SET metadata=x'0aff' WHERE idx=9", nil},
		{"missing completion", "UPDATE steps SET metadata=? WHERE idx=9", []any{agyClock(1, start.Add(31700*time.Millisecond))}},
		{"truncated database", "DELETE FROM steps WHERE idx=9", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() {
				_, err := db.Exec("INSERT OR REPLACE INTO steps VALUES (9,15,3,?,0)", saved)
				require.NoError(t, err)
			})
			_, err := db.Exec(tc.mutation, tc.args...)
			require.NoError(t, err)
			incomplete := collector.Capture(resumed)
			assert.Nil(t, incomplete.Timing)
			assert.Equal(t, later.UsageCapture, incomplete.UsageCapture)
			assert.Equal(t, later.Usage, incomplete.Usage)
			assert.Equal(t, later.UsageCost, incomplete.UsageCost)
		})
	}

	t.Run("stale root transcript with active resumed child", func(t *testing.T) {
		writeTimedConversation(t, root, "child", start, []agyStepFixture{
			{kind: "USER_INPUT", created: 31100},
			{kind: "PLANNER_RESPONSE", created: 31200, end: 32100},
		})
		// The database retains the resumed turn, but the transcript stops at
		// step 7, before the resume. Only the child's tokens can be priced.
		truncateAgyTranscript(t, got.Session.LogPath, 8)

		partial := agent.CaptureUsage(resumed)
		assert.Nil(t, partial.Timing)
		assert.Equal(t, got.Session, partial.Session)
		require.NotNil(t, partial.Usage)
		assert.Equal(t, 100, partial.Usage.TotalTokens)
		require.NotNil(t, partial.UsageCost)
		assert.Equal(t, int64(300), partial.UsageCost.AmountMicroUSD)
	})
}

func truncateAgyTranscript(t *testing.T, path string, keep int) {
	t.Helper()
	log, err := os.ReadFile(path)
	require.NoError(t, err)
	parts := bytes.SplitAfterN(log, []byte("\n"), keep+1)
	require.Len(t, parts, keep+1)
	require.NoError(t, os.Truncate(path, int64(len(log)-len(parts[keep]))))
}

// Synthetic subset of agy's steps table and matching transcript. Offsets are
// milliseconds; only the transcript drops the fractional seconds.
type agyStepFixture struct {
	kind, tool                        string
	calls                             []string
	created, start, end, wait, resume time.Duration
}

func writeTimedConversation(t *testing.T, root, id string, epoch time.Time, steps []agyStepFixture) *sql.DB {
	t.Helper()
	logs := filepath.Join(root, "brain", id, ".system_generated", "logs")
	require.NoError(t, os.MkdirAll(logs, 0o700))
	file, err := os.Create(filepath.Join(logs, "transcript.jsonl"))
	require.NoError(t, err)
	log := json.NewEncoder(file)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "conversations"), 0o700))
	db, err := sql.Open("sqlite", filepath.Join(root, "conversations", id+".db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE steps(idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, metadata BLOB, step_format INTEGER DEFAULT 0)`)
	require.NoError(t, err)
	at := func(ms time.Duration) time.Time { return epoch.Add(ms * time.Millisecond) }
	for i, s := range steps {
		record := map[string]any{"step_index": i, "type": s.kind, "created_at": at(s.created).Format(time.RFC3339)}
		meta := agyClock(1, at(s.created))
		kind := 14
		switch s.kind {
		case "PLANNER_RESPONSE":
			kind, s.start = 15, s.end
			record["input_tokens"], record["model"] = 100, "gemini-4-neon-high"
			var calls []map[string]string
			for _, name := range s.calls {
				calls = append(calls, map[string]string{"name": name})
			}
			record["tool_calls"] = calls
			meta = append(meta, agyClock(7, at(s.end))...)
		case "GENERIC":
			kind = 132
			meta = append(meta, agyBytes(4, agyBytes(2, []byte(s.tool)))...)
			meta = append(meta, s.toolHistory(epoch)...)
		}
		if s.end != 0 {
			meta = append(meta, agyClock(32, at(s.start))...)
			meta = append(meta, agyClock(8, at(s.end))...)
		}
		require.NoError(t, log.Encode(record))
		_, err = db.Exec(`INSERT INTO steps(idx, step_type, status, metadata) VALUES(?,?,3,?)`, i, kind, meta)
		require.NoError(t, err)
	}
	require.NoError(t, file.Close())
	return db
}

func (s agyStepFixture) toolHistory(epoch time.Time) []byte {
	var history []byte
	change := func(status byte, ms time.Duration) {
		event := append([]byte{8, status}, agyClock(2, epoch.Add(ms*time.Millisecond))...)
		history = append(history, agyBytes(1, event)...)
	}
	// agy stamps RUNNING and terminal transitions just after the step clocks.
	change(1, s.start-1)
	change(2, s.start+1)
	if s.wait != 0 {
		change(9, s.wait)
		change(2, s.resume)
	}
	change(3, s.end+1)
	return agyBytes(26, history)
}

func agyClock(field protowire.Number, at time.Time) []byte {
	stamp := protowire.AppendVarint([]byte{8}, uint64(at.Unix()))
	if at.Nanosecond() != 0 {
		stamp = protowire.AppendVarint(append(stamp, 16), uint64(at.Nanosecond()))
	}
	return agyBytes(field, stamp)
}

func agyBytes(field protowire.Number, data []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, field, protowire.BytesType), data)
}
