package agent_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCaptureCodexUsageCorrelatesSessionAndTokenCount(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	must.NoError(os.MkdirAll(workdir, 0o755))
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	sessionPath := filepath.Join(sessionDir, "rollout-2026-07-07T10-00-00-session-1.jsonl")
	writeCodexSessionLog(t, sessionPath, workdir, "session-1")
	appendSessionLog(t, sessionPath, `{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{}}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":null}}}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"cached_input_tokens":0}}}}
`)

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir,
		StartedAt:    time.Date(2026, 7, 7, 9, 59, 0, 0, time.UTC),
		Env:          map[string]string{"CODEX_HOME": root},
	})

	require.NotNil(t, got.Session)
	require.NotNil(t, got.Usage)
	is.Equal("session-1", got.Session.ID)
	is.Equal(sessionPath, got.Session.LogPath)
	is.Equal(taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	is.Equal(123, got.Usage.InputTokens)
	is.Equal(45, got.Usage.CachedInputTokens)
	is.Equal(67, got.Usage.OutputTokens)
	is.Equal(8, got.Usage.ReasoningOutputTokens)
	is.Equal(190, got.Usage.TotalTokens)
	must.NotNil(got.UsageCost)
	is.Equal(agent.UsageCostKindEstimatedAPIEquivalent, got.UsageCost.Kind)
	is.Equal(int64(773), got.UsageCost.AmountMicroUSD)
	must.NotNil(got.UsageCost.Pricing)
	is.Equal("gpt-5", got.UsageCost.Pricing.Model)
	is.Equal("standard", got.UsageCost.Pricing.ServiceTier)
	is.Equal("1.25", got.UsageCost.Pricing.InputUSDPerMillionTokens)
	is.Equal("0.125", got.UsageCost.Pricing.CachedUSDPerMillionTokens)
	is.Equal("10", got.UsageCost.Pricing.OutputUSDPerMillionTokens)
	is.NotEmpty(got.UsageCost.Pricing.ReasoningOutputTreatment)
	is.NotEmpty(got.UsageCost.Pricing.Source)
	is.NotEmpty(got.UsageCost.Pricing.SourcePublished)
}

func TestCaptureCodexUsageRequiresConsistentZeroAcrossSnapshots(t *testing.T) {
	workdir := testutil.CanonicalTempDir(t)
	session := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-zero")
	opts := agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir, Env: resumeTestEnvironment("codex", session),
		StartedAt: time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	}
	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}

`)
	zero := agent.CaptureCodexUsage(opts)
	require.Equal(t, &taskstate.AgentUsage{}, zero.Usage)
	assert.Equal(t, agent.UsageCaptureReasonMeasuredCodexZero, zero.UsageCapture.Reason)

	// Isolate each report so earlier contradictory evidence cannot mask a
	// reader that silently skips this line.
	for _, tc := range []struct {
		name string
		line string
		want *taskstate.AgentUsage
	}{
		{name: "last-call-only report contradicts earlier zero", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":120}}}}`},
		{name: "last call exceeds cumulative zero", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0},"last_token_usage":{"total_tokens":120}}}}`},
		{name: "last call does not increase compatible cumulative total", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120},"last_token_usage":{"total_tokens":120}}}}`,
			want: &taskstate.AgentUsage{TotalTokens: 120}},
		{name: "negative component", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120,"cached_input_tokens":-1}}}}`},
		{name: "invalid component type", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120,"cached_input_tokens":"invalid"}}}}`},
		{name: "numeric timestamp keeps readable total", line: `{"timestamp":1783418401,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":120}}}}`,
			want: &taskstate.AgentUsage{TotalTokens: 120}},
		{name: "truncated record can conceal usage", line: `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			malformed := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-malformed")
			appendSessionLog(t, malformed.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
`+tc.line)
			malformedOpts := opts
			malformedOpts.Env = resumeTestEnvironment("codex", malformed)

			got := agent.CaptureCodexUsage(malformedOpts)

			assert.Equal(t, &malformed, got.Session)
			assert.Equal(t, tc.want, got.Usage)
			assert.Nil(t, got.UsageCost)
			if tc.want == nil {
				assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
			} else {
				assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
			}
		})
	}

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"cached_input_tokens":45}}}}
{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}
`)
	unknown := agent.CaptureCodexUsage(opts)
	assert.Equal(t, &session, unknown.Session)
	assert.Nil(t, unknown.Usage)
	assert.Nil(t, unknown.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureUnknown, unknown.UsageCapture.Status)

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50}}}}`+"\n")
	stillPartial := agent.CaptureCodexUsage(opts)
	assert.Nil(t, stillPartial.Usage)
	assert.Equal(t, taskstate.UsageCaptureUnknown, stillPartial.UsageCapture.Status)

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50,"cached_input_tokens":45,"output_tokens":10,"total_tokens":60}}}}
`)
	complete := agent.CaptureCodexUsage(opts)
	assert.Equal(t, &taskstate.AgentUsage{InputTokens: 50, CachedInputTokens: 45, OutputTokens: 10, TotalTokens: 60}, complete.Usage)
	assert.Equal(t, taskstate.UsageCaptureCaptured, complete.UsageCapture.Status)

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"output_tokens":11,"total_tokens":11}}}}`+"\n")
	stale := agent.CaptureCodexUsage(opts)
	assert.Nil(t, stale.Usage, "the last-call output exceeds known cumulative output")
	assert.Nil(t, stale.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureUnknown, stale.UsageCapture.Status)

	appendSessionLog(t, session.LogPath, `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
`)
	reset := agent.CaptureCodexUsage(opts)
	assert.Equal(t, &session, reset.Session)
	assert.Nil(t, reset.Usage, "a reset does not erase the earlier measured usage")
	assert.Nil(t, reset.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureUnknown, reset.UsageCapture.Status)
}

