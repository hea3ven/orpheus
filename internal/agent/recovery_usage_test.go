package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCapturePiUsageDistinguishesZeroFromMissingTelemetry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		first      string
		second     string
		entries    string
		wantTokens *taskstate.AgentUsage
		wantCost   *int64
		wantReason string
	}{
		{
			name: "explicit zero", first: `{"totalTokens":0,"cost":{"total":0}}`,
			second:     `{"input":0,"output":0,"cost":{"total":0.0}}`,
			wantTokens: &taskstate.AgentUsage{}, wantCost: new(int64(0)),
		},
		{
			name:  "native cache warming and summary usage with zero assistant reports",
			first: `{"totalTokens":0,"cost":{"total":0}}`, second: `{"totalTokens":0,"cost":{"total":0}}`,
			entries: `{"type":"usage","kind":"cache_warm","timestamp":"2026-07-07T10:00:20Z","usage":{"input":0,"output":0,"cacheRead":50000,"cacheWrite":0,"totalTokens":50000,"cost":{"cacheRead":0.015,"total":0.015}}}
{"type":"compaction","timestamp":"2026-07-07T10:00:22Z","usage":{"input":30,"output":20,"totalTokens":50,"cost":{"total":0.0002}}}
{"type":"branch_summary","timestamp":"2026-07-07T10:00:23Z","usage":{"totalTokens":25,"cost":{"total":0.0001}}}
{"type":"compaction","timestamp":"2026-07-07T10:00:25Z"}
{"type":"message","timestamp":"2026-07-07T10:00:26Z","message":{"role":"toolResult","toolName":"codemode","usage":{"input":60,"output":20,"totalTokens":80,"cost":{"total":0.002}}}}
{"type":"message","timestamp":"2026-07-07T10:00:26.5Z","message":{"role":"toolResult","toolName":"read"}}
{"type":"usage","kind":"another_operation","timestamp":"2026-07-07T10:00:27Z","usage":{"totalTokens":5,"cost":{"total":0.00001}}}
{"type":"usage","kind":"cache_warm","timestamp":"2026-07-07T10:02:00Z","usage":{"totalTokens":90000,"cost":{"total":0.05}}}
`,
			wantTokens: &taskstate.AgentUsage{InputTokens: 90, CachedInputTokens: 50000, OutputTokens: 40, TotalTokens: 50160},
			wantCost:   new(int64(17310)),
		},
		{
			name: "cache warming without reported total", first: `{"totalTokens":0,"cost":{"total":0}}`,
			second:   `{"totalTokens":0,"cost":{"total":0}}`,
			entries:  `{"type":"usage","kind":"cache_warm","timestamp":"2026-07-07T10:00:20Z","usage":{"input":0,"output":0,"cacheRead":50000,"cacheWrite":0,"cost":{"total":0.015}}}` + "\n",
			wantCost: new(int64(15000)), wantReason: "pi_session_token_usage_incomplete",
		},
		{
			name: "dedicated usage entry with missing payload", first: `{"totalTokens":0,"cost":{"total":0}}`,
			second:  `{"totalTokens":0,"cost":{"total":0}}`,
			entries: `{"type":"usage","kind":"cache_warm","timestamp":"2026-07-07T10:00:20Z"}` + "\n",
		},
		{
			name: "omitted cost", first: `{"input":100,"output":20,"totalTokens":120}`,
			second:     `{"input":50,"output":10,"totalTokens":60}`,
			wantTokens: &taskstate.AgentUsage{InputTokens: 150, OutputTokens: 30, TotalTokens: 180},
		},
		{
			name: "missing cost after zero", first: `{"totalTokens":0,"cost":{"total":0}}`,
			second: `{"totalTokens":0}`, wantTokens: &taskstate.AgentUsage{},
		},
		{
			name: "missing cost before reported amount", first: `{"totalTokens":0}`,
			second: `{"totalTokens":0,"cost":{"total":0.01}}`, wantTokens: &taskstate.AgentUsage{},
		},
		{
			name: "null cost", first: `{"totalTokens":0,"cost":{"total":0}}`,
			second: `{"totalTokens":0,"cost":{"total":null}}`, wantTokens: &taskstate.AgentUsage{},
		},
		{
			name: "empty usage report", first: `{"totalTokens":0,"cost":{"total":0}}`, second: `{}`,
		},
		{
			name: "null token and cost fields", first: `{"totalTokens":0,"cost":{"total":0}}`,
			second: `{"totalTokens":null,"cost":{"total":null}}`,
		},
		{
			name: "null usage report", first: `{"totalTokens":0,"cost":{"total":0}}`, second: `null`,
		},
		{
			name: "negative cost", first: `{"totalTokens":0,"cost":{"total":0}}`,
			second: `{"totalTokens":0,"cost":{"total":-0.01}}`, wantTokens: &taskstate.AgentUsage{},
		},
		{
			name: "cost only", first: `{"cost":{"total":0}}`,
			second: `{"totalTokens":null,"cost":{"total":0}}`, wantCost: new(int64(0)),
		},
		{
			name: "malformed tokens preserve reported zero cost", first: `{"totalTokens":"unknown","cost":{"total":0}}`,
			second: `{"totalTokens":0,"cost":{"total":0}}`, wantCost: new(int64(0)), wantReason: "pi_session_token_usage_incomplete",
		},
		{
			name: "malformed cost preserves token total", first: `{"totalTokens":12,"cost":{"total":"unknown"}}`,
			second: `{"totalTokens":20,"cost":{"total":0}}`, wantTokens: &taskstate.AgentUsage{TotalTokens: 32},
		},
		{
			name: "one-hour writes contradict reported zero", first: `{"totalTokens":0,"cacheWrite1h":8,"cost":{"total":0}}`,
			second: `{"totalTokens":0,"cost":{"total":0}}`, wantCost: new(int64(0)), wantReason: "pi_session_token_usage_incomplete",
		},
		{
			name: "one-hour writes are not counted twice", first: `{"totalTokens":8,"cacheWrite":8,"cacheWrite1h":8,"cost":{"total":0}}`,
			second: `{"totalTokens":0,"cost":{"total":0}}`, wantTokens: &taskstate.AgentUsage{CachedInputTokens: 8, TotalTokens: 8}, wantCost: new(int64(0)),
		},
		{
			name: "reasoning contradicts reported zero", first: `{"totalTokens":0,"reasoning":8,"cost":{"total":0}}`,
			second: `{"totalTokens":0,"cost":{"total":0}}`, wantCost: new(int64(0)), wantReason: "pi_session_token_usage_incomplete",
		},
		{
			name: "cache contradicts derived zero", first: `{"input":0,"output":0,"cacheRead":8,"cost":{"total":0}}`,
			second: `{"totalTokens":0,"cost":{"total":0}}`, wantCost: new(int64(0)), wantReason: "pi_session_token_usage_incomplete",
		},
		{
			name: "cache-only zero", first: `{"cacheRead":0,"cost":{"total":0}}`,
			second: `{"reasoning":0,"cost":{"total":0}}`, wantCost: new(int64(0)),
		},
		{
			name: "partial token total", first: `{"totalTokens":0,"cost":{"total":0}}`,
			second: `{"cost":{"total":0}}`, wantCost: new(int64(0)),
		},
		{
			name: "sub-micro amounts sum before rounding", first: `{"input":1,"cost":{"total":0.0000004}}`,
			second:     `{"output":1,"cost":{"total":4e-7}}`,
			wantTokens: &taskstate.AgentUsage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2}, wantCost: new(int64(1)),
		},
		{
			name: "decimal half rounds up", first: `{"totalTokens":0,"cost":{"total":0.0001244}}`,
			second:     `{"totalTokens":0,"cost":{"total":1e-7}}`,
			wantTokens: &taskstate.AgentUsage{}, wantCost: new(int64(125)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testutil.CanonicalTempDir(t)
			const workdir = "/fixture/worktree"
			started := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
			path := filepath.Join(root, "pi.jsonl")
			log := `{"type":"session","id":"pi-error","cwd":"/fixture/worktree","timestamp":"2026-07-07T10:00:00Z"}
{"type":"message","timestamp":"2026-07-07T10:00:12Z","message":{"role":"assistant","stopReason":"error","usage":` + tc.first + `}}
{"type":"message","timestamp":"2026-07-07T10:00:17Z","message":{"role":"assistant","stopReason":"error","usage":` + tc.second + `}}
` + tc.entries
			require.NoError(t, os.WriteFile(path, []byte(log), 0o600))

			got := agent.CapturePiUsage(agent.PiUsageCaptureOptions{ExecutionDir: workdir, StartedAt: started, ObservedExitAt: started.Add(time.Minute), Env: map[string]string{"PI_CODING_AGENT_SESSION_DIR": root}})

			require.Equal(t, &taskstate.AgentSession{ID: "pi-error", LogPath: path}, got.Session)
			assert.Equal(t, tc.wantTokens, got.Usage)
			if tc.wantReason != "" {
				assert.Equal(t, tc.wantReason, got.UsageCapture.Reason)
			}
			if tc.wantTokens == nil {
				assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
			} else {
				assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
				if *tc.wantTokens == (taskstate.AgentUsage{}) {
					assert.Equal(t, agent.UsageCaptureReasonMeasuredPiZero, got.UsageCapture.Reason)
				}
			}
			if tc.wantCost == nil {
				assert.Nil(t, got.UsageCost)
			} else {
				require.NotNil(t, got.UsageCost)
				assert.Equal(t, *tc.wantCost, got.UsageCost.AmountMicroUSD)
				assert.Equal(t, agent.UsageCostKindPiReportedEstimated, got.UsageCost.Kind)
				assert.Equal(t, "Pi usage.cost.total", got.UsageCost.Source)
			}
		})
	}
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
	writePiSessionLog(t, path, piSessionLogFixture{cwd: workdir, sessionID: session.ID, model: "gpt-6-astra", startedAt: start.Add(40 * time.Second)})
	appendSessionLog(t, path,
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
	assert.Equal(t, "openai-codex/gpt-6-astra", fresh.Model)
	assert.Equal(t, &taskstate.AgentUsage{InputTokens: 150, CachedInputTokens: 20, OutputTokens: 30, ReasoningOutputTokens: 5, TotalTokens: 180}, fresh.Usage)
	require.NotNil(t, fresh.UsageCost)
	assert.Equal(t, agent.UsageCostKindPiReportedEstimated, fresh.UsageCost.Kind)
	assert.Equal(t, int64(1240), fresh.UsageCost.AmountMicroUSD)

	initial := taskstate.AgentUsage{InputTokens: 157, CachedInputTokens: 20, OutputTokens: 33, ReasoningOutputTokens: 5, TotalTokens: 190}
	initialCost := int64(1340)
	opts.StartedAt, opts.ObservedExitAt = start.Add(2*time.Minute), start.Add(3*time.Minute)
	opts.Launch = &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: &session, UsageBaseline: &initial, CostBaseline: &initialCost}
	resumed := agent.CaptureUsage(opts)
	assert.Equal(t, &session, resumed.Session)
	assert.Equal(t, &taskstate.AgentUsage{InputTokens: 11, CachedInputTokens: 3, OutputTokens: 7, ReasoningOutputTokens: 2, TotalTokens: 18}, resumed.Usage)
	require.NotNil(t, resumed.UsageCost)
	assert.Equal(t, "openai-codex/gpt-6-astra", resumed.Model)
	assert.Equal(t, agent.UsageCostKindPiReportedEstimated, resumed.UsageCost.Kind)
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

	// The log reports a cost but no tokens for the next, fully bounded launch.
	appendSessionLog(t, path, `{"type":"message","id":"cost-only","timestamp":"2026-07-07T10:07:30Z","message":{"role":"assistant","usage":{"cost":{"total":0}}}}`+"\n")
	lastBaseline := taskstate.AgentUsage{InputTokens: 188, CachedInputTokens: 27, OutputTokens: 50, ReasoningOutputTokens: 10, TotalTokens: 238}
	lastCost := int64(2161)
	costOnlyOpts := opts
	costOnlyOpts.StartedAt, costOnlyOpts.ObservedExitAt = start.Add(7*time.Minute), start.Add(8*time.Minute)
	costOnlyOpts.Launch = &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: &session, UsageBaseline: &lastBaseline, CostBaseline: &lastCost}
	costOnly := agent.CaptureUsage(costOnlyOpts)
	assert.Equal(t, taskstate.UsageCaptureUnknown, costOnly.UsageCapture.Status)
	assert.Nil(t, costOnly.Usage)
	require.NotNil(t, costOnly.UsageCost)
	assert.Zero(t, costOnly.UsageCost.AmountMicroUSD)

	// Prepare a later resume from the same successful source. The intervening
	// cost-only record leaves the cumulative tokens unknown, not the dollars.
	_, nextLaunch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
		Command: resumeTestCommand("pi", false), State: resumeTestState(1, "implementer", "pi", session),
		ExecutionDir: workdir,
	})
	require.Equal(t, taskstate.AgentLaunchResumed, nextLaunch.Mode)
	assert.Nil(t, nextLaunch.UsageBaseline)
	require.Equal(t, &lastCost, nextLaunch.CostBaseline)
	appendSessionLog(t, path, `{"type":"message","id":"next-repair","timestamp":"2026-07-07T10:09:30Z","message":{"role":"assistant","usage":{"totalTokens":0,"cost":{"total":0}}}}`+"\n")
	costOnlyOpts.StartedAt, costOnlyOpts.ObservedExitAt = start.Add(9*time.Minute), start.Add(10*time.Minute)
	costOnlyOpts.Launch = nextLaunch
	next := agent.CaptureUsage(costOnlyOpts)
	assert.Nil(t, next.Usage, "no verified pre-launch token baseline")
	assert.Equal(t, taskstate.UsageCaptureUnknown, next.UsageCapture.Status)
	require.NotNil(t, next.UsageCost)
	assert.Zero(t, next.UsageCost.AmountMicroUSD)

	nextLaunch.CostBaseline = new(int64(0))
	mismatchedCost := agent.CaptureUsage(costOnlyOpts)
	assert.Nil(t, mismatchedCost.UsageCost, "no verified pre-launch cost baseline")

	appendSessionLog(t, path, `{"type":"message","id":"unbounded","timestamp":"invalid","message":{"role":"assistant","usage":{"totalTokens":90,"cost":{"total":0.000900}}}}`+"\n")
	unbounded := agent.CaptureUsage(opts)
	assert.Equal(t, taskstate.UsageCaptureUnknown, unbounded.UsageCapture.Status)
	assert.Nil(t, unbounded.Usage)
	assert.Nil(t, unbounded.UsageCost)
}

