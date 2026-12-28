//go:build adapter

package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractPreparedRepairKeepsSelectedSessionIndependent(t *testing.T) {
	workdir := testutil.CanonicalTempDir(t)
	session := writeResumeTestSession(t, "pi", workdir, "original-session")
	history := resumeTestState(1, "implementer", "pi", session)
	config := agent.Config{Defaults: agent.AgentDefaults{Implementer: "implementer"}, Agents: map[string]agent.Profile{
		"implementer": {Harness: "pi", Model: "gpt-5"},
	}}
	prepared, err := agent.PrepareImplementation(config, agent.ImplementationPreparation{SessionName: "Repair", Workdir: workdir, RepairHistory: &history})
	require.NoError(t, err)
	execution := prepared.Execution()
	require.NotNil(t, execution.Launch)
	assert.Equal(t, taskstate.AgentLaunchResumed, execution.Launch.Mode)
	assert.Equal(t, "original-session", execution.Launch.SourceSession.ID)
	execution.Launch.SourceSession.ID = "changed recorded copy"
	history.Runs[0].Execution.Session.ID = "changed history"
	var captured bool
	launcher := executionLauncherFunc(func(_ context.Context, command agentexec.Command, opts agentexec.LaunchOptions) error {
		assert.Contains(t, command.Args, session.LogPath)
		require.NoError(t, opts.OnStart(4321))
		opts.OnExit(agentexec.ProcessExit{PID: 4321, Code: 0, At: time.Now().UTC()})
		return nil
	})

	result := prepared.Run(context.Background(), launcher, agent.PreparedRunOptions{
		Execution: execution, Workdir: workdir,
		CaptureUsage: func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			captured = true
			assert.Equal(t, "original-session", opts.Launch.SourceSession.ID)
			assert.Equal(t, 1, opts.Launch.SourceRunAttempt)
			return executionCapturedUsage()
		},
	})

	require.NoError(t, result.Err)
	assert.True(t, captured)
	assert.Equal(t, "original-session", prepared.Execution().Launch.SourceSession.ID)
	assert.Nil(t, execution.Session, "resumed launch must rely on SourceSession rather than a pre-allocated fresh session")
}

