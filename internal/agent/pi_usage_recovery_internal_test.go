package agent

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPiUsageRecoverySharesDiscoveryWithoutSharingAttribution(t *testing.T) {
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
	discovery := &piSessionDiscovery{open: func(path string) (io.ReadCloser, error) {
		opens[path]++
		return os.Open(path)
	}}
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
	failed := captureUsage(opts, discovery)
	assert.Equal(t, "no_matching_pi_session", failed.UsageCapture.Reason)
	assert.Nil(t, failed.Session, "the first log starts after this execution exited")
	assert.Nil(t, failed.Usage)
	assert.Nil(t, failed.UsageCost)

	opts.ObservedExitAt = start.Add(20 * time.Second)
	ambiguous := captureUsage(opts, discovery)
	assert.Equal(t, taskstate.UsageCaptureAmbiguous, ambiguous.UsageCapture.Status)
	assert.Equal(t, 2, ambiguous.UsageCapture.CandidateCount)
	assert.Nil(t, ambiguous.Session)
	assert.Nil(t, ambiguous.UsageCost)
	require.Len(t, ambiguous.Candidates, 2)
	assert.Equal(t, first.ID, ambiguous.Candidates[0].SessionID)
	assert.Equal(t, lateName.ID, ambiguous.Candidates[1].SessionID)
	assert.Empty(t, ambiguous.Candidates[1].SessionName, "a name recorded after exit cannot rule out a candidate")
	opts.ObservedExitAt = start.Add(26 * time.Second)
	requirePiObservation(t, captureUsage(opts, discovery), first, 180, 1240)
	opts.StartedAt, opts.ObservedExitAt = start.Add(59*time.Second), start.Add(70*time.Second)
	requirePiObservation(t, captureUsage(opts, discovery), second, 40, 420)
	assert.Equal(t, 1, opens[unrelated.LogPath], "unrelated logs should only be opened for discovery")
	assert.Equal(t, 1, opens[otherLaunch.LogPath], "logs with a conflicting header name should only be opened for discovery")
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
