//go:build adapter

package agent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractPrepareFollowUpResumeBuildsStructuredCommandsInBothLaunchModes(t *testing.T) {
	tests := []struct {
		name           string
		harness        string
		nonInteractive bool
		wantPrefix     []string
	}{
		{name: "Pi interactive", harness: "pi", wantPrefix: []string{"--session"}},
		{name: "Pi non-interactive", harness: "pi", nonInteractive: true, wantPrefix: []string{"--print", "--session"}},
		{name: "Codex interactive", harness: "codex", wantPrefix: []string{"resume"}},
		{name: "Codex non-interactive", harness: "codex", nonInteractive: true, wantPrefix: []string{"exec", "resume"}},
		{name: "Antigravity interactive", harness: "antigravity", wantPrefix: []string{"--conversation", "session-1", "--model"}},
		{name: "Antigravity non-interactive", harness: "antigravity", nonInteractive: true, wantPrefix: []string{"--conversation", "session-1", "--model"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
			require.NoError(t, os.MkdirAll(workdir, 0o755))
			session := writeResumeTestSession(t, tt.harness, workdir, "session-1")
			state := resumeTestState(1, "implementer", tt.harness, session)

			got, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
				Command:      resumeTestCommand(tt.harness, tt.nonInteractive),
				State:        state,
				ExecutionDir: workdir,
				Env:          resumeTestEnvironment(tt.harness, session),
			})

			require.NotNil(t, launch)
			assert.Equal(t, taskstate.AgentLaunchResumed, launch.Mode)
			assert.Equal(t, 1, launch.SourceRunAttempt)
			require.NotNil(t, launch.SourceSession)
			assert.Equal(t, "session-1", launch.SourceSession.ID)
			assert.Equal(t, tt.wantPrefix, got.Args[:len(tt.wantPrefix)])
			assert.Equal(t, "Run orpheus agent context now.", got.Args[len(got.Args)-1])
			assert.NotContains(t, got.Args, "Follow-up session")
			if tt.harness == "pi" {
				assert.Contains(t, got.Args, session.LogPath)
				assert.NotContains(t, got.Args, "--name")
			} else {
				assert.Contains(t, got.Args, session.ID)
			}
			if tt.harness == "antigravity" {
				if tt.nonInteractive {
					assert.Equal(t, "--print", got.Args[len(got.Args)-2])
				} else {
					assert.Equal(t, "--prompt-interactive", got.Args[len(got.Args)-2])
				}
			}
		})
	}
}

func TestIntegrationAdapterContractPrepareFollowUpResumeSelectsLatestUsableCompatibleRun(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	older := writeResumeTestSession(t, "pi", workdir, "older")
	latest := writeResumeTestSession(t, "pi", workdir, "latest")
	guessed := writeResumeTestSession(t, "pi", workdir, "timing-guess")
	proximityMatch := resumeTestRun(11, "implementer", "pi", guessed)
	proximityMatch.Execution.UsageCapture = taskstate.AgentUsageCapture{
		Status: taskstate.UsageCaptureCaptured, Reason: "matched_closest_pi_session", CandidateCount: 2,
	}
	failed := resumeTestRun(7, "implementer", "pi", older)
	failed.Status = taskstate.RunStatusFailed
	incomplete := resumeTestRun(8, "implementer", "pi", older)
	incomplete.Completion = nil
	reviewer := resumeTestRun(9, "implementer", "pi", older)
	reviewer.Execution.Purpose = taskstate.AgentExecutionPurposeReview
	syncConflict := resumeTestRun(10, "implementer", "pi", older)
	syncConflict.Execution.Purpose = taskstate.AgentExecutionPurposeSyncConflictResolution
	state := resumeTestState(1, "implementer", "pi", older)
	state.Runs = append(state.Runs,
		resumeTestRun(2, "other-profile", "pi", latest),
		resumeTestRun(3, "implementer", "pi", latest),
		resumeTestRun(4, "other-profile", "pi", older),
		resumeTestRun(5, "implementer", "pi", taskstate.AgentSession{ID: "missing", LogPath: filepath.Join(workdir, "missing.jsonl")}),
		resumeTestRun(6, "implementer", "codex", older),
		failed, incomplete, reviewer, syncConflict, proximityMatch,
	)

	state.CurrentWorkflow = 1
	for i := range state.Runs {
		state.Runs[i].Address = work.AttemptRef{RepositoryID: "repo", TaskID: "task", Workflow: 1, Phase: i*2 + 1}
	}
	// A task-wide reverse scan would choose this compatible historical session.
	// Its display attempt also matches the correct source in the current workflow.
	historical := resumeTestRun(3, "implementer", "pi", older)
	historical.Address = work.AttemptRef{RepositoryID: "repo", TaskID: "task", Workflow: 0, Phase: 7}
	state.Runs = append(state.Runs, historical)
	for _, currentCompatible := range []bool{true, false} {
		t.Run(map[bool]string{true: "current source", false: "historical source only"}[currentCompatible], func(t *testing.T) {
			candidate := state
			candidate.Runs = append([]taskstate.RunAttempt(nil), state.Runs...)
			if !currentCompatible {
				for i := range candidate.Runs {
					if candidate.Runs[i].Address.Workflow == 1 {
						candidate.Runs[i].Execution.Profile = "other-profile"
					}
				}
			}
			_, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
				Command: resumeTestCommand("pi", false), State: candidate, ExecutionDir: workdir,
			})
			require.NotNil(t, launch)
			if !currentCompatible {
				assert.Equal(t, taskstate.AgentLaunchFresh, launch.Mode)
				assert.Nil(t, launch.SourceExecution)
				assert.Contains(t, launch.FallbackReason, "no successful completed implementation session")
				return
			}
			assert.Equal(t, taskstate.AgentLaunchResumed, launch.Mode)
			assert.Equal(t, 3, launch.SourceRunAttempt)
			assert.Equal(t, &work.AttemptRef{RepositoryID: "repo", TaskID: "task", Workflow: 1, Phase: 5}, launch.SourceExecution)
			assert.Equal(t, "latest", launch.SourceSession.ID)
		})
	}
}