func TestCaptureCodexUsageKeepsCumulativeCountWithIncompleteLastCallBreakdown(t *testing.T) {
	workdir := testutil.CanonicalTempDir(t)
	session := writeResumeTestSessionWithoutUsage(t, "codex", workdir, "codex-interrupted")
	appendSessionLog(t, session.LogPath, `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2352992,"cached_input_tokens":2190080,"output_tokens":17323,"reasoning_output_tokens":4776,"total_tokens":2370315},"last_token_usage":{"input_tokens":0,"cached_input_tokens":0,"output_tokens":0,"reasoning_output_tokens":0,"total_tokens":89478}}}}
`)

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir, Env: resumeTestEnvironment("codex", session),
		StartedAt: time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	})

	assert.Equal(t, &session, got.Session)
	assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	assert.Equal(t, &taskstate.AgentUsage{
		InputTokens: 2352992, CachedInputTokens: 2190080, OutputTokens: 17323, ReasoningOutputTokens: 4776, TotalTokens: 2370315,
	}, got.Usage)
}

func TestCaptureUsageUsesExecutionStartForEffectiveDatedPricing(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	must.NoError(os.MkdirAll(workdir, 0o755))
	startedAt := time.Date(2026, 7, 30, 0, 0, 0, 0, time.UTC)
	sessionPath := filepath.Join(root, "sessions", "2026", "07", "30", "session.jsonl")
	must.NoError(os.MkdirAll(filepath.Dir(sessionPath), 0o755))
	writeCodexSessionLogAt(t, sessionPath, workdir, "session", startedAt)
	content, err := os.ReadFile(sessionPath)
	must.NoError(err)
	must.NoError(os.WriteFile(sessionPath, []byte(strings.ReplaceAll(string(content), `"gpt-5"`, `"gpt-5.6-terra"`)), 0o644))

	got := agent.CaptureUsage(agent.UsageCaptureOptions{
		Harness: "codex", ExecutionDir: workdir, StartedAt: startedAt, Env: map[string]string{"CODEX_HOME": root},
	})
	must.NotNil(got.UsageCost)
	must.NotNil(got.UsageCost.Pricing)
	is.Equal("2026-07-30", got.UsageCost.Pricing.EffectiveDate)
	is.Equal("2", got.UsageCost.Pricing.InputUSDPerMillionTokens)
	is.Equal("0.2", got.UsageCost.Pricing.CachedUSDPerMillionTokens)
	is.Equal("12", got.UsageCost.Pricing.OutputUSDPerMillionTokens)
	is.NotEmpty(got.UsageCost.Pricing.Source)
}

func TestCaptureCodexUsageReportsAmbiguousMatches(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	writeCodexSessionLog(t, filepath.Join(sessionDir, "one.jsonl"), workdir, "one")
	writeCodexSessionLog(t, filepath.Join(sessionDir, "two.jsonl"), workdir, "two")

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir,
		StartedAt:    time.Date(2026, 7, 7, 9, 59, 0, 0, time.UTC),
		Env:          map[string]string{"CODEX_HOME": root},
	})

	is.Nil(got.Session)
	is.Nil(got.Usage)
	is.Equal(taskstate.UsageCaptureAmbiguous, got.UsageCapture.Status)
	is.Equal("multiple_matching_codex_sessions", got.UsageCapture.Reason)
	is.Equal(2, got.UsageCapture.CandidateCount)
}

