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

func TestCapturePiUsageCorrelatesSessionAssistantMessageUsageAndReportedCost(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	must.NoError(os.MkdirAll(workdir, 0o755))
	sessionPath := filepath.Join(root, "project", "2026-07-07T10-00-00-000Z_pi-session.jsonl")
	writePiSessionLog(t, sessionPath, piSessionLogFixture{
		cwd:         workdir,
		sessionID:   "pi-session",
		sessionName: "(op-1) Stats",
		startedAt:   time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	})

	got := agent.CapturePiUsage(agent.PiUsageCaptureOptions{
		ExecutionDir:   workdir,
		SessionName:    "(op-1) Stats",
		StartedAt:      time.Date(2026, 7, 7, 9, 59, 30, 0, time.UTC),
		ObservedExitAt: time.Date(2026, 7, 7, 9, 59, 30, 0, time.UTC).Add(time.Minute),
		Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
	})

	must.NotNil(got.Session)
	must.NotNil(got.Usage)
	must.NotNil(got.UsageCost)
	is.Equal("pi-session", got.Session.ID)
	is.Equal(sessionPath, got.Session.LogPath)
	is.Equal("openai-codex/gpt-5.5", got.Model)
	is.Equal(taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
	is.Equal("matched_pi_session", got.UsageCapture.Reason)
	is.Equal(150, got.Usage.InputTokens)
	is.Equal(20, got.Usage.CachedInputTokens)
	is.Equal(30, got.Usage.OutputTokens)
	is.Equal(5, got.Usage.ReasoningOutputTokens)
	is.Equal(180, got.Usage.TotalTokens)
	is.Equal(agent.UsageCostKindPiReportedEstimated, got.UsageCost.Kind)
	is.Equal(int64(1240), got.UsageCost.AmountMicroUSD)
}

func TestCapturePiUsageRejectsMismatchedRecordedSessionName(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	must.NoError(os.MkdirAll(workdir, 0o755))
	writePiSessionLog(t, filepath.Join(root, "one.jsonl"), piSessionLogFixture{
		cwd:         workdir,
		sessionID:   "pi-session",
		sessionName: "other session",
		startedAt:   time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
	})

	got := agent.CapturePiUsage(agent.PiUsageCaptureOptions{
		ExecutionDir:   workdir,
		SessionName:    "(op-1) Stats",
		StartedAt:      time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
		ObservedExitAt: time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC).Add(time.Minute),
		Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
	})

	is.Nil(got.Session)
	is.Nil(got.Usage)
	is.Equal(taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
	is.Equal("no_matching_pi_session", got.UsageCapture.Reason)
}

func TestCapturePiUsageReportsAmbiguousMatches(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	must.NoError(os.MkdirAll(workdir, 0o755))
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	onePath := filepath.Join(root, "one.jsonl")
	twoPath := filepath.Join(root, "two.jsonl")
	writePiSessionLog(t, onePath, piSessionLogFixture{
		cwd:         workdir,
		sessionID:   "one",
		sessionName: "Pi one",
		startedAt:   startedAt.Add(time.Second),
	})
	writePiSessionLog(t, twoPath, piSessionLogFixture{
		cwd:         workdir,
		sessionID:   "two",
		sessionName: "Pi  two",
		startedAt:   startedAt.Add(6 * time.Second),
	})

	opts := agent.PiUsageCaptureOptions{
		ExecutionDir:   workdir,
		StartedAt:      startedAt,
		ObservedExitAt: startedAt.Add(time.Minute),
		Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
	}
	got := agent.CapturePiUsage(opts)

	is.Nil(got.Session)
	is.Nil(got.Usage)
	is.Equal(taskstate.UsageCaptureAmbiguous, got.UsageCapture.Status)
	is.Equal("multiple_matching_pi_sessions", got.UsageCapture.Reason)
	is.Equal(2, got.UsageCapture.CandidateCount)
	must.Len(got.Candidates, 2)
	is.Equal(taskstate.UsageCaptureCandidate{
		SessionID:         "one",
		SessionName:       "Pi one",
		LogPath:           onePath,
		CWD:               workdir,
		Model:             "openai-codex/gpt-5.5",
		StartedAt:         startedAt.Add(time.Second),
		StartOffsetMillis: 1000,
	}, got.Candidates[0])
	is.Equal(taskstate.UsageCaptureCandidate{
		SessionID:         "two",
		SessionName:       "Pi  two",
		LogPath:           twoPath,
		CWD:               workdir,
		Model:             "openai-codex/gpt-5.5",
		StartedAt:         startedAt.Add(6 * time.Second),
		StartOffsetMillis: 6000,
	}, got.Candidates[1])

	opts.SessionName = "  Pi\r\n\n two  "
	byName := agent.CapturePiUsage(opts)
	must.NotNil(byName.Session)
	is.Equal("two", byName.Session.ID)
	is.Equal(taskstate.UsageCaptureCaptured, byName.UsageCapture.Status)

	writePiSessionLog(t, onePath, piSessionLogFixture{
		cwd: workdir, sessionID: "one", startedAt: startedAt.Add(time.Second),
	})
	withUnnamed := agent.CapturePiUsage(opts)
	is.Nil(withUnnamed.Session)
	is.Nil(withUnnamed.Usage)
	is.Equal(taskstate.UsageCaptureAmbiguous, withUnnamed.UsageCapture.Status)
	must.Len(withUnnamed.Candidates, 2)
	is.Equal("one", withUnnamed.Candidates[0].SessionID)
	is.Equal("two", withUnnamed.Candidates[1].SessionID)
}

func TestCapturePiUsageIgnoresNonAssistantUsageFreeAndTopLevelUsageMessages(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	must.NoError(os.MkdirAll(workdir, 0o755))
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	sessionPath := filepath.Join(root, "only-unsupported-usage.jsonl")
	writePiSessionLog(t, sessionPath, piSessionLogFixture{
		cwd:                workdir,
		sessionID:          "only-unsupported-usage",
		startedAt:          startedAt,
		omitAssistantUsage: true,
	})

	got := agent.CapturePiUsage(agent.PiUsageCaptureOptions{
		ExecutionDir:   workdir,
		StartedAt:      startedAt,
		ObservedExitAt: startedAt.Add(time.Minute),
		Env:            map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
	})

	must.NotNil(got.Session)
	is.Equal("only-unsupported-usage", got.Session.ID)
	is.Nil(got.Usage)
	is.Nil(got.UsageCost)
	is.Equal(taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
	is.Equal("matching_pi_session_has_no_assistant_usage", got.UsageCapture.Reason)
}

func TestCapturePiUsageDoesNotBreakTiesByTimingOrAvailableUsage(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	const workdir = "/fixture/worktree"
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	closestPath := filepath.Join(root, "closest.jsonl")
	fartherPath := filepath.Join(root, "farther.jsonl")
	writePiSessionLog(t, closestPath, piSessionLogFixture{
		cwd: workdir, sessionID: "closest", startedAt: startedAt.Add(time.Second), omitAssistantUsage: true,
	})
	writePiSessionLog(t, fartherPath, piSessionLogFixture{
		cwd: workdir, sessionID: "farther", startedAt: startedAt.Add(time.Minute),
	})

	opts := agent.PiUsageCaptureOptions{
		ExecutionDir: workdir, StartedAt: startedAt, ObservedExitAt: startedAt.Add(2 * time.Minute),
		Env: map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
	}

	got := agent.CapturePiUsage(opts)
	assert.Nil(t, got.Session)
	assert.Nil(t, got.Usage)
	assert.Equal(t, taskstate.UsageCaptureAmbiguous, got.UsageCapture.Status)
	assert.Equal(t, 2, got.UsageCapture.CandidateCount)

	// A large tool result can make the body unreadable after a valid header
	// and some usage; those earlier counters are not a complete total.
	writePiSessionLog(t, closestPath, piSessionLogFixture{
		cwd: workdir, sessionID: "closest", startedAt: startedAt.Add(time.Second),
	})
	appendSessionLog(t, closestPath, `{"type":"message","message":{"role":"toolResult","content":"`+strings.Repeat("x", 5<<20)+`"}}`+"\n")
	unreadable := agent.CapturePiUsage(opts)
	assert.Nil(t, unreadable.Session)
	assert.Nil(t, unreadable.Usage)
	assert.Equal(t, taskstate.UsageCaptureAmbiguous, unreadable.UsageCapture.Status)
	require.Len(t, unreadable.Candidates, 2)
	assert.Equal(t, "closest", unreadable.Candidates[0].SessionID)
	assert.Equal(t, "farther", unreadable.Candidates[1].SessionID)

	// A matching header without a native ID is still a competing log.
	brokenHeader := `{"type":"session","version":3,"cwd":"` + workdir + `","timestamp":"2026-07-07T10:00:01Z"}` + "\n"
	require.NoError(t, os.WriteFile(closestPath, []byte(brokenHeader), 0o600))
	noID := agent.CapturePiUsage(opts)
	assert.Nil(t, noID.Session)
	assert.Nil(t, noID.Usage)
	assert.Equal(t, taskstate.UsageCaptureAmbiguous, noID.UsageCapture.Status)
	require.Len(t, noID.Candidates, 2)
	assert.Equal(t, closestPath, noID.Candidates[0].LogPath)
	assert.Empty(t, noID.Candidates[0].SessionID)

	// A dangling symlink yields a deterministic open failure even under root.
	require.NoError(t, os.Remove(closestPath))
	unopenable := filepath.Join(root, "2026-07-07T10-00-01-000Z_unopenable.jsonl")
	require.NoError(t, os.Symlink(filepath.Join(root, "absent"), unopenable))
	failedOpen := agent.CapturePiUsage(opts)
	assert.Nil(t, failedOpen.Session)
	assert.Nil(t, failedOpen.Usage)
	assert.Equal(t, taskstate.UsageCaptureAmbiguous, failedOpen.UsageCapture.Status)
	require.Len(t, failedOpen.Candidates, 2)
	assert.Equal(t, unopenable, failedOpen.Candidates[0].LogPath)
	assert.Equal(t, startedAt.Add(time.Second), failedOpen.Candidates[0].StartedAt)

	// An unreadable file outside the launch window is not a competing log.
	require.NoError(t, os.Rename(unopenable, filepath.Join(root, "2026-07-07T10-03-00-000Z_unopenable.jsonl")))
	unique := agent.CapturePiUsage(opts)
	require.NotNil(t, unique.Session)
	assert.Equal(t, "farther", unique.Session.ID)
	assert.Equal(t, taskstate.UsageCaptureCaptured, unique.UsageCapture.Status)

	require.NoError(t, os.Remove(fartherPath))
	require.NoError(t, os.WriteFile(closestPath, []byte(brokenHeader), 0o600))
	onlyUnreadable := agent.CapturePiUsage(opts)
	assert.Nil(t, onlyUnreadable.Usage)
	assert.Nil(t, onlyUnreadable.UsageCost)
	assert.Equal(t, taskstate.UsageCaptureUnknown, onlyUnreadable.UsageCapture.Status)
	assert.Equal(t, "pi_session_usage_window_unsafe", onlyUnreadable.UsageCapture.Reason)
	assert.Equal(t, 1, onlyUnreadable.UsageCapture.CandidateCount)
}

func TestCapturePiUsageDoesNotMatchUnidentifiedSessionsOpenedLongAfterLaunch(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	const workdir = "/fixture/worktree"
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "late.jsonl")
	writePiSessionLog(t, path, piSessionLogFixture{cwd: workdir, sessionID: "late", startedAt: startedAt.Add(time.Hour)})
	opts := agent.PiUsageCaptureOptions{
		ExecutionDir: workdir, SessionName: "Implementation", StartedAt: startedAt, ObservedExitAt: startedAt.Add(2 * time.Hour),
		Env: map[string]string{"PI_CODING_AGENT_SESSION_DIR": root},
	}

	got := agent.CapturePiUsage(opts)
	assert.Nil(t, got.Session)
	assert.Nil(t, got.Usage)
	assert.Equal(t, "no_matching_pi_session", got.UsageCapture.Reason)
}

type piSessionLogFixture struct {
	cwd                string
	sessionID          string
	sessionName        string
	model              string
	startedAt          time.Time
	omitAssistantUsage bool
}

func writePiSessionLog(t *testing.T, path string, fixture piSessionLogFixture) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	timestamp := fixture.startedAt.UTC().Format(time.RFC3339Nano)
	nameField := ""
	if fixture.sessionName != "" {
		nameField = `{"type":"session_info","id":"name","timestamp":"` + timestamp + `","name":"` + fixture.sessionName + `"}` + "\n"
	}
	model := fixture.model
	if model == "" {
		model = "gpt-5.5"
	}
	content := `{"type":"session","version":3,"id":"` + fixture.sessionID + `","timestamp":"` + timestamp + `","cwd":"` + fixture.cwd + `"}
` + nameField + `{"type":"model_change","id":"model","timestamp":"` + timestamp + `","provider":"openai-codex","modelId":"` + model + `"}
{"type":"message","id":"user","timestamp":"` + timestamp + `","message":{"role":"user","usage":{"input":999,"output":999,"cacheRead":999,"cacheWrite":999,"reasoning":999,"totalTokens":999,"cost":{"total":0.999999}}}}
{"type":"message","id":"assistant-no-usage","timestamp":"` + timestamp + `","message":{"role":"assistant"}}
{"type":"message","id":"assistant-top-level-usage","timestamp":"` + timestamp + `","message":{"role":"assistant"},"usage":{"input":999,"output":999,"cacheRead":999,"cacheWrite":999,"reasoning":999,"totalTokens":999,"cost":{"total":0.999999}}}
`
	if !fixture.omitAssistantUsage {
		content += `
{"type":"message","id":"assistant-1","timestamp":"` + timestamp + `","message":{"role":"assistant","usage":{"input":100,"output":20,"cacheRead":10,"cacheWrite":3,"reasoning":5,"totalTokens":120,"cost":{"total":0.001234}}}}
{"type":"message","id":"assistant-2","timestamp":"` + timestamp + `","message":{"role":"assistant","usage":{"input":50,"output":10,"cacheRead":7,"cacheWrite":0,"reasoning":0,"totalTokens":60,"cost":{"total":0.000006}}}}
`
	}
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}
