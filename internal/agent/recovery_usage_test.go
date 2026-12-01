package agent_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCapturePiUsageRetainsTokensWithoutReportedCost(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	const workdir = "/fixture/worktree"
	started := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "pi.jsonl")
	writePiSessionLog(t, path, piSessionLogFixture{cwd: workdir, sessionID: "pi-no-cost", startedAt: started})
	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	// Keep the same assistant records but omit their optional reported costs.
	text := strings.ReplaceAll(string(contents), `,"cost":{"total":0.001234}`, "")
	text = strings.ReplaceAll(text, `,"cost":{"total":0.000006}`, "")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))

	got := agent.CapturePiUsage(agent.PiUsageCaptureOptions{ExecutionDir: workdir, StartedAt: started, ObservedExitAt: started.Add(time.Minute), Env: map[string]string{"PI_CODING_AGENT_SESSION_DIR": root}})

	require.NotNil(t, got.Session)
	assert.Equal(t, "pi-no-cost", got.Session.ID)
	require.NotNil(t, got.Usage)
	assert.Equal(t, 180, got.Usage.TotalTokens)
	assert.Nil(t, got.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
}

func TestCapturePiUsageExcludesForkedLogsFromFreshMatching(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	const workdir = "/fixture/worktree"
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	fork := `{"type":"session","version":3,"id":"fork","cwd":"/fixture/worktree","timestamp":"2026-07-07T10:00:15Z","parentSession":"/fixture/other-checkout/original.jsonl"}
{"type":"message","id":"copied","timestamp":"2026-07-07T10:00:10Z","message":{"role":"assistant","usage":{"input":80,"output":10,"totalTokens":90,"cost":{"total":0.009}}}}
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "fork.jsonl"), []byte(fork), 0o600))
	opts := agent.PiUsageCaptureOptions{
		ExecutionDir: workdir, StartedAt: startedAt, ObservedExitAt: startedAt.Add(time.Minute),
		Env: map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
	}

	onlyFork := agent.CapturePiUsage(opts)
	assert.Nil(t, onlyFork.Session)
	assert.Nil(t, onlyFork.Usage)
	assert.Nil(t, onlyFork.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureUnknown, onlyFork.UsageCapture.Status)
	assert.Zero(t, onlyFork.UsageCapture.CandidateCount)

	writePiSessionLog(t, filepath.Join(root, "fresh.jsonl"), piSessionLogFixture{
		cwd: workdir, sessionID: "fresh", startedAt: startedAt.Add(20 * time.Second),
	})
	fresh := agent.CapturePiUsage(opts)
	assert.Equal(t, taskstate.UsageCaptureCaptured, fresh.UsageCapture.Status)
	assert.Equal(t, 1, fresh.UsageCapture.CandidateCount)
	require.NotNil(t, fresh.Session)
	assert.Equal(t, "fresh", fresh.Session.ID)
	require.NotNil(t, fresh.Usage)
	assert.Equal(t, 180, fresh.Usage.TotalTokens)
}

func TestCapturePiUsageAttributesSharedSessionOnlyWithinEachExecution(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	const workdir = "/fixture/worktree"
	start := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "actual-launch.jsonl")
	session := taskstate.AgentSession{ID: "actual-launch", LogPath: path}
	writePiSessionLog(t, path, piSessionLogFixture{cwd: workdir, sessionID: session.ID, startedAt: start.Add(40 * time.Second)})
	appendPiLog(t, path,
		// These tokens were spent between managed executions, not in either launch.
		`{"type":"message","id":"unmanaged","timestamp":"2026-07-07T10:01:10Z","message":{"role":"assistant","usage":{"input":7,"output":3,"totalTokens":10,"cost":{"total":0.000100}}}}
{"type":"message","id":"second","timestamp":"2026-07-07T10:02:30Z","message":{"role":"assistant","usage":{"input":11,"output":7,"cacheRead":3,"reasoning":2,"totalTokens":18,"cost":{"total":0.000321}}}}
{"type":"message","id":"third","timestamp":"2026-07-07T10:05:00Z","message":{"role":"assistant","usage":{"input":20,"output":10,"cacheRead":4,"reasoning":3,"totalTokens":30,"cost":{"total":0.000500}}}}
`)
	opts := agent.UsageCaptureOptions{
		Harness: "pi", ExecutionDir: workdir,
		Env:       map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
		StartedAt: start, ObservedExitAt: start.Add(20 * time.Second),
	}

	failed := agent.CaptureUsage(opts)
	assert.Nil(t, failed.Session, "the only session began after the failed child exited")
	assert.Nil(t, failed.Usage)
	assert.Nil(t, failed.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureUnknown, failed.UsageCapture.Status)
	assert.Equal(t, "no_matching_pi_session", failed.UsageCapture.Reason)

	opts.StartedAt, opts.ObservedExitAt = start.Add(35*time.Second), start.Add(time.Minute)
	fresh := agent.CaptureUsage(opts)
	assert.Equal(t, &session, fresh.Session)
	assert.Equal(t, &taskstate.AgentUsage{InputTokens: 150, CachedInputTokens: 20, OutputTokens: 30, ReasoningOutputTokens: 5, TotalTokens: 180}, fresh.Usage)
	require.NotNil(t, fresh.UsageCost)
	assert.Equal(t, int64(1240), fresh.UsageCost.AmountMicroUSD)

	initial := taskstate.AgentUsage{InputTokens: 157, CachedInputTokens: 20, OutputTokens: 33, ReasoningOutputTokens: 5, TotalTokens: 190}
	initialCost := int64(1340)
	opts.StartedAt, opts.ObservedExitAt = start.Add(2*time.Minute), start.Add(3*time.Minute)
	opts.Launch = &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: &session, UsageBaseline: &initial, CostBaseline: &initialCost}
	resumed := agent.CaptureUsage(opts)
	assert.Equal(t, &session, resumed.Session)
	assert.Equal(t, &taskstate.AgentUsage{InputTokens: 11, CachedInputTokens: 3, OutputTokens: 7, ReasoningOutputTokens: 2, TotalTokens: 18}, resumed.Usage)
	require.NotNil(t, resumed.UsageCost)
	assert.Equal(t, int64(321), resumed.UsageCost.AmountMicroUSD)
	assert.Equal(t, taskstate.UsageCaptureCaptured, resumed.UsageCapture.Status)

	// The independently verified resume prefix includes the first repair, too.
	later := taskstate.AgentUsage{InputTokens: 168, CachedInputTokens: 23, OutputTokens: 40, ReasoningOutputTokens: 7, TotalTokens: 208}
	laterCost := int64(1661)
	for _, tc := range []struct {
		name       string
		mutate     func(*agent.UsageCaptureOptions)
		wantReason string
	}{
		{name: "no observed exit", mutate: func(opts *agent.UsageCaptureOptions) { opts.ObservedExitAt = time.Time{} }, wantReason: "pi_execution_window_unavailable"},
		{name: "incorrect launch baseline", mutate: func(opts *agent.UsageCaptureOptions) { opts.Launch.UsageBaseline = &later }, wantReason: "resumed_pi_session_usage_window_unsafe"},
		{name: "no verified cost baseline", mutate: func(opts *agent.UsageCaptureOptions) { opts.Launch.CostBaseline = nil }},
		{name: "mismatched cost baseline", mutate: func(opts *agent.UsageCaptureOptions) { opts.Launch.CostBaseline = &laterCost }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copyOpts := opts
			launch := *opts.Launch
			copyOpts.Launch = &launch
			tc.mutate(&copyOpts)
			got := agent.CaptureUsage(copyOpts)
			assert.Equal(t, &session, got.Session)
			assert.Nil(t, got.UsageCost)
			if tc.wantReason != "" {
				assert.Nil(t, got.Usage)
				assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
				assert.Equal(t, tc.wantReason, got.UsageCapture.Reason)
			} else {
				assert.Equal(t, resumed.Usage, got.Usage)
				assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
			}
		})
	}

	opts.StartedAt, opts.ObservedExitAt = start.Add(4*time.Minute), start.Add(6*time.Minute)
	opts.Launch.UsageBaseline, opts.Launch.CostBaseline = &later, &laterCost
	last := agent.CaptureUsage(opts)
	assert.Equal(t, &taskstate.AgentUsage{InputTokens: 20, CachedInputTokens: 4, OutputTokens: 10, ReasoningOutputTokens: 3, TotalTokens: 30}, last.Usage)
	require.NotNil(t, last.UsageCost)
	assert.Equal(t, int64(500), last.UsageCost.AmountMicroUSD)

	appendPiLog(t, path, `{"type":"message","id":"unbounded","timestamp":"invalid","message":{"role":"assistant","usage":{"totalTokens":90,"cost":{"total":0.000900}}}}`+"\n")
	unbounded := agent.CaptureUsage(opts)
	assert.Equal(t, taskstate.UsageCaptureUnknown, unbounded.UsageCapture.Status)
	assert.Nil(t, unbounded.Usage)
	assert.Nil(t, unbounded.UsageCost)
}

func appendPiLog(t *testing.T, path, entries string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = file.WriteString(entries)
	require.NoError(t, file.Close())
	require.NoError(t, err)
}

func TestSameCanonicalSessionRequiresMatchingIDAndResolvedFile(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	path := filepath.Join(root, "session.jsonl")
	alias := filepath.Join(root, "alias.jsonl")
	require.NoError(t, os.WriteFile(path, []byte("session"), 0o600))
	require.NoError(t, os.Symlink(path, alias))
	session := &taskstate.AgentSession{ID: "session", LogPath: path}
	same, err := agent.SameCanonicalSession(session, &taskstate.AgentSession{ID: "session", LogPath: alias})
	require.NoError(t, err)
	assert.True(t, same)
	same, err = agent.SameCanonicalSession(session, &taskstate.AgentSession{ID: "different", LogPath: alias})
	require.NoError(t, err)
	assert.False(t, same)
	same, err = agent.SameCanonicalSession(session, &taskstate.AgentSession{ID: "session", LogPath: filepath.Join(root, "missing")})
	require.Error(t, err)
	assert.False(t, same)
}