func TestCaptureCodexUsageSelectsClearlyClosestSession(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	closestPath := filepath.Join(sessionDir, "closest.jsonl")
	writeCodexSessionLogAt(t, closestPath, workdir, "closest", startedAt.Add(time.Second))
	writeCodexSessionLogAt(t, filepath.Join(sessionDir, "other.jsonl"), workdir, "other", startedAt.Add(111*time.Second))

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir,
		StartedAt:    startedAt,
		Env:          map[string]string{"CODEX_HOME": root},
	})

	must.NotNil(got.Session)
	is.Equal("closest", got.Session.ID)
	is.Equal(taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	is.Equal("matched_closest_codex_session", got.UsageCapture.Reason)
	is.Equal(2, got.UsageCapture.CandidateCount)

	log := `{"timestamp":"2026-07-07T10:00:01Z","type":"session_meta","payload":{"id":"closest","cwd":"` + workdir + `","model":"gpt-5"}}
{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":0}}}}
`
	must.NoError(os.WriteFile(closestPath, []byte(log), 0o600))
	zero := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir, StartedAt: startedAt, Env: map[string]string{"CODEX_HOME": root},
	})

	must.NotNil(zero.Session)
	is.Equal("closest", zero.Session.ID)
	is.Equal(&taskstate.AgentUsage{}, zero.Usage)
	is.Equal(taskstate.UsageCaptureCaptured, zero.UsageCapture.Status)
	is.Equal(agent.UsageCaptureReasonMeasuredCodexZero, zero.UsageCapture.Reason)
	is.Equal(2, zero.UsageCapture.CandidateCount)
}

func TestCaptureCodexUsageKeepsUnsafeClosestMatchesAmbiguous(t *testing.T) {
	tests := []struct {
		name    string
		offsets []time.Duration
	}{
		{name: "candidates too close together", offsets: []time.Duration{time.Second, 6 * time.Second}},
		{name: "closest candidate too far from start", offsets: []time.Duration{20 * time.Second, 110 * time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			root := testutil.CanonicalTempDir(t)
			workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
			sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
			must.NoError(os.MkdirAll(sessionDir, 0o755))
			startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
			for index, offset := range tt.offsets {
				sessionID := strconv.Itoa(index)
				writeCodexSessionLogAt(
					t,
					filepath.Join(sessionDir, sessionID+".jsonl"),
					workdir,
					sessionID,
					startedAt.Add(offset),
				)
			}

			got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
				ExecutionDir: workdir,
				StartedAt:    startedAt,
				Env:          map[string]string{"CODEX_HOME": root},
			})

			is.Nil(got.Session)
			is.Equal(taskstate.UsageCaptureAmbiguous, got.UsageCapture.Status)
			is.Equal(2, got.UsageCapture.CandidateCount)
		})
	}
}

func TestCaptureCodexUsageIgnoresSessionsNearExecutionFinish(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	writeCodexSessionLogAt(
		t,
		filepath.Join(sessionDir, "started.jsonl"),
		workdir,
		"started",
		time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	)
	writeCodexSessionLogAt(
		t,
		filepath.Join(sessionDir, "finish-boundary.jsonl"),
		workdir,
		"finish-boundary",
		time.Date(2026, 7, 7, 10, 58, 30, 0, time.UTC),
	)

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir,
		StartedAt:    time.Date(2026, 7, 7, 9, 59, 0, 0, time.UTC),
		Env:          map[string]string{"CODEX_HOME": root},
	})

	require.NotNil(t, got.Session)
	is.Equal(taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	is.Equal("started", got.Session.ID)
}

func TestCaptureCodexUsageRequiresMatchingSessionCWD(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	otherDir := filepath.Join(testutil.CanonicalTempDir(t), "other-worktree")
	sessionDir := filepath.Join(root, "sessions", "2026", "07", "07")
	must.NoError(os.MkdirAll(sessionDir, 0o755))
	writeCodexSessionLog(t, filepath.Join(sessionDir, "matching.jsonl"), workdir, "matching")
	writeCodexSessionLog(t, filepath.Join(sessionDir, "other.jsonl"), otherDir, "other")

	got := agent.CaptureCodexUsage(agent.CodexUsageCaptureOptions{
		ExecutionDir: workdir,
		StartedAt:    time.Date(2026, 7, 7, 9, 59, 0, 0, time.UTC),
		Env:          map[string]string{"CODEX_HOME": root},
	})

	require.NotNil(t, got.Session)
	is.Equal(taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	is.Equal("matching", got.Session.ID)
}

func writeCodexSessionLog(t *testing.T, path string, cwd string, sessionID string) {
	t.Helper()

	writeCodexSessionLogAt(t, path, cwd, sessionID, time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC))
}

func writeCodexSessionLogAt(t *testing.T, path string, cwd string, sessionID string, startedAt time.Time) {
	t.Helper()

	timestamp := startedAt.UTC().Format(time.RFC3339Nano)
	tokenTimestamp := startedAt.Add(time.Minute).UTC().Format(time.RFC3339Nano)
	content := `{"timestamp":"` + timestamp + `","type":"session_meta","payload":{"session_id":"` + sessionID + `","id":"` + sessionID + `","timestamp":"` + timestamp + `","cwd":"` + cwd + `","model":"gpt-5"}}
{"timestamp":"` + tokenTimestamp + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":123,"cached_input_tokens":45,"output_tokens":67,"reasoning_output_tokens":8,"total_tokens":190}}}}
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}