func TestIntegrationAdapterContractPrepareFollowUpResumeSelectsSuccessfulResumedRunAfterCaptureReadFailure(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	session := writeResumeTestSession(t, "pi", workdir, "session-1")
	state := resumeTestState(1, "implementer", "pi", session)

	_, secondLaunch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
		Command:      resumeTestCommand("pi", false),
		State:        state,
		ExecutionDir: workdir,
	})
	require.Equal(t, taskstate.AgentLaunchResumed, secondLaunch.Mode)

	sessionLog, err := os.ReadFile(session.LogPath)
	require.NoError(t, err)
	require.NoError(t, os.Remove(session.LogPath))
	capture := agent.CaptureUsage(agent.UsageCaptureOptions{
		Harness:        "pi",
		ExecutionDir:   workdir,
		StartedAt:      time.Date(2026, 7, 7, 10, 1, 0, 0, time.UTC),
		ObservedExitAt: time.Date(2026, 7, 7, 10, 2, 0, 0, time.UTC),
		Launch:         secondLaunch,
	})
	require.Equal(t, taskstate.UsageCaptureUnknown, capture.UsageCapture.Status)
	assert.Contains(t, capture.UsageCapture.Reason, "read_pi_session_failed")
	require.Equal(t, &session, capture.Session)

	require.NoError(t, os.WriteFile(session.LogPath, sessionLog, 0o644))
	resumedAt := time.Date(2026, 7, 7, 10, 1, 0, 0, time.UTC)
	zero := 0
	state.Runs = append(state.Runs, taskstate.RunAttempt{
		Attempt: 2,
		Status:  taskstate.RunStatusSucceeded,
		Completion: &taskstate.Completion{
			CommitSubject: "resumed repair complete",
		},
		Execution: taskstate.AgentExecution{
			Purpose:      taskstate.AgentExecutionPurposeImplementation,
			Profile:      "implementer",
			Harness:      "pi",
			Launch:       secondLaunch,
			Session:      capture.Session,
			SessionName:  "Follow-up session",
			StartedAt:    resumedAt,
			Process:      &work.ExitedProcess{Code: &zero, At: resumedAt.Add(time.Minute)},
			UsageCapture: capture.UsageCapture,
		},
	})

	_, thirdLaunch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
		Command:      resumeTestCommand("pi", false),
		State:        state,
		ExecutionDir: workdir,
	})

	require.Equal(t, taskstate.AgentLaunchResumed, thirdLaunch.Mode)
	assert.Equal(t, 2, thirdLaunch.SourceRunAttempt)
	require.NotNil(t, thirdLaunch.SourceSession)
	assert.Equal(t, session.ID, thirdLaunch.SourceSession.ID)
}