func appendSessionLog(t *testing.T, path, entries string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = file.WriteString(entries)
	require.NoError(t, file.Close())
	require.NoError(t, err)
}

func TestCaptureResumedCodexUsageDistinguishesEqualBoundariesFromUnchangedSnapshot(t *testing.T) {
	workdir := testutil.CanonicalTempDir(t)
	session := writeResumeTestSession(t, "codex", workdir, "codex-session")
	baseline := taskstate.AgentUsage{InputTokens: 123, CachedInputTokens: 45, OutputTokens: 67, ReasoningOutputTokens: 8, TotalTokens: 190}
	startedAt := time.Date(2026, 7, 7, 10, 2, 0, 0, time.UTC)
	opts := agent.UsageCaptureOptions{
		Harness: "codex", ExecutionDir: workdir, Env: resumeTestEnvironment("codex", session),
		StartedAt: startedAt, Launch: &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: &session, UsageBaseline: &baseline},
	}

	unbounded := agent.CaptureUsage(opts)
	assert.Equal(t, taskstate.UsageCaptureUnknown, unbounded.UsageCapture.Status)
	assert.Equal(t, "resumed_session_has_no_incremental_usage", unbounded.UsageCapture.Reason)
	assert.Nil(t, unbounded.Usage)

	appendSessionLog(t, session.LogPath, `{"timestamp":"2026-07-07T10:04:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":140,"cached_input_tokens":50,"output_tokens":80,"reasoning_output_tokens":10,"total_tokens":220}}}}`+"\n")
	unrelated := taskstate.AgentSession{ID: "other-session", LogPath: session.LogPath}
	opts.ResumeBoundary = &agent.ResumedUsageBoundary{Session: &unrelated, Usage: &baseline, StartedAt: startedAt.Add(time.Minute)}
	unverified := agent.CaptureUsage(opts)
	assert.Equal(t, taskstate.UsageCaptureUnknown, unverified.UsageCapture.Status)
	assert.Nil(t, unverified.Usage)

	opts.ResumeBoundary.Session = &session
	bounded := agent.CaptureUsage(opts)
	assert.Equal(t, taskstate.UsageCaptureCaptured, bounded.UsageCapture.Status)
	assert.Equal(t, &taskstate.AgentUsage{}, bounded.Usage, "do not attribute tokens from the later resume")
	assert.Nil(t, bounded.UsageCost, "no cost was reported")

	// A native counter explicitly reporting zero is a valid resume baseline.
	emptySession := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-zero")
	appendSessionLog(t, emptySession.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}`+"\n")
	emptyEnv := resumeTestEnvironment("codex", emptySession)
	_, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
		Command: resumeTestCommand("codex", false), State: resumeTestState(1, "implementer", "codex", emptySession),
		ExecutionDir: workdir, Env: emptyEnv,
	})
	require.Equal(t, taskstate.AgentLaunchResumed, launch.Mode)
	assert.Equal(t, &taskstate.AgentUsage{}, launch.UsageBaseline)

	fresh := agent.CaptureUsage(agent.UsageCaptureOptions{
		Harness: "codex", ExecutionDir: workdir, Env: emptyEnv, StartedAt: time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	})
	assert.Equal(t, &taskstate.AgentUsage{}, fresh.Usage)
	assert.Equal(t, taskstate.UsageCaptureCaptured, fresh.UsageCapture.Status)
	assert.Equal(t, agent.UsageCaptureReasonMeasuredCodexZero, fresh.UsageCapture.Reason)

	for _, tc := range []struct {
		name, before, partial, after string
		baseline, delta              taskstate.AgentUsage
		wantCost                     int64
	}{
		{
			name:    "partial detail does not replace a measured zero baseline",
			before:  `{"total_tokens":0}`,
			partial: `{"cached_input_tokens":0}`,
			after:   `{"input_tokens":100,"cached_input_tokens":0,"output_tokens":10,"total_tokens":110}`,
			delta:   taskstate.AgentUsage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110}, wantCost: 225,
		},
		{
			name:     "missing baseline reasoning leaves a priceable output delta",
			before:   `{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"reasoning_output_tokens":30,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050},
			delta:    taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 10, TotalTokens: 110}, wantCost: 135,
		},
		{
			name:     "explicit zero reasoning establishes the delta",
			before:   `{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"reasoning_output_tokens":7,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050, ReasoningOutputMeasuredZero: true},
			delta:    taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 10, ReasoningOutputTokens: 7, TotalTokens: 110}, wantCost: 135,
		},
		{
			name:     "omitted reasoning at end does not regress measured output",
			before:   `{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"reasoning_output_tokens":30,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, ReasoningOutputTokens: 30, TotalTokens: 2050},
			delta:    taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 10, TotalTokens: 110}, wantCost: 135,
		},
		{
			name:     "output-only increment is priceable with omitted cache counts",
			before:   `{"input_tokens":2000,"output_tokens":50,"total_tokens":2050}`,
			after:    `{"input_tokens":2000,"output_tokens":60,"total_tokens":2060}`,
			baseline: taskstate.AgentUsage{InputTokens: 2000, OutputTokens: 50, TotalTokens: 2050},
			delta:    taskstate.AgentUsage{OutputTokens: 10, TotalTokens: 10}, wantCost: 100,
		},
		{
			name:     "omitted cache count at end",
			before:   `{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"output_tokens":60,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050},
			delta:    taskstate.AgentUsage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110, CachedInputUnverified: true},
		},
		{
			name:     "omitted cache count at baseline",
			before:   `{"input_tokens":2000,"output_tokens":50,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"cached_input_tokens":1024,"output_tokens":60,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{InputTokens: 2000, OutputTokens: 50, TotalTokens: 2050},
			delta:    taskstate.AgentUsage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110, CachedInputUnverified: true},
		},
		{
			name:     "explicit zero final reads prove zero incremental reads",
			before:   `{"input_tokens":2000,"output_tokens":50,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"cached_input_tokens":0,"output_tokens":60,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{InputTokens: 2000, OutputTokens: 50, TotalTokens: 2050},
			delta:    taskstate.AgentUsage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110}, wantCost: 225,
		},
		{
			name:     "all-read final input proves all incremental input was cached",
			before:   `{"input_tokens":2048,"output_tokens":50,"total_tokens":2098}`,
			after:    `{"input_tokens":4096,"cached_input_tokens":4096,"output_tokens":60,"total_tokens":4156}`,
			baseline: taskstate.AgentUsage{InputTokens: 2048, OutputTokens: 50, TotalTokens: 2098},
			delta:    taskstate.AgentUsage{InputTokens: 2048, CachedInputTokens: 2048, OutputTokens: 10, TotalTokens: 2058}, wantCost: 356,
		},
		{
			name:     "baseline with a disputed cache allocation still establishes the parent deltas",
			before:   `{"input_tokens":2048,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2098}`,
			partial:  `{"input_tokens":4096,"cached_input_tokens":4096,"output_tokens":100,"total_tokens":4196}`,
			after:    `{"input_tokens":4196,"cached_input_tokens":4096,"output_tokens":110,"total_tokens":4306}`,
			baseline: taskstate.AgentUsage{InputTokens: 4096, CachedInputTokens: 4096, OutputTokens: 100, TotalTokens: 4196, CachedInputUnverified: true},
			delta:    taskstate.AgentUsage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110, CachedInputUnverified: true},
		},
		{
			name:     "both cache counts reported but delta exceeds incremental input",
			before:   `{"input_tokens":2000,"cached_input_tokens":0,"output_tokens":50,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"cached_input_tokens":1024,"output_tokens":60,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{InputTokens: 2000, OutputTokens: 50, TotalTokens: 2050, CachedInputMeasuredZero: true},
			delta:    taskstate.AgentUsage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110, CachedInputUnverified: true},
		},
		{
			name:     "native zero reads allow a measured cache delta",
			before:   `{"input_tokens":2000,"cached_input_tokens":0,"output_tokens":50,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"cached_input_tokens":80,"output_tokens":60,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{InputTokens: 2000, OutputTokens: 50, TotalTokens: 2050, CachedInputMeasuredZero: true},
			delta:    taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 10, TotalTokens: 110}, wantCost: 135,
		},
		{
			name:     "native zero reads allow a measured cache delta when input is implied",
			before:   `{"cached_input_tokens":0,"output_tokens":50,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"cached_input_tokens":80,"output_tokens":60,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{OutputTokens: 50, TotalTokens: 2050, CachedInputMeasuredZero: true},
			delta:    taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 10, TotalTokens: 110}, wantCost: 135,
		},
		{
			name:     "total-only baseline preserves only the total delta",
			before:   `{"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"output_tokens":60,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{TotalTokens: 2050},
			delta:    taskstate.AgentUsage{TotalTokens: 110, CachedInputUnverified: true},
		},
		{
			name:     "complementary counts avoid recharging the source input",
			before:   `{"output_tokens":50,"cached_input_tokens":1024,"total_tokens":2050}`,
			after:    `{"input_tokens":2100,"cached_input_tokens":1104,"total_tokens":2160}`,
			baseline: taskstate.AgentUsage{CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050},
			delta:    taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 10, TotalTokens: 110}, wantCost: 135,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-delta")
			appendSessionLog(t, session.LogPath, `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":`+tc.before+"}}}\n")
			if tc.partial != "" {
				appendSessionLog(t, session.LogPath, `{"timestamp":"2026-07-07T10:01:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":`+tc.partial+"}}}\n")
			}
			env := resumeTestEnvironment("codex", session)
			command, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
				Command: resumeTestCommand("codex", true), State: resumeTestState(1, "implementer", "codex", session),
				ExecutionDir: workdir, Env: env,
			})
			require.Equal(t, taskstate.AgentLaunchResumed, launch.Mode)
			require.Equal(t, &tc.baseline, launch.UsageBaseline, "cumulative observations retain their original fields")
			appendSessionLog(t, session.LogPath, `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":`+tc.after+"}}}\n")
			got := agent.CaptureUsage(agent.UsageCaptureOptions{
				Harness: command.Harness, Command: command.Command, Args: command.Args,
				ExecutionDir: workdir, Env: env, StartedAt: startedAt, Launch: launch,
			})
			if tc.delta.TotalTokens == 0 {
				assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
				assert.Nil(t, got.Usage)
				assert.Nil(t, got.UsageCost)
				return
			}
			assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
			assert.Equal(t, &tc.delta, got.Usage)
			if tc.wantCost == 0 {
				assert.Nil(t, got.UsageCost)
			} else {
				require.NotNil(t, got.UsageCost)
				assert.Equal(t, tc.wantCost, got.UsageCost.AmountMicroUSD)
			}
		})
	}

	t.Run("persisted equal boundaries", testCodexResumeBoundaryEvidence)
	t.Run("persisted positive baseline", testCodexPositiveResumeBoundaryEvidence)
}

