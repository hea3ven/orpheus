//go:build adapter

package agent_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractUsageCaptureDoesNotReadOperatorHomeWithoutExplicitFixture(t *testing.T) {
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

func TestIntegrationAdapterContractUsageCaptureEnvironmentUsesIsolatedRootsUnlessTestProvidesFixtures(t *testing.T) {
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
