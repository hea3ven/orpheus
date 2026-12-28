//go:build adapter

package agent

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractPiUsageRecoverySharesDiscoveryWithoutSharingAttribution(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	const cwd = "/fixture/worktree"
	start := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	first := writeRecoveryPiLog(t, root, cwd, "first", "Work", start.Add(10*time.Second),
		recoveryPiUsageEntry(start.Add(11*time.Second), 180, "0.001240")+
			recoveryPiUsageEntry(start.Add(28*time.Second), 18, "0.000321"))
	second := writeRecoveryPiLog(t, root, cwd, "second", "Work", start.Add(time.Minute),
		recoveryPiUsageEntry(start.Add(61*time.Second), 40, "0.000420"))
	unrelated := writeRecoveryPiLog(t, root, "/fixture/another-worktree", "unrelated", "Work", start,
		recoveryPiUsageEntry(start.Add(11*time.Second), 900, "0.090000"))
	// Same directory and time, but the header's launch name rules this out.
	otherLaunch := writeRecoveryPiLog(t, root, cwd, "other-launch", "Other", start.Add(10*time.Second),
		recoveryPiUsageEntry(start.Add(11*time.Second), 90, "0.009000"))
	opens := map[string]int{}
	collector := &UsageCollector{pi: piSessionDiscovery{open: func(path string) (io.ReadCloser, error) {
		opens[path]++
		return os.Open(path)
	}}}
	opts := UsageCaptureOptions{
		Harness: piHarness, ExecutionDir: cwd, SessionName: "Work",
		Env:       map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		StartedAt: start, ObservedExitAt: start.Add(20 * time.Second),
	}

	original := CaptureUsage(opts)
	requirePiObservation(t, original, first, 180, 1240)

	// A second plausible log becomes available after the original capture.
	lateName := writeRecoveryPiLog(t, root, cwd, "late-name", "", start.Add(10*time.Second),
		`{"type":"session_info","name":"Other","timestamp":"2026-07-07T10:00:25Z"}`+"\n")

	opts.ObservedExitAt = start.Add(5 * time.Second)
	failed := collector.Capture(opts)
	assert.Equal(t, "no_matching_pi_session", failed.UsageCapture.Reason)
	assert.Nil(t, failed.Session, "the first log starts after this execution exited")
	assert.Nil(t, failed.Usage)
	assert.Nil(t, failed.UsageCost)

	opts.ObservedExitAt = start.Add(20 * time.Second)
	ambiguous := collector.Capture(opts)
	assert.Equal(t, taskstate.UsageCaptureAmbiguous, ambiguous.UsageCapture.Status)
	assert.Equal(t, 2, ambiguous.UsageCapture.CandidateCount)
	assert.Nil(t, ambiguous.Session)
	assert.Nil(t, ambiguous.UsageCost)
	require.Len(t, ambiguous.Candidates, 2)
	assert.Equal(t, first.ID, ambiguous.Candidates[0].SessionID)
	assert.Equal(t, lateName.ID, ambiguous.Candidates[1].SessionID)
	assert.Empty(t, ambiguous.Candidates[1].SessionName, "a name recorded after exit cannot rule out a candidate")
	opts.ObservedExitAt = start.Add(26 * time.Second)
	requirePiObservation(t, collector.Capture(opts), first, 180, 1240)
	opts.StartedAt, opts.ObservedExitAt = start.Add(59*time.Second), start.Add(70*time.Second)
	requirePiObservation(t, collector.Capture(opts), second, 40, 420)
	assert.Equal(t, 1, opens[unrelated.LogPath], "unrelated logs should only be opened for discovery")
	assert.Equal(t, 1, opens[otherLaunch.LogPath], "logs with a conflicting header name should only be opened for discovery")
}