func TestExecuteDoesNotPriceResumeUsingSourceSessionModelAlone(t *testing.T) {
	workdir := testutil.CanonicalTempDir(t)
	session := writeResumeTestSession(t, "codex", workdir, "codex-session")
	appendSessionLog(t, session.LogPath, `{"timestamp":"2026-07-07T10:04:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":140,"cached_input_tokens":50,"output_tokens":80,"reasoning_output_tokens":10,"total_tokens":220}}}}`+"\n")
	usage := agent.UsageCaptureOptions{
		StartedAt: time.Date(2026, 7, 7, 10, 2, 0, 0, time.UTC), Env: resumeTestEnvironment("codex", session),
		Launch: &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: &session,
			UsageBaseline: &taskstate.AgentUsage{InputTokens: 123, CachedInputTokens: 45, OutputTokens: 67, ReasoningOutputTokens: 8, TotalTokens: 190}},
	}
	launcher := executionLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
		require.NoError(t, opts.OnStart(4321))
		opts.OnExit(agentexec.ProcessExit{PID: 4321, Code: 0, At: time.Now().UTC()})
		return nil
	})

	for _, model := range []string{"gpt-6-astra", "gpt-5.5", "gpt-5"} {
		t.Run(model, func(t *testing.T) {
			result := agent.Execute(context.Background(), launcher, agent.ExecutionOptions{
				Command: agentexec.Command{Harness: "codex", Command: "codex", Args: []string{"exec", "resume", "--model", model, session.ID, "Repair"}},
				Launch:  agentexec.LaunchOptions{Dir: workdir}, Usage: usage, CaptureUsage: agent.CaptureUsage,
			})
			require.NoError(t, result.Err)
			assert.Equal(t, &session, result.Usage.Session)
			assert.Equal(t, "gpt-5", result.Usage.Model)
			assert.Equal(t, taskstate.UsageCaptureCaptured, result.Usage.UsageCapture.Status)
			assert.Equal(t, &taskstate.AgentUsage{InputTokens: 17, CachedInputTokens: 5, OutputTokens: 13, ReasoningOutputTokens: 2, TotalTokens: 30}, result.Usage.Usage)
			if model != "gpt-5" {
				assert.Nil(t, result.Usage.UsageCost, "do not persist the source model's rate for the repair")
			} else {
				require.NotNil(t, result.Usage.UsageCost)
				assert.Equal(t, int64(146), result.Usage.UsageCost.AmountMicroUSD)
			}
		})
	}
}