func TestIntegrationAdapterContractPrepareFollowUpResumeFallsBackForRawIncompatibleAndUnsafeState(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	deleted := taskstate.AgentSession{ID: "gone", LogPath: filepath.Join(testutil.CanonicalTempDir(t), "gone.jsonl")}
	wrongID := writeResumeTestSession(t, "pi", workdir, "recorded-id")
	wrongID.ID = "different-id"
	wrongDir := writeResumeTestSession(t, "pi", filepath.Join(workdir, "other-worktree"), "elsewhere")
	late := resumeTestState(1, "implementer", "pi", writeResumeTestSession(t, "pi", workdir, "next-launch"))
	late.Runs[0].Execution.StartedAt = time.Date(2026, 7, 7, 9, 59, 0, 0, time.UTC)
	zero := 0
	late.Runs[0].Execution.Process = &work.ExitedProcess{Code: &zero, At: late.Runs[0].Execution.StartedAt.Add(30 * time.Second)}
	wrongName := resumeTestState(1, "implementer", "pi", writeResumeTestSession(t, "pi", workdir, "wrong-name"))
	wrongName.Runs[0].Execution.SessionName = "Expected implementation name"
	wrongName.Runs[0].Execution.StartedAt = late.Runs[0].Execution.StartedAt
	wrongName.Runs[0].Execution.Process = &work.ExitedProcess{Code: &zero, At: wrongName.Runs[0].Execution.StartedAt.Add(2 * time.Minute)}
	conflicting := writeResumeTestSession(t, "pi", workdir, "conflicting")
	appendResumeSessionLog(t, conflicting.LogPath, `{"type":"session","version":3,"id":"different","timestamp":"2026-07-07T10:00:00Z","cwd":"`+workdir+`"}`+"\n")
	unreadable := writeResumeTestSession(t, "pi", workdir, "unreadable")
	appendResumeSessionLog(t, unreadable.LogPath, `{"type":"message","message":{"role":"toolResult","content":"`+strings.Repeat("x", 5<<20)+`"}}`+"\n")
	tests := []struct {
		name    string
		command agent.CommandSnapshot
		state   taskstate.TaskState
		want    string
	}{
		{
			name:    "raw profile",
			command: agent.CommandSnapshot{AgentName: "raw", Command: "agent", Args: []string{"prompt"}},
			want:    "raw command",
		},
		{
			name:    "unsupported structured harness",
			command: agent.CommandSnapshot{AgentName: "other", Harness: "unknown-cli", Command: "other", Args: []string{"--print", "prompt"}},
			want:    `unsupported harness "unknown-cli"`,
		},
		{
			name:    "incompatible profile",
			command: resumeTestCommand("pi", false),
			state:   resumeTestState(1, "other", "pi", deleted),
			want:    "matches profile",
		},
		{
			name:    "no prior session",
			command: resumeTestCommand("pi", false),
			want:    "no successful completed implementation session",
		},
		{
			name:    "deleted session",
			command: resumeTestCommand("pi", false),
			state:   resumeTestState(1, "implementer", "pi", deleted),
			want:    "unavailable",
		},
		{
			name:    "session identity mismatch",
			command: resumeTestCommand("pi", false),
			state:   resumeTestState(1, "implementer", "pi", wrongID),
			want:    "session id mismatch",
		},
		{
			name:    "conflicting session headers",
			command: resumeTestCommand("pi", false),
			state:   resumeTestState(1, "implementer", "pi", conflicting),
			want:    "multiple session headers",
		},
		{
			name:    "unreadable session body",
			command: resumeTestCommand("pi", false),
			state:   resumeTestState(1, "implementer", "pi", unreadable),
			want:    "read session entries",
		},
		{
			name:    "session starts after source exit",
			command: resumeTestCommand("pi", false),
			state:   late,
			want:    "session starts outside its source execution",
		},
		{
			name:    "native session name contradicts source launch",
			command: resumeTestCommand("pi", false),
			state:   wrongName,
			want:    "session name does not match its source launch",
		},
		{
			name:    "different worktree",
			command: resumeTestCommand("pi", false),
			state:   resumeTestState(1, "implementer", "pi", wrongDir),
			want:    "session working directory mismatch",
		},
		{
			name:    "ambiguous telemetry",
			command: resumeTestCommand("pi", false),
			state: taskstate.TaskState{Runs: []taskstate.RunAttempt{{
				Attempt: 1, Status: taskstate.RunStatusSucceeded, Completion: &taskstate.Completion{CommitSubject: "done"},
				Execution: taskstate.AgentExecution{Purpose: taskstate.AgentExecutionPurposeImplementation, Profile: "implementer", Harness: "pi"},
			}}},
			want: "missing or ambiguous",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := append([]string{}, tt.command.Args...)
			got, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
				Command:      tt.command,
				State:        tt.state,
				ExecutionDir: workdir,
			})
			assert.Equal(t, original, got.Args)
			require.NotNil(t, launch)
			assert.Equal(t, taskstate.AgentLaunchFresh, launch.Mode)
			assert.Contains(t, launch.FallbackReason, tt.want)
			if tt.name == "unsupported structured harness" {
				assert.NotContains(t, launch.FallbackReason, "raw command")
			}
		})
	}
}