func TestIntegrationAdapterContractPreparedFreshPiExecutionsAllocatePerRepoSessionsAndPassSessionPath(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	expectedDir, err := paths.DataPath(filepath.Join("repos", "alpha", "sessions", "op-1"))
	require.NoError(t, err)

	config := agent.Config{
		Defaults: agent.AgentDefaults{
			Implementer:          "pi-impl",
			Reviewer:             "pi-rev",
			SyncConflictResolver: "pi-sync",
		},
		Agents: map[string]agent.Profile{
			"pi-impl": {Harness: "pi", Model: "openai-codex/gpt-5.5", Thinking: "high"},
			"pi-rev":  {Harness: "pi", Model: "openai-codex/gpt-5.5-mini"},
			"pi-sync": {Harness: "pi", Model: "openai-codex/gpt-5.5-mini", Thinking: "medium"},
			"pi-raw":  {Command: "pi", Args: []string{"--name", "{{session_name}}", "{{prompt}}"}},
		},
	}

	seen := map[string]struct{}{}
	for _, tc := range []struct {
		name           string
		interactive    bool
		wantModel      string
		wantThinking   string
		wantSessionTag string
		prepare        func() (agent.PreparedExecution, error)
	}{
		{
			name: "fresh implementation", interactive: true, wantModel: "openai-codex/gpt-5.5", wantThinking: "high", wantSessionTag: "(op-1) Feature",
			prepare: func() (agent.PreparedExecution, error) {
				return agent.PrepareImplementation(config, agent.ImplementationPreparation{
					Paths: paths, RepoID: "alpha", TaskID: "op-1", Interactive: true, SessionName: "(op-1) Feature", Workdir: "/fixture/worktree",
				})
			},
		},
		{
			name: "fresh fallback repair allocates new session", interactive: true, wantModel: "openai-codex/gpt-5.5", wantThinking: "high", wantSessionTag: "(op-1) Repair",
			prepare: func() (agent.PreparedExecution, error) {
				emptyHistory := taskstate.TaskState{CurrentWorkflow: 1}
				return agent.PrepareImplementation(config, agent.ImplementationPreparation{
					Paths: paths, RepoID: "alpha", TaskID: "op-1", Interactive: true, SessionName: "(op-1) Repair", Workdir: "/fixture/worktree", RepairHistory: &emptyHistory,
				})
			},
		},
		{
			name: "agent review", interactive: false, wantModel: "openai-codex/gpt-5.5-mini", wantSessionTag: "Reviewing op-1",
			prepare: func() (agent.PreparedExecution, error) {
				return agent.PrepareReview(config, agent.ReviewPreparation{
					Paths: paths, RepoID: "alpha", TaskID: "op-1", SessionName: "Reviewing op-1", Attempt: 1, Step: "correctness",
				})
			},
		},
		{
			name: "sync conflict resolution", interactive: false, wantModel: "openai-codex/gpt-5.5-mini", wantThinking: "medium", wantSessionTag: "sync-conflict-op-1",
			prepare: func() (agent.PreparedExecution, error) {
				return agent.PrepareConflictResolution(config, agent.ConflictResolutionPreparation{
					Paths: paths, RepoID: "alpha", TaskID: "op-1", Files: []string{"conflict.go"},
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepared, err := tc.prepare()
			require.NoError(t, err)
			info, err := os.Stat(expectedDir)
			require.NoError(t, err)
			require.True(t, info.IsDir(), "session parent directory must exist before launch")

			execution := prepared.Execution()
			require.NotNil(t, execution.Session, "fresh Pi execution must persist its allocated session path before launch")
			assert.Empty(t, execution.Session.ID, "native Pi session ID is populated after launch")
			sessionPath := execution.Session.LogPath
			assert.Equal(t, expectedDir, filepath.Dir(sessionPath))
			assert.Equal(t, ".jsonl", filepath.Ext(sessionPath))
			assert.NotContains(t, seen, sessionPath, "each fresh Pi execution must receive a distinct session path")
			seen[sessionPath] = struct{}{}

			var wantArgs []string
			if !tc.interactive {
				wantArgs = append(wantArgs, "--print")
			}
			wantArgs = append(wantArgs, "--session", sessionPath, "--model", tc.wantModel)
			if tc.wantThinking != "" {
				wantArgs = append(wantArgs, "--thinking", tc.wantThinking)
			}
			wantArgs = append(wantArgs, "--name", tc.wantSessionTag, agent.RenderBootstrapPrompt())
			assert.Equal(t, wantArgs, execution.Args)
			assert.Equal(t, tc.interactive, execution.Interactive)

			execution.Address = work.AttemptRef{RepositoryID: "alpha", TaskID: "op-1", Workflow: 0, Phase: 1}
			execution.StartedAt = time.Now().UTC()
			var capturedOpts agent.UsageCaptureOptions
			launcher := executionLauncherFunc(func(_ context.Context, command agentexec.Command, opts agentexec.LaunchOptions) error {
				assert.Equal(t, wantArgs, command.Args)
				require.NoError(t, opts.OnStart(4321))
				opts.OnExit(agentexec.ProcessExit{PID: 4321, Code: 0, At: time.Now().UTC()})
				return nil
			})
			result := prepared.Run(context.Background(), launcher, agent.PreparedRunOptions{
				Execution: execution, Workdir: "/fixture/worktree", Branch: "orpheus/op-1",
				CaptureUsage: func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
					capturedOpts = opts
					return executionCapturedUsage()
				},
			})
			require.NoError(t, result.Err)
			assert.Equal(t, sessionPath, capturedOpts.SessionPath)
		})
	}

	t.Run("raw pi command profile keeps caller arguments untouched", func(t *testing.T) {
		rawRoot := testutil.CanonicalTempDir(t)
		rawPaths, err := state.NewPaths(filepath.Join(rawRoot, "config"), filepath.Join(rawRoot, "data"))
		require.NoError(t, err)
		prepared, err := agent.PrepareImplementation(config, agent.ImplementationPreparation{
			Paths: rawPaths, RepoID: "alpha", TaskID: "op-raw", Profile: "pi-raw", SessionName: "(op-raw) Raw",
		})
		require.NoError(t, err)
		execution := prepared.Execution()
		assert.Nil(t, execution.Session)
		assert.NotContains(t, execution.Args, "--session")
		rawSessionDir, err := rawPaths.DataPath(filepath.Join("repos", "alpha", "sessions", "op-raw"))
		require.NoError(t, err)
		assert.NoDirExists(t, rawSessionDir)
	})

	t.Run("invalid identity or missing state paths fails clearly before launch", func(t *testing.T) {
		_, err := agent.PrepareImplementation(config, agent.ImplementationPreparation{
			Paths: paths, RepoID: "../escape", TaskID: "op-1", SessionName: "Bad repo",
		})
		require.ErrorContains(t, err, "invalid repository identity")

		_, err = agent.PrepareReview(config, agent.ReviewPreparation{
			Paths: paths, RepoID: "alpha", TaskID: "bad/task", SessionName: "Bad task", Attempt: 1, Step: "rev",
		})
		require.ErrorContains(t, err, "invalid task identity")

		_, err = agent.PrepareConflictResolution(config, agent.ConflictResolutionPreparation{
			RepoID: "alpha", TaskID: "op-1", Files: []string{"a.go"},
		})
		require.ErrorContains(t, err, "prepare Pi session directory")
	})
}