// Native log permutations are capture contracts; doctor separately verifies
// that the persisted launches are wired to these boundaries.
func testCodexResumeBoundaryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		counterAt  string
		counters   string
		additional string
		baseline   taskstate.AgentUsage
		upper      *taskstate.AgentUsage
		wantTokens *taskstate.AgentUsage
	}{
		{name: "only rate limits"},
		{name: "only cached zero", counterAt: "2026-07-07T10:01:00Z", counters: `{"cached_input_tokens":0}`},
		{name: "first counter between launches", counterAt: "2026-07-07T10:03:30Z", counters: `{"total_tokens":0}`},
		{name: "first counter after both launches", counterAt: "2026-07-07T10:06:00Z", counters: `{"total_tokens":0}`},
		{name: "native zero before both launches", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`, wantTokens: &taskstate.AgentUsage{}},
		{
			name: "trailing partial contradicts measured zero", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`,
			additional: `{"timestamp":"2026-07-07T10:01:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"cached_input_tokens":1}}}}
`,
		},
		{
			name: "trailing partials contradict each other", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":100}`,
			baseline: taskstate.AgentUsage{TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:01:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"output_tokens":20}}}}
{"timestamp":"2026-07-07T10:01:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"output_tokens":10}}}}
`,
		},
		{
			name: "unchanged measured totals with an unverified cache split", counterAt: "2026-07-07T10:01:00Z",
			counters: `{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2050}`,
			additional: `{"timestamp":"2026-07-07T10:01:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2100,"output_tokens":60,"total_tokens":2160}}}}
`,
			baseline:   taskstate.AgentUsage{InputTokens: 2100, OutputTokens: 60, TotalTokens: 2160, CachedInputUnverified: true},
			wantTokens: &taskstate.AgentUsage{},
		},
		{
			name: "undated counter contradicts earlier zero", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`,
			additional: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":50}}}}` + "\n",
		},
		{
			name:      "last-call-only report contradicts unchanged zero",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`,
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":120}}}}
`,
		},
		{
			name: "last-call-only report is not an endpoint",
			additional: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":120}}}}
`,
			baseline: taskstate.AgentUsage{TotalTokens: 120},
		},
		{
			name:      "last-call output exceeds cumulative output",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":100,"output_tokens":0,"total_tokens":100}`,
			baseline: taskstate.AgentUsage{InputTokens: 100, TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":0,"total_tokens":100},"last_token_usage":{"input_tokens":0,"output_tokens":10,"total_tokens":10}}}}
`,
		},
		{
			name:      "last-call cache exceeds cumulative cache",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":100,"cached_input_tokens":5,"total_tokens":100}`,
			baseline: taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 5, TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"cached_input_tokens":6}}}}