func TestIntegrationAdapterContractPrepareFollowUpResumeFallsBackWhenCodexHomeChanged(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	session := writeResumeTestSession(t, "codex", workdir, "codex-session")
	state := resumeTestState(1, "implementer", "codex", session)
	activeHome := testutil.CanonicalTempDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(activeHome, "sessions"), 0o755))

	for _, nonInteractive := range []bool{false, true} {
		name := "interactive"
		if nonInteractive {
			name = "exec"
		}
		t.Run(name, func(t *testing.T) {
			command := resumeTestCommand("codex", nonInteractive)
			got, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
				Command: command, State: state, ExecutionDir: workdir,
				Env: map[string]string{"CODEX_HOME": activeHome},
			})

			assert.Equal(t, command.Args, got.Args)
			require.NotNil(t, launch)
			assert.Equal(t, taskstate.AgentLaunchFresh, launch.Mode)
			assert.Contains(t, launch.FallbackReason, "active Codex sessions root")
		})
	}

	t.Run("rejects codex subagent rollout on resume", func(t *testing.T) {
		codexHome := testutil.CanonicalTempDir(t)
		subPath := filepath.Join(codexHome, "sessions", "2026", "10", "14", "rollout-subagent.jsonl")
		copySessionFixture(t, filepath.Join("codex", "subagent_rollout.jsonl"), subPath, workdir)
		subSession := taskstate.AgentSession{ID: "codex-subagent-1", LogPath: subPath}
		subState := resumeTestState(1, "implementer", "codex", subSession)

		command := resumeTestCommand("codex", true)
		got, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
			Command: command, State: subState, ExecutionDir: workdir,
			Env: map[string]string{"CODEX_HOME": codexHome},
		})
		assert.Equal(t, command.Args, got.Args)
		require.NotNil(t, launch)
		assert.Equal(t, taskstate.AgentLaunchFresh, launch.Mode)
		assert.Contains(t, launch.FallbackReason, "child subagent rollout")
	})
}

