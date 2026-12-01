package doctor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNextResumedUsageBoundaryFailsClosedWithoutLaterUsageBaseline(t *testing.T) {
	path := filepath.Join(testutil.CanonicalTempDir(t), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte("session\n"), 0o644))
	session := &taskstate.AgentSession{ID: "session-1", LogPath: path}
	initialUsage := &taskstate.AgentUsage{TotalTokens: 10}
	runs := resumedCodexBoundaryRuns(session, initialUsage, nil)

	boundary, reason := nextResumedUsageBoundary(runs, 0, agent.SameCanonicalSession)

	assert.Nil(t, boundary)
	assert.Contains(t, reason, "without_usage_upper_bound")
}

func TestNextResumedUsageBoundaryUsesLaterCodexUsageBaseline(t *testing.T) {
	path := filepath.Join(testutil.CanonicalTempDir(t), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte("session\n"), 0o644))
	session := &taskstate.AgentSession{ID: "session-1", LogPath: path}
	initialUsage := &taskstate.AgentUsage{TotalTokens: 10}
	laterUsage := &taskstate.AgentUsage{TotalTokens: 20}
	runs := resumedCodexBoundaryRuns(session, initialUsage, laterUsage)

	boundary, reason := nextResumedUsageBoundary(runs, 0, agent.SameCanonicalSession)

	require.NotNil(t, boundary)
	assert.Same(t, laterUsage, boundary.Usage)
	assert.Empty(t, reason)
}

func resumedCodexBoundaryRuns(
	session *taskstate.AgentSession,
	initialUsage *taskstate.AgentUsage,
	laterUsage *taskstate.AgentUsage,
) []taskstate.RunAttempt {
	return []taskstate.RunAttempt{
		{
			Attempt: 2,
			Execution: taskstate.AgentExecution{
				Harness: "codex",
				Launch: &taskstate.AgentLaunch{
					Mode: taskstate.AgentLaunchResumed, SourceRunAttempt: 1, SourceSession: session,
					UsageBaseline: initialUsage,
				},
			},
		},
		{
			Attempt: 3,
			Execution: taskstate.AgentExecution{
				Harness: "codex",
				Launch: &taskstate.AgentLaunch{
					Mode: taskstate.AgentLaunchResumed, SourceRunAttempt: 2, SourceSession: session,
					UsageBaseline: laterUsage,
				},
			},
		},
	}
}