`,
		},
		{
			name:      "last-call-only report fits prior cumulative endpoint",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":100,"cached_input_tokens":5,"total_tokens":100}`,
			baseline: taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 5, TotalTokens: 100}, wantTokens: &taskstate.AgentUsage{},
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"cached_input_tokens":5}}}}
`,
		},
		{
			name:       "last call exceeds cumulative zero at both boundaries",
			additional: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0},"last_token_usage":{"total_tokens":120}}}}` + "\n",
		},
		{
			name:     "incomplete last-call breakdown cannot verify equal endpoints",
			baseline: taskstate.AgentUsage{InputTokens: 100, TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"total_tokens":100},"last_token_usage":{"input_tokens":0,"output_tokens":0,"total_tokens":10}}}}
`,
		},
		{
			name: "repeated last call fits unchanged positive total", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":120}`,
			baseline: taskstate.AgentUsage{TotalTokens: 120}, wantTokens: &taskstate.AgentUsage{},
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120},"last_token_usage":{"total_tokens":120}}}}` + "\n",
		},
		{
			name: "undated rate limits do not contradict zero", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`,
			additional: `{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}` + "\n",
			wantTokens: &taskstate.AgentUsage{},
		},
		{
			name: "numeric timestamp makes a positive count undated", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`,
			additional: `{"timestamp":1783418550,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120}}}}` + "\n",
		},
		{
			name: "truncated record can conceal counters", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`,
			additional: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":` + "\n",
		},
		{
			name: "malformed counter between equal boundaries", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`,
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120,"cached_input_tokens":-1}}}}
{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
`,
		},
		{
			name: "malformed lower boundary cannot reuse earlier zero", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`,
			additional: `{"timestamp":"2026-07-07T10:01:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120,"cached_input_tokens":-1}}}}
{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
`,
		},
		{
			name: "malformed counter after upper boundary", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":0}`,
			additional: `{"timestamp":"2026-07-07T10:05:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120,"cached_input_tokens":-1}}}}
`,
			wantTokens: &taskstate.AgentUsage{},
		},
		{
			name: "counter advanced and regressed between launches", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":100}`,
			baseline: taskstate.AgentUsage{TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":130}}}}
{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":100}}}}
`,
		},
		{
			name:      "equal total-only boundaries with richer intermediate report",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":100}`,
			baseline: taskstate.AgentUsage{TotalTokens: 100}, wantTokens: &taskstate.AgentUsage{},
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":80,"output_tokens":20,"total_tokens":100}}}}
{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":100}}}}
`,
		},
		{
			name:      "partial input exceeds unchanged total",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":100}`,
			baseline: taskstate.AgentUsage{TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":130}}}}
{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":100}}}}
`,
		},
		{
			name: "upper boundary adds component detail", counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":100}`,
			baseline: taskstate.AgentUsage{TotalTokens: 100},
			upper:    &taskstate.AgentUsage{InputTokens: 80, OutputTokens: 20, TotalTokens: 100}, wantTokens: &taskstate.AgentUsage{},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":80,"output_tokens":20,"total_tokens":100}}}}
`,
		},
		{
			name: "upper boundary omits component detail", counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":80,"output_tokens":20,"total_tokens":100}`,
			baseline: taskstate.AgentUsage{InputTokens: 80, OutputTokens: 20, TotalTokens: 100},
			upper:    &taskstate.AgentUsage{TotalTokens: 100}, wantTokens: &taskstate.AgentUsage{},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":100}}}}
`,
		},
		{
			name: "upper boundary contradicts reported components", counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":80,"output_tokens":20,"total_tokens":100}`,
			baseline: taskstate.AgentUsage{InputTokens: 80, OutputTokens: 20, TotalTokens: 100},
			upper:    &taskstate.AgentUsage{InputTokens: 90, OutputTokens: 10, TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":90,"output_tokens":10,"total_tokens":100}}}}
`,
		},
		{
			name:      "equal total-only boundaries with conflicting intermediate components",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":100}`,
			baseline: taskstate.AgentUsage{TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":80,"output_tokens":20,"total_tokens":100}}}}
{"timestamp":"2026-07-07T10:02:40Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":90,"output_tokens":10,"total_tokens":100}}}}
{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":100}}}}
`,
		},
		{
			name: "equal partial counts", counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":100}`,
			baseline: taskstate.AgentUsage{InputTokens: 100, TotalTokens: 100},
		},
		{
			name: "equal complete counts", counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":100,"output_tokens":0}`,
			baseline: taskstate.AgentUsage{InputTokens: 100, TotalTokens: 100}, wantTokens: &taskstate.AgentUsage{},
		},
		{
			name:      "cached input contradicts input at the other boundary",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":20,"total_tokens":100}`,
			baseline:   taskstate.AgentUsage{InputTokens: 20, TotalTokens: 100},
			upper:      &taskstate.AgentUsage{CachedInputTokens: 80, TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"cached_input_tokens":80,"total_tokens":100}}}}` + "\n",
		},
		{
			name:      "cached input fits input at the other boundary",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":80,"total_tokens":100}`,
			baseline: taskstate.AgentUsage{InputTokens: 80, TotalTokens: 100},
			upper:    &taskstate.AgentUsage{CachedInputTokens: 60, TotalTokens: 100}, wantTokens: &taskstate.AgentUsage{},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"cached_input_tokens":60,"total_tokens":100}}}}` + "\n",
		},
		{
			name:      "disjoint input and output fall short of total",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":80,"total_tokens":100}`,
			baseline:   taskstate.AgentUsage{InputTokens: 80, TotalTokens: 100},
			upper:      &taskstate.AgentUsage{OutputTokens: 10, TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"output_tokens":10,"total_tokens":100}}}}` + "\n",
		},
		{
			name:      "disjoint input and output match total",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":80,"total_tokens":100}`,
			baseline: taskstate.AgentUsage{InputTokens: 80, TotalTokens: 100},
			upper:    &taskstate.AgentUsage{OutputTokens: 20, TotalTokens: 100}, wantTokens: &taskstate.AgentUsage{},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"output_tokens":20,"total_tokens":100}}}}` + "\n",
		},
		{
			name:      "reasoning exceeds output at the other boundary",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"output_tokens":20,"total_tokens":100}`,
			baseline:   taskstate.AgentUsage{OutputTokens: 20, TotalTokens: 100},
			upper:      &taskstate.AgentUsage{ReasoningOutputTokens: 80, TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"reasoning_output_tokens":80,"total_tokens":100}}}}` + "\n",
		},
		{
			name:      "reasoning fits output at the other boundary",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"output_tokens":20,"total_tokens":100}`,
			baseline: taskstate.AgentUsage{OutputTokens: 20, TotalTokens: 100},
			upper:    &taskstate.AgentUsage{ReasoningOutputTokens: 10, TotalTokens: 100}, wantTokens: &taskstate.AgentUsage{},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"reasoning_output_tokens":10,"total_tokens":100}}}}` + "\n",
		},
		{
			name:      "intermediate reported zero contradicts derived total",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":100}`,
			baseline: taskstate.AgentUsage{TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":80,"output_tokens":20,"total_tokens":0}}}}
{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":100}}}}
`,
		},
		{
			name:      "lower reported zero contradicts stored derived total",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"input_tokens":80,"output_tokens":20,"total_tokens":0}`,
			baseline:   taskstate.AgentUsage{InputTokens: 80, OutputTokens: 20, TotalTokens: 100},
			upper:      &taskstate.AgentUsage{TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":100}}}}` + "\n",
		},
		{
			name:      "upper reported zero contradicts stored derived total",
			counterAt: "2026-07-07T10:01:00Z", counters: `{"total_tokens":100}`,
			baseline:   taskstate.AgentUsage{TotalTokens: 100},
			upper:      &taskstate.AgentUsage{InputTokens: 80, OutputTokens: 20, TotalTokens: 100},
			additional: `{"timestamp":"2026-07-07T10:02:45Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":80,"output_tokens":20,"total_tokens":0}}}}` + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := testutil.CanonicalTempDir(t)
			session := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-session")
			if tc.counterAt != "" {
				appendSessionLog(t, session.LogPath, `{"timestamp":"`+tc.counterAt+`","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":`+tc.counters+`}}}`+"\n")
			}
			appendSessionLog(t, session.LogPath, tc.additional+`{"timestamp":"2026-07-07T10:03:00Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}
`)
			upper := tc.upper
			if upper == nil {
				upper = &tc.baseline
			}
			startedAt := time.Date(2026, 7, 7, 10, 2, 0, 0, time.UTC)
			got := agent.CaptureUsage(agent.UsageCaptureOptions{
				Harness: "codex", ExecutionDir: workdir, Env: resumeTestEnvironment("codex", session), StartedAt: startedAt,
				Launch:         &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: &session, UsageBaseline: &tc.baseline},
				ResumeBoundary: &agent.ResumedUsageBoundary{Session: &session, Usage: upper, StartedAt: startedAt.Add(2 * time.Minute)},
			})

			assert.Equal(t, &session, got.Session)
			assert.Equal(t, tc.wantTokens, got.Usage)
			assert.Nil(t, got.UsageCost)
			if tc.wantTokens == nil {
				assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
				assert.Equal(t, "resumed_session_zero_boundary_unverified", got.UsageCapture.Reason)
			} else {
				assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
				assert.Equal(t, agent.UsageCaptureReasonVerifiedCodexZeroDelta, got.UsageCapture.Reason)
			}
		})
	}
}

func testCodexPositiveResumeBoundaryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		counters   string
		baseline   taskstate.AgentUsage
		wantTokens *taskstate.AgentUsage
		wantReason string
		wantCost   int64
	}{
		{
			name: "historical synthesized positive total cannot price a delta",
			counters: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024}}}}
{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"total_tokens":2160}}}}
`,
			baseline:   taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, TotalTokens: 2000},
			wantReason: "resumed_session_usage_boundary_unverified",
		},
		{
			name: "native reset cannot verify a positive baseline",
			counters: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2050}}}}
{"timestamp":"2026-07-07T10:01:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":0,"total_tokens":2000}}}}
{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"total_tokens":2160}}}}
`,
			baseline:   taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, TotalTokens: 2000},
			wantReason: "resumed_session_usage_boundary_unverified",
		},
		{
			name: "native reset cannot verify a baseline with two positive parents",
			counters: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2050}}}}
{"timestamp":"2026-07-07T10:01:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":10,"total_tokens":2010}}}}
{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"total_tokens":2160}}}}
`,
			baseline:   taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 10, TotalTokens: 2010},
			wantReason: "resumed_session_usage_boundary_unverified",
		},
		{
			name: "contradictory zero cannot verify a baseline with two positive parents",
			counters: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":0}}}}
{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"total_tokens":2160}}}}
`,
			baseline:   taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050},
			wantReason: "resumed_session_usage_boundary_unverified",
		},
		{
			name: "undated contradictory zero cannot establish a positive baseline",
			counters: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":0}}}}
{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"total_tokens":2160}}}}
`,
			baseline:   taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050},
			wantReason: "resumed_session_usage_boundary_unverified",
		},
		{
			name: "an undated contradiction cannot erase an independently measured positive baseline",
			counters: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2050}}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":0}}}}
{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"total_tokens":2160}}}}
`,
			baseline:   taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050},
			wantTokens: &taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 10, TotalTokens: 110},
			wantCost:   135,
		},
		{
			name: "disputed source cache split does not erase the measured resume delta",
			counters: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":50,"total_tokens":2050},"last_token_usage":{"cached_input_tokens":0,"total_tokens":2000}}}}
{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"total_tokens":2160}}}}
`,
			baseline:   taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, OutputTokens: 50, TotalTokens: 2050},
			wantTokens: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 10, TotalTokens: 110, CachedInputUnverified: true},
		},
		{
			name: "valid positive baseline survives unusable last-call detail",
			counters: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":1024,"output_tokens":0,"total_tokens":2000},"last_token_usage":{"input_tokens":0,"output_tokens":0,"total_tokens":10}}}}
{"timestamp":"2026-07-07T10:02:30Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2100,"cached_input_tokens":1104,"output_tokens":60,"total_tokens":2160}}}}
`,
			baseline:   taskstate.AgentUsage{InputTokens: 2000, CachedInputTokens: 1024, TotalTokens: 2000},
			wantTokens: &taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 60, TotalTokens: 160},
			wantCost:   635,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := testutil.CanonicalTempDir(t)
			session := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-session")
			appendSessionLog(t, session.LogPath, tc.counters)

			got := agent.CaptureUsage(agent.UsageCaptureOptions{
				Harness: "codex", ExecutionDir: workdir, Env: resumeTestEnvironment("codex", session),
				Command: "codex", Args: []string{"exec", "resume", "--model", "gpt-5", session.ID, "Repair"},
				StartedAt: time.Date(2026, 7, 7, 10, 2, 0, 0, time.UTC),
				Launch:    &taskstate.AgentLaunch{Mode: taskstate.AgentLaunchResumed, SourceSession: &session, UsageBaseline: &tc.baseline},
			})

			assert.Equal(t, &session, got.Session)
			assert.Equal(t, tc.wantTokens, got.Usage)
			if tc.wantTokens == nil {
				assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
				assert.Equal(t, tc.wantReason, got.UsageCapture.Reason)
			} else {
				assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
				assert.Equal(t, "gpt-5", got.Model)
			}
			if tc.wantCost == 0 {
				assert.Nil(t, got.UsageCost)
			} else {
				require.NotNil(t, got.UsageCost)
				assert.Equal(t, tc.wantCost, got.UsageCost.AmountMicroUSD)
			}
		})
	}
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