func TestIntegrationAdapterContractPrepareFollowUpResumeAntigravityValidationAndFallbacks(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	otherWorkdir := filepath.Join(testutil.CanonicalTempDir(t), "other-worktree")
	require.NoError(t, os.MkdirAll(otherWorkdir, 0o755))
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	zero := 0

	newEnvSession := func(t *testing.T, convID string, rows []antigravitySummaryFixture, prompt string, ts time.Time) (taskstate.AgentSession, map[string]string) {
		t.Helper()
		root := testutil.CanonicalTempDir(t)
		writeAntigravityFixtureDB(t, root, rows)
		logPath := writeAntigravityTranscript(t, root, convID, ts, prompt)
		return taskstate.AgentSession{ID: convID, LogPath: logPath}, map[string]string{"ANTIGRAVITY_CLI_DIR": root}
	}

	t.Run("falls back when active Antigravity root changes", func(t *testing.T) {
		session, _ := newEnvSession(t, "conv-root", []antigravitySummaryFixture{
			{conversationID: "conv-root", workspaceDirs: []string{workdir}},
		}, "Implementation - "+agent.RenderBootstrapPrompt(), startedAt)
		otherRoot := testutil.CanonicalTempDir(t)
		require.NoError(t, os.MkdirAll(filepath.Join(otherRoot, "brain"), 0o755))
		state := resumeTestState(1, "implementer", "antigravity", session)

		got, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
			Command: resumeTestCommand("antigravity", false), State: state, ExecutionDir: workdir,
			Env: map[string]string{"ANTIGRAVITY_CLI_DIR": otherRoot},
		})
		assert.Equal(t, taskstate.AgentLaunchFresh, launch.Mode)
		assert.Contains(t, launch.FallbackReason, "active Antigravity root")
		assert.NotContains(t, got.Args, "--conversation")
	})

	t.Run("falls back for mismatched id, workspace, subagent, session name, window, or ambiguity", func(t *testing.T) {
		idMismatchSession, idMismatchEnv := newEnvSession(t, "actual-conv", []antigravitySummaryFixture{
			{conversationID: "actual-conv", workspaceDirs: []string{workdir}},
		}, "Implementation - "+agent.RenderBootstrapPrompt(), startedAt)
		idMismatchSession.ID = "recorded-conv"

		subagentSession, subagentEnv := newEnvSession(t, "sub-conv", []antigravitySummaryFixture{
			{conversationID: "sub-conv", workspaceDirs: []string{workdir}, parentConversationID: "parent-conv", nestingDepth: 1},
		}, "Implementation - "+agent.RenderBootstrapPrompt(), startedAt)

		parentTableRoot := testutil.CanonicalTempDir(t)
		writeAntigravityFixtureDBWithParents(t, parentTableRoot, []antigravitySummaryFixture{
			{conversationID: "sub-parent-table", workspaceDirs: []string{workdir}},
		}, []antigravityParentFixture{
			{conversationID: "sub-parent-table", parentID: "parent-conv"},
		})
		parentTableLog := writeAntigravityTranscript(t, parentTableRoot, "sub-parent-table", startedAt, "Implementation - "+agent.RenderBootstrapPrompt())
		parentTableSession := taskstate.AgentSession{ID: "sub-parent-table", LogPath: parentTableLog}
		parentTableEnv := map[string]string{"ANTIGRAVITY_CLI_DIR": parentTableRoot}

		wrongDirSession, wrongDirEnv := newEnvSession(t, "wrong-dir", []antigravitySummaryFixture{
			{conversationID: "wrong-dir", workspaceDirs: []string{otherWorkdir}},
		}, "Implementation - "+agent.RenderBootstrapPrompt(), startedAt)

		missingDBRoot := testutil.CanonicalTempDir(t)
		missingDBLog := writeAntigravityTranscript(t, missingDBRoot, "no-db-conv", startedAt, "Implementation - "+agent.RenderBootstrapPrompt())
		missingDBSession := taskstate.AgentSession{ID: "no-db-conv", LogPath: missingDBLog}
		missingDBEnv := map[string]string{"ANTIGRAVITY_CLI_DIR": missingDBRoot}

		wrongNameSession, wrongNameEnv := newEnvSession(t, "wrong-name", []antigravitySummaryFixture{
			{conversationID: "wrong-name", workspaceDirs: []string{workdir}},
		}, "Different task - "+agent.RenderBootstrapPrompt(), startedAt)
		wrongNameState := resumeTestState(1, "implementer", "antigravity", wrongNameSession)
		wrongNameState.Runs[0].Execution.SessionName = "Expected task"
		wrongNameState.Runs[0].Execution.StartedAt = startedAt
		wrongNameState.Runs[0].Execution.Process = &work.ExitedProcess{Code: &zero, At: startedAt.Add(time.Minute)}

		lateSession, lateEnv := newEnvSession(t, "late-conv", []antigravitySummaryFixture{
			{conversationID: "late-conv", workspaceDirs: []string{workdir}},
		}, "Expected task - "+agent.RenderBootstrapPrompt(), startedAt.Add(2*time.Minute))
		lateState := resumeTestState(1, "implementer", "antigravity", lateSession)
		lateState.Runs[0].Execution.SessionName = "Expected task"
		lateState.Runs[0].Execution.StartedAt = startedAt
		lateState.Runs[0].Execution.Process = &work.ExitedProcess{Code: &zero, At: startedAt.Add(30 * time.Second)}

		ambiguousSession, ambiguousEnv := newEnvSession(t, "amb-conv", []antigravitySummaryFixture{
			{conversationID: "amb-conv", workspaceDirs: []string{workdir}},
		}, "Expected task - "+agent.RenderBootstrapPrompt(), startedAt)
		ambiguousState := resumeTestState(1, "implementer", "antigravity", ambiguousSession)
		ambiguousState.Runs[0].Execution.UsageCapture = taskstate.AgentUsageCapture{
			Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple_matching_antigravity_sessions", CandidateCount: 2,
		}

		cases := []struct {
			name  string
			state taskstate.TaskState
			env   map[string]string
			want  string
		}{
			{"session id mismatch", resumeTestState(1, "implementer", "antigravity", idMismatchSession), idMismatchEnv, "session id mismatch"},
			{"subagent conversation", resumeTestState(1, "implementer", "antigravity", subagentSession), subagentEnv, "child subagent conversation"},
			{"subagent in conversation_parents", resumeTestState(1, "implementer", "antigravity", parentTableSession), parentTableEnv, "child subagent conversation"},
			{"workspace mismatch", resumeTestState(1, "implementer", "antigravity", wrongDirSession), wrongDirEnv, "session working directory mismatch"},
			{"missing summaries db", resumeTestState(1, "implementer", "antigravity", missingDBSession), missingDBEnv, "conversation summaries database is unavailable"},
			{"session name mismatch", wrongNameState, wrongNameEnv, "session name does not match its source launch"},
			{"outside source window", lateState, lateEnv, "session starts outside its source execution"},
			{"ambiguous fresh attribution", ambiguousState, ambiguousEnv, "ambiguous Antigravity session attribution"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cmd := resumeTestCommand("antigravity", true)
				got, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
					Command: cmd, State: tc.state, ExecutionDir: workdir, Env: tc.env,
				})
				assert.Equal(t, cmd.Args, got.Args)
				assert.Equal(t, taskstate.AgentLaunchFresh, launch.Mode)
				assert.Contains(t, launch.FallbackReason, tc.want)
			})
		}
	})

	t.Run("chains resume across an already-resumed repair attempt", func(t *testing.T) {
		session, env := newEnvSession(t, "conv-chain", []antigravitySummaryFixture{
			{conversationID: "conv-chain", workspaceDirs: []string{workdir}},
		}, "Implementing op-1 - "+agent.RenderBootstrapPrompt(), startedAt)
		state := resumeTestState(1, "implementer", "antigravity", session)
		state.Runs[0].Execution.SessionName = "Implementing op-1"
		state.Runs[0].Execution.StartedAt = startedAt
		state.Runs[0].Execution.Process = &work.ExitedProcess{Code: &zero, At: startedAt.Add(time.Minute)}

		_, launch2 := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
			Command: resumeTestCommand("antigravity", false), State: state, ExecutionDir: workdir, Env: env,
		})
		require.Equal(t, taskstate.AgentLaunchResumed, launch2.Mode)

		run2 := resumeTestRun(2, "implementer", "antigravity", session)
		run2.Execution.Launch = launch2
		run2.Execution.SessionName = "Follow-up op-1"
		run2.Execution.StartedAt = startedAt.Add(10 * time.Minute)
		run2.Execution.Process = &work.ExitedProcess{Code: &zero, At: startedAt.Add(11 * time.Minute)}
		state.Runs = append(state.Runs, run2)

		cmd3, launch3 := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
			Command: resumeTestCommand("antigravity", false), State: state, ExecutionDir: workdir, Env: env,
		})
		require.Equal(t, taskstate.AgentLaunchResumed, launch3.Mode)
		assert.Equal(t, 2, launch3.SourceRunAttempt)
		assert.Equal(t, []string{"--conversation", "conv-chain"}, cmd3.Args[:2])
	})
}

