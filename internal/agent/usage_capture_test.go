package agent_test

import (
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
)

func TestUsageCaptureDoesNotReadOperatorHomeWithoutExplicitFixture(t *testing.T) {
	operatorHome := testutil.CanonicalTempDir(t)
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)

	codexSessionDir := filepath.Join(operatorHome, ".codex", "sessions", "2026", "07", "07")
	require.NoError(t, os.MkdirAll(codexSessionDir, 0o755))
	writeCodexSessionLogAt(t, filepath.Join(codexSessionDir, "sentinel.jsonl"), workdir, "codex-sentinel", startedAt)
	piPath := filepath.Join(operatorHome, ".pi", "agent", "sessions", "project", "sentinel.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(piPath), 0o755))
	writeResumePiSessionLog(t, piPath, workdir, "pi-sentinel", "", startedAt)
	antigravityRoot := filepath.Join(operatorHome, ".gemini", "antigravity-cli")
	writeAntigravityFixtureDB(t, antigravityRoot, []antigravitySummaryFixture{
		{conversationID: "antigravity-sentinel", workspaceDirs: []string{workdir}},
	})
	writeAntigravityTranscript(t, antigravityRoot, "antigravity-sentinel", startedAt, "Sentinel - "+agent.RenderBootstrapPrompt())
	t.Setenv("HOME", operatorHome)

	for _, env := range []map[string]string{nil, {}} {
		t.Run("capture usage", func(t *testing.T) {
			for _, harness := range []string{"codex", "pi", "antigravity"} {
				t.Run(harness, func(t *testing.T) {
					got := agent.CaptureUsage(agent.UsageCaptureOptions{
						Harness:        harness,
						ExecutionDir:   workdir,
						StartedAt:      startedAt,
						ObservedExitAt: startedAt.Add(time.Minute),
						Env:            env,
					})
					require.Nil(t, got.Session, "CaptureUsage(%s) discovered operator session", harness)
				})
			}
		})
	}
}

func TestUsageCaptureEnvironmentUsesIsolatedRootsUnlessTestProvidesFixtures(t *testing.T) {
	env := agent.UsageCaptureEnvironment()
	for _, key := range []string{"ANTIGRAVITY_CLI_DIR", "CODEX_HOME", "HOME", "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"} {
		value := env[key]
		if !filepath.IsAbs(value) {
			t.Fatalf("%s = %q, want absolute isolated root", key, value)
		}
	}
	if filepath.Dir(env["CODEX_HOME"]) != filepath.Dir(env["PI_CODING_AGENT_SESSION_DIR"]) ||
		filepath.Dir(env["ANTIGRAVITY_CLI_DIR"]) != filepath.Dir(env["CODEX_HOME"]) {
		t.Fatalf("test roots do not share an isolated parent: %#v", env)
	}

	fixture := testutil.CanonicalTempDir(t)
	t.Setenv("CODEX_HOME", fixture)
	if got := agent.UsageCaptureEnvironment()["CODEX_HOME"]; got != fixture {
		t.Fatalf("CODEX_HOME = %q, want explicit fixture %q", got, fixture)
	}
	t.Setenv("ANTIGRAVITY_CLI_DIR", fixture)
	if got := agent.UsageCaptureEnvironment()["ANTIGRAVITY_CLI_DIR"]; got != fixture {
		t.Fatalf("ANTIGRAVITY_CLI_DIR = %q, want explicit fixture %q", got, fixture)
	}
}

func TestNeedsUsageRecoveryChecksHarnessAndCompleteness(t *testing.T) {
	completeSession := &taskstate.AgentSession{ID: "sess-1", LogPath: "/fixture/sess-1.jsonl"}
	completeUsage := &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120}
	completeCost := &taskstate.AgentUsageCost{Kind: agent.UsageCostKindEstimatedAPIEquivalent, Currency: "USD", AmountMicroUSD: 100}
	completeCapture := taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_codex_session"}

	assert.True(t, agent.SupportedUsageHarness("codex"))
	assert.True(t, agent.SupportedUsageHarness("pi"))
	assert.True(t, agent.SupportedUsageHarness("antigravity"))
	assert.False(t, agent.SupportedUsageHarness("raw"))

	tests := []struct {
		name string
		exec taskstate.AgentExecution
		want bool
	}{
		{
			name: "unsupported harness",
			exec: taskstate.AgentExecution{Harness: "raw"},
			want: false,
		},
		{
			name: "complete codex execution",
			exec: taskstate.AgentExecution{
				Harness: "codex", Session: completeSession, Usage: completeUsage,
				UsageCost: completeCost, UsageCapture: completeCapture, Timing: &work.ExecutionTiming{},
			},
			want: false,
		},
		{
			name: "missing usage",
			exec: taskstate.AgentExecution{Harness: "codex", Session: completeSession},
			want: true,
		},
		{
			name: "missing cost",
			exec: taskstate.AgentExecution{
				Harness: "pi", Session: completeSession, Usage: completeUsage, UsageCapture: completeCapture,
			},
			want: true,
		},
		{
			name: "empty session",
			exec: taskstate.AgentExecution{
				Harness: "codex", Session: &taskstate.AgentSession{}, Timing: &work.ExecutionTiming{},
				Usage: completeUsage, UsageCost: completeCost, UsageCapture: completeCapture,
			},
			want: true,
		},
		{
			name: "codex measured zero without cost is complete",
			exec: taskstate.AgentExecution{
				Harness: "codex", Session: completeSession,
				Usage: &taskstate.AgentUsage{}, UsageCapture: completeCapture, Timing: &work.ExecutionTiming{},
			},
			want: false,
		},
		{
			name: "antigravity missing session needs recovery",
			exec: taskstate.AgentExecution{Harness: "antigravity"},
			want: true,
		},
		{
			name: "antigravity partial session needs recovery",
			exec: taskstate.AgentExecution{
				Harness: "antigravity",
				Session: &taskstate.AgentSession{ID: "conv-1"},
			},
			want: true,
		},
		{
			name: "antigravity session without usage needs recovery",
			exec: taskstate.AgentExecution{
				Harness: "antigravity",
				Session: completeSession,
			},
			want: true,
		},
		{
			name: "antigravity complete execution",
			exec: taskstate.AgentExecution{
				Harness: "antigravity", Session: completeSession, Usage: completeUsage, Timing: &work.ExecutionTiming{},
				UsageCost: completeCost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_antigravity_session"},
			},
			want: false,
		},
		{
			name: "antigravity billable usage without cost needs recovery",
			exec: taskstate.AgentExecution{
				Harness: "antigravity", Session: completeSession, Usage: completeUsage, Timing: &work.ExecutionTiming{},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_antigravity_session"},
			},
			want: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, agent.NeedsUsageRecovery(tc.exec))
		})
	}
}