func TestIntegrationAdapterContractIncompletePiTimingPreservesSessionTokensAndCost(t *testing.T) {
	start := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	const first = `{"type":"message","timestamp":"2026-12-03T10:00:05Z","message":{"role":"assistant","timestamp":1796292002000,"durationMs":3000,"stopReason":"toolUse","content":[{"type":"toolCall","name":"read"},{"type":"toolCall","name":%q}],"usage":{"totalTokens":30,"cost":{"total":0.001}}}}` + "\n"
	const final = `{"type":"message","timestamp":"2026-12-03T10:00:15Z","message":{"role":"assistant","timestamp":1796292010000,"durationMs":5000,"stopReason":"stop"}}`
	const read = `{"type":"message","timestamp":"2026-12-03T10:00:06Z","message":{"role":"toolResult","toolName":"read","timestamp":1796292006000,"durationMs":1000}}` + "\n"
	// At the cap, omitted arguments cannot rule out a dropped 257th call.
	reads := `{"name":"read","argumentsBytes":9000,"status":"ok","durationMs":1}` +
		strings.Repeat(`,{"name":"read","status":"ok","durationMs":1}`, 255)
	for name, tc := range map[string]struct{ tool, rest string }{
		"capped list of ordinary calls":     {"codemode", `{"type":"message","timestamp":"2026-12-03T10:00:10Z","message":{"role":"toolResult","toolName":"codemode","timestamp":1796292010000,"durationMs":4000,"nestedCalls":{"complete":false,"calls":[` + reads + `]}}}` + "\n" + final},
		"missing result":                    {"question", final},
		"nested wait with parallel read":    {"codemode", `{"type":"message","timestamp":"2026-12-03T10:00:10Z","message":{"role":"toolResult","toolName":"codemode","timestamp":1796292010000,"durationMs":5000,"nestedCalls":{"complete":true,"calls":[{"name":"question","durationMs":4000}]}}}` + "\n" + final},
		"nested wait with unplaced sibling": {"codemode", `{"type":"message","timestamp":"2026-12-03T10:00:10Z","message":{"role":"toolResult","toolName":"codemode","timestamp":1796292010000,"durationMs":4000,"nestedCalls":{"complete":true,"calls":[{"name":"question","durationMs":3000},{"name":"bash","durationMs":1000}]}}}` + "\n" + final},
		"missing result before steering":    {"question", `{"type":"message","timestamp":"2026-12-03T10:00:07Z","message":{"role":"user","timestamp":1796292005500}}` + "\n" + final},
		"assistant would finish after log entry": {"question", `{"type":"message","timestamp":"2026-12-03T10:00:10Z","message":{"role":"toolResult","toolName":"question","timestamp":1796292010000,"durationMs":4000}}
{"type":"message","timestamp":"2026-12-03T10:00:15Z","message":{"role":"assistant","timestamp":1796292010000,"durationMs":9000,"stopReason":"stop"}}`},
		"missing question duration": {"question", `{"type":"message","timestamp":"2026-12-03T10:00:10Z","message":{"role":"toolResult","toolName":"question","timestamp":1796292010000}}` + "\n" + final},
		"invalid tool duration":     {"bash", `{"type":"message","timestamp":"2026-12-03T10:00:10Z","message":{"role":"toolResult","toolName":"bash","timestamp":1796292010000,"durationMs":"bad"}}` + "\n" + final},
	} {
		t.Run(name, func(t *testing.T) {
			session := writeRecoveryPiLog(t, testutil.CanonicalTempDir(t), "/fixture/worktree", "incomplete", "", start, fmt.Sprintf(first, tc.tool)+read+tc.rest)
			got := CaptureUsage(UsageCaptureOptions{Harness: "pi", StartedAt: start, SessionPath: session.LogPath})

			requirePiObservation(t, got, session, 30, 1000)
			assert.Nil(t, got.Timing)
		})
	}
}

func requirePiObservation(t *testing.T, got taskstate.RecordRunUsageOptions, session taskstate.AgentSession, tokens int, cost int64) {
	t.Helper()
	assert.Equal(t, &session, got.Session)
	assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	require.NotNil(t, got.Usage)
	assert.Equal(t, tokens, got.Usage.TotalTokens)
	require.NotNil(t, got.UsageCost)
	assert.Equal(t, cost, got.UsageCost.AmountMicroUSD)
}

func writeRecoveryPiLog(t *testing.T, root, cwd, id, name string, startedAt time.Time, entries string) taskstate.AgentSession {
	t.Helper()
	path := filepath.Join(root, id+".jsonl")
	header := fmt.Sprintf(`{"type":"session","id":%q,"cwd":%q,"name":%q,"timestamp":%q}`+"\n", id, cwd, name, startedAt.Format(time.RFC3339))
	require.NoError(t, os.WriteFile(path, []byte(header+entries), 0o600))
	return taskstate.AgentSession{ID: id, LogPath: path}
}

func recoveryPiUsageEntry(at time.Time, tokens int, cost string) string {
	return fmt.Sprintf(`{"type":"message","timestamp":%q,"message":{"role":"assistant","usage":{"totalTokens":%d,"cost":{"total":%s}}}}`+"\n", at.Format(time.RFC3339), tokens, cost)
}