func TestIntegrationAdapterContractExecuteFailedResumedPiAccountsOnlyIncrementalUsageAndCost(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	startedAt := time.Now().UTC()
	session := taskstate.AgentSession{ID: "pi-session", LogPath: filepath.Join(testutil.CanonicalTempDir(t), "pi-session.jsonl")}
	writeResumePiSessionLog(t, session.LogPath, workdir, session.ID, "", startedAt.Add(-time.Minute))
	state := resumeTestState(1, "implementer", "pi", session)
	_, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
		Command: resumeTestCommand("pi", false), State: state, ExecutionDir: workdir,
	})
	require.Equal(t, taskstate.AgentLaunchResumed, launch.Mode)

	runErr := errors.New("repair failed")
	result := agent.Execute(context.Background(), executionLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
		require.NoError(t, opts.OnStart(4321))
		messageAt := time.Now().UTC().Format(time.RFC3339Nano)
		appendResumeSessionLog(t, session.LogPath, `{"type":"message","id":"follow-up","timestamp":"`+messageAt+`","message":{"role":"assistant","usage":{"input":11,"output":7,"cacheRead":3,"reasoning":2,"totalTokens":18,"cost":{"total":0.000321}}}}`+"\n")
		opts.OnExit(agentexec.ProcessExit{PID: 4321, Code: 1, At: time.Now().UTC()})
		return runErr
	}), agent.ExecutionOptions{
		Command:      agentexec.Command{Harness: "pi"},
		Launch:       agentexec.LaunchOptions{Dir: workdir},
		Usage:        agent.UsageCaptureOptions{Launch: launch, StartedAt: startedAt},
		CaptureUsage: agent.CaptureUsage,
	})
	require.ErrorIs(t, result.Err, runErr)
	got := result.Usage
	require.NotNil(t, got.Usage)
	assert.Equal(t, taskstate.AgentUsage{InputTokens: 11, CachedInputTokens: 3, OutputTokens: 7, ReasoningOutputTokens: 2, TotalTokens: 18}, *got.Usage)
	require.NotNil(t, got.UsageCost)
	assert.Equal(t, int64(321), got.UsageCost.AmountMicroUSD)
	assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
}

func TestIntegrationAdapterContractExecuteCanceledResumedCodexAccountsOnlyIncrementalUsage(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	session := writeResumeTestSession(t, "codex", workdir, "codex-session")
	state := resumeTestState(1, "implementer", "codex", session)
	env := resumeTestEnvironment("codex", session)
	_, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
		Command: resumeTestCommand("codex", true), State: state, ExecutionDir: workdir, Env: env,
	})
	require.Equal(t, taskstate.AgentLaunchResumed, launch.Mode)

	startedAt := time.Date(2026, 7, 7, 10, 1, 30, 0, time.UTC)
	appendResumeSessionLog(t, session.LogPath, `{"timestamp":"2026-07-07T10:02:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":140,"cached_input_tokens":50,"output_tokens":80,"reasoning_output_tokens":10,"total_tokens":220}}}}`+"\n")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := agent.Execute(ctx, executionLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
		require.NoError(t, opts.OnStart(4321))
		cancel()
		opts.OnExit(agentexec.ProcessExit{PID: 4321, Code: -1, At: time.Now().UTC()})
		return context.Canceled
	}), agent.ExecutionOptions{
		Command:      agentexec.Command{Harness: "codex", Command: "codex", Args: []string{"exec", "resume", "--model", "gpt-5", session.ID, "Repair"}},
		Launch:       agentexec.LaunchOptions{Dir: workdir},
		Usage:        agent.UsageCaptureOptions{Model: "gpt-5", StartedAt: startedAt, Env: env, Launch: launch},
		CaptureUsage: agent.CaptureUsage,
	})
	require.ErrorIs(t, result.Err, context.Canceled)
	got := result.Usage
	require.NotNil(t, got.Usage)
	assert.Equal(t, taskstate.AgentUsage{InputTokens: 17, CachedInputTokens: 5, OutputTokens: 13, ReasoningOutputTokens: 2, TotalTokens: 30}, *got.Usage)
	require.NotNil(t, got.UsageCost)
	assert.Equal(t, int64(146), got.UsageCost.AmountMicroUSD)
	require.NotNil(t, got.UsageCost.Pricing)
	assert.Equal(t, "gpt-5", got.UsageCost.Pricing.Model)
	assert.Equal(t, taskstate.UsageCaptureCaptured, got.UsageCapture.Status)
}

func resumeTestCommand(harness string, nonInteractive bool) agent.CommandSnapshot {
	switch harness {
	case "pi":
		args := []string{"--model", "gpt-5", "--name", "Follow-up session", "Run orpheus agent context now."}
		if nonInteractive {
			args = append([]string{"--print"}, args...)
		}
		return agent.CommandSnapshot{AgentName: "implementer", Command: "pi", Args: args, Harness: "pi", Model: "gpt-5"}
	case "antigravity":
		modeFlag := "--prompt-interactive"
		if nonInteractive {
			modeFlag = "--print"
		}
		args := []string{"--model", "gemini-4-neon", "--dangerously-skip-permissions", modeFlag, "Run orpheus agent context now."}
		return agent.CommandSnapshot{AgentName: "implementer", Command: "agy", Args: args, Harness: "antigravity", Model: "gemini-4-neon", Interactive: !nonInteractive}
	default:
		args := []string{"--model", "gpt-5", "--dangerously-bypass-approvals-and-sandbox", "Run orpheus agent context now."}
		if nonInteractive {
			args = append([]string{"exec"}, args...)
		}
		return agent.CommandSnapshot{AgentName: "implementer", Command: "codex", Args: args, Harness: "codex", Model: "gpt-5"}
	}
}

func resumeTestState(attempt int, profile string, harness string, session taskstate.AgentSession) taskstate.TaskState {
	return taskstate.TaskState{Runs: []taskstate.RunAttempt{resumeTestRun(attempt, profile, harness, session)}}
}

func resumeTestRun(attempt int, profile string, harness string, session taskstate.AgentSession) taskstate.RunAttempt {
	return taskstate.RunAttempt{
		Attempt: attempt,
		Status:  taskstate.RunStatusSucceeded,
		Completion: &taskstate.Completion{
			CommitSubject: "done",
		},
		Execution: taskstate.AgentExecution{
			Purpose: taskstate.AgentExecutionPurposeImplementation,
			Profile: profile,
			Harness: harness,
			Session: &session,
		},
	}
}

func writeResumeTestSession(t *testing.T, harness string, workdir string, sessionID string) taskstate.AgentSession {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	startedAt := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC)
	switch harness {
	case "pi":
		path := filepath.Join(root, harness+"-session.jsonl")
		writeResumePiSessionLog(t, path, workdir, sessionID, "Implementation", startedAt)
		return taskstate.AgentSession{ID: sessionID, LogPath: path}
	case "antigravity":
		writeAntigravityFixtureDB(t, root, []antigravitySummaryFixture{
			{conversationID: sessionID, workspaceDirs: []string{workdir}},
		})
		path := writeAntigravityTranscript(t, root, sessionID, startedAt, "Implementation - "+agent.RenderBootstrapPrompt())
		return taskstate.AgentSession{ID: sessionID, LogPath: path}
	default:
		path := filepath.Join(root, "sessions", harness+"-session.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		writeCodexSessionLogAt(t, path, workdir, sessionID, startedAt)
		return taskstate.AgentSession{ID: sessionID, LogPath: path}
	}
}

func writeResumePiSessionLog(t *testing.T, path, cwd, sessionID, name string, startedAt time.Time) {
	t.Helper()
	ts := startedAt.UTC().Format(time.RFC3339Nano)
	msgTS := startedAt.Add(time.Second).UTC().Format(time.RFC3339Nano)
	content := `{"type":"session","version":3,"id":"` + sessionID + `","timestamp":"` + ts + `","cwd":"` + cwd + `","name":"` + name + `"}` + "\n" +
		`{"type":"model_change","timestamp":"` + ts + `","provider":"openai-codex","modelId":"gpt-5.5"}` + "\n" +
		`{"type":"message","timestamp":"` + msgTS + `","message":{"role":"assistant","usage":{"input":150,"output":30,"cacheRead":20,"reasoning":5,"totalTokens":180,"cost":{"total":0.00124}}}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func appendResumeSessionLog(t *testing.T, path, line string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = file.WriteString(line)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func resumeTestEnvironment(harness string, session taskstate.AgentSession) map[string]string {
	switch harness {
	case "codex":
		return map[string]string{"CODEX_HOME": filepath.Dir(filepath.Dir(session.LogPath))}
	case "antigravity":
		// <root>/brain/<id>/.system_generated/logs/transcript.jsonl -> <root>
		root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(session.LogPath)))))
		return map[string]string{"ANTIGRAVITY_CLI_DIR": root}
	default:
		return nil
	}
}

func TestIntegrationAdapterContractSameCanonicalSessionComparesResolvedPathsAndIDs(t *testing.T) {
	dir := testutil.CanonicalTempDir(t)
	logPath := filepath.Join(dir, "session.jsonl")
	require.NoError(t, os.WriteFile(logPath, []byte("{}\n"), 0o600))
	linkPath := filepath.Join(dir, "session-link.jsonl")
	require.NoError(t, os.Symlink(logPath, linkPath))

	left := &taskstate.AgentSession{ID: "sess-1", LogPath: logPath}
	sameViaLink := &taskstate.AgentSession{ID: "sess-1", LogPath: linkPath}
	diffID := &taskstate.AgentSession{ID: "sess-2", LogPath: logPath}

	same, err := agent.SameCanonicalSession(left, sameViaLink)
	require.NoError(t, err)
	assert.True(t, same)

	same, err = agent.SameCanonicalSession(left, diffID)
	require.NoError(t, err)
	assert.False(t, same)

	same, err = agent.SameCanonicalSession(nil, left)
	require.NoError(t, err)
	assert.False(t, same)
}
