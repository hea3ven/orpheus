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

func TestPrepareFollowUpResumeBuildsStructuredCommandsInBothLaunchModes(t *testing.T) {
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
		})
	}
}

func TestPrepareFollowUpResumeSelectsLatestUsableCompatibleRun(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	older := writeResumeTestSession(t, "pi", workdir, "older")
	latest := writeResumeTestSession(t, "pi", workdir, "latest")
	guessed := writeResumeTestSession(t, "pi", workdir, "timing-guess")
	proximityMatch := resumeTestRun(11, "implementer", "pi", guessed)
	proximityMatch.Execution.UsageCapture = taskstate.AgentUsageCapture{
		Status: taskstate.UsageCaptureCaptured, Reason: "matched_closest_pi_session", CandidateCount: 2,
	}
	laterAmbiguity := resumeTestRun(12, "implementer", "pi", guessed)
	laterAmbiguity.Execution.UsageCapture = taskstate.AgentUsageCapture{
		Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1,
	}
	laterAmbiguity.Execution.SessionAmbiguityCount = 2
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
		failed, incomplete, reviewer, syncConflict, proximityMatch, laterAmbiguity,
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

func TestPrepareFollowUpResumeSelectsSuccessfulResumedRunAfterCaptureReadFailure(t *testing.T) {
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
	assert.Contains(t, capture.UsageCapture.Reason, "read_resumed_session_failed")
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

func TestPrepareFollowUpResumeFallsBackForRawIncompatibleAndUnsafeState(t *testing.T) {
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
	appendSessionLog(t, conflicting.LogPath, `{"type":"session","version":3,"id":"different","timestamp":"2026-07-07T10:00:00Z","cwd":"`+workdir+`"}`+"\n")
	unreadable := writeResumeTestSession(t, "pi", workdir, "unreadable")
	appendSessionLog(t, unreadable.LogPath, `{"type":"message","message":{"role":"toolResult","content":"`+strings.Repeat("x", 5<<20)+`"}}`+"\n")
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
			name:    "non-resumable structured harness",
			command: agent.CommandSnapshot{AgentName: "agy", Harness: "antigravity", Command: "agy", Args: []string{"--print", "prompt"}},
			want:    `structured harness "antigravity", which does not support session resumption`,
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
			if tt.name == "non-resumable structured harness" {
				assert.NotContains(t, launch.FallbackReason, "raw command")
			}
		})
	}
}

func TestPrepareFollowUpResumeFallsBackWhenCodexHomeChanged(t *testing.T) {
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
}

func TestPrepareFollowUpResumeRejectsDuplicateCodexSessionIDs(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	session := writeResumeTestSession(t, "codex", workdir, "codex-session")
	duplicatePath := filepath.Join(filepath.Dir(session.LogPath), "restored-session.jsonl")
	writeCodexSessionLog(t, duplicatePath, workdir, session.ID)
	state := resumeTestState(1, "implementer", "codex", session)
	env := resumeTestEnvironment("codex", session)

	for _, nonInteractive := range []bool{false, true} {
		name := "interactive"
		if nonInteractive {
			name = "exec"
		}
		t.Run(name, func(t *testing.T) {
			command := resumeTestCommand("codex", nonInteractive)
			got, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
				Command: command, State: state, ExecutionDir: workdir,
				Env: env,
			})

			assert.Equal(t, command.Args, got.Args)
			require.NotNil(t, launch)
			assert.Equal(t, taskstate.AgentLaunchFresh, launch.Mode)
			assert.Contains(t, launch.FallbackReason, "session id is ambiguous")
			assert.Contains(t, launch.FallbackReason, duplicatePath)
		})
	}
}

func TestCaptureUsageReportsUnknownWhenResumedBaselineIsUnavailable(t *testing.T) {
	tests := []struct {
		name        string
		harness     string
		counterFree string
		usageRecord string
	}{
		{
			name:        "Pi",
			harness:     "pi",
			usageRecord: `{"type":"message","id":"follow-up","timestamp":"2026-07-07T10:02:00Z","message":{"role":"assistant","usage":{"input":11,"output":7,"totalTokens":18,"cost":{"total":0.000321}}}}` + "\n",
		},
		{
			name:        "Codex rate-limits update without counters",
			harness:     "codex",
			counterFree: `{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{}}}` + "\n",
			usageRecord: `{"timestamp":"2026-07-07T10:02:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":17,"output_tokens":13,"total_tokens":30}}}}` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
			require.NoError(t, os.MkdirAll(workdir, 0o755))
			session := writeResumeTestSessionWithoutUsage(t, tt.harness, workdir, tt.harness+"-session")
			if tt.counterFree != "" {
				appendSessionLog(t, session.LogPath, tt.counterFree)
			}
			env := resumeTestEnvironment(tt.harness, session)
			_, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
				Command: resumeTestCommand(tt.harness, false), State: resumeTestState(1, "implementer", tt.harness, session),
				ExecutionDir: workdir, Env: env,
			})
			require.Equal(t, taskstate.AgentLaunchResumed, launch.Mode)
			assert.Nil(t, launch.UsageBaseline)

			file, err := os.OpenFile(session.LogPath, os.O_APPEND|os.O_WRONLY, 0o644)
			require.NoError(t, err)
			_, err = file.WriteString(tt.usageRecord)
			require.NoError(t, err)
			require.NoError(t, file.Close())

			got := agent.CaptureUsage(agent.UsageCaptureOptions{
				Harness: tt.harness, ExecutionDir: workdir, Env: env, Launch: launch,
			})
			assert.Nil(t, got.Usage)
			assert.Nil(t, got.UsageCost)
			assert.Equal(t, taskstate.UsageCaptureUnknown, got.UsageCapture.Status)
			assert.Equal(t, "resumed_session_usage_baseline_unavailable", got.UsageCapture.Reason)
		})
	}
}

func TestExecuteFailedResumedPiAccountsOnlyIncrementalUsageAndCost(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	startedAt := time.Now().UTC()
	session := taskstate.AgentSession{ID: "pi-session", LogPath: filepath.Join(testutil.CanonicalTempDir(t), "pi-session.jsonl")}
	writePiSessionLog(t, session.LogPath, piSessionLogFixture{cwd: workdir, sessionID: session.ID, startedAt: startedAt.Add(-time.Minute)})
	state := resumeTestState(1, "implementer", "pi", session)
	_, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
		Command: resumeTestCommand("pi", false), State: state, ExecutionDir: workdir,
	})
	require.Equal(t, taskstate.AgentLaunchResumed, launch.Mode)

	runErr := errors.New("repair failed")
	result := agent.Execute(context.Background(), executionLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
		require.NoError(t, opts.OnStart(4321))
		messageAt := time.Now().UTC().Format(time.RFC3339Nano)
		appendSessionLog(t, session.LogPath, `{"type":"message","id":"follow-up","timestamp":"`+messageAt+`","message":{"role":"assistant","usage":{"input":11,"output":7,"cacheRead":3,"reasoning":2,"totalTokens":18,"cost":{"total":0.000321}}}}`+"\n")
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

func TestExecuteCanceledResumedCodexAccountsOnlyIncrementalUsage(t *testing.T) {
	workdir := filepath.Join(testutil.CanonicalTempDir(t), "worktree")
	require.NoError(t, os.MkdirAll(workdir, 0o755))
	session := writeResumeTestSession(t, "codex", workdir, "codex-session")
	state := resumeTestState(1, "implementer", "codex", session)
	env := resumeTestEnvironment("codex", session)
	_, launch := agent.PrepareFollowUpResume(agent.FollowUpResumeOptions{
		Command: resumeTestCommand("codex", true), State: state, ExecutionDir: workdir, Env: env,
	})
	require.Equal(t, taskstate.AgentLaunchResumed, launch.Mode)

	file, err := os.OpenFile(session.LogPath, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = file.WriteString(`{"timestamp":"2026-07-07T10:02:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":140,"cached_input_tokens":50,"output_tokens":80,"reasoning_output_tokens":10,"total_tokens":220}}}}` + "\n")
	require.NoError(t, err)
	require.NoError(t, file.Close())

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
		Usage:        agent.UsageCaptureOptions{Env: env, Launch: launch},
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
	if harness == "pi" {
		args := []string{"--model", "gpt-5", "--name", "Follow-up session", "Run orpheus agent context now."}
		if nonInteractive {
			args = append([]string{"--print"}, args...)
		}
		return agent.CommandSnapshot{AgentName: "implementer", Command: "pi", Args: args, Harness: "pi", Model: "gpt-5"}
	}
	args := []string{"--model", "gpt-5", "--dangerously-bypass-approvals-and-sandbox", "Run orpheus agent context now."}
	if nonInteractive {
		args = append([]string{"exec"}, args...)
	}
	return agent.CommandSnapshot{AgentName: "implementer", Command: "codex", Args: args, Harness: "codex", Model: "gpt-5"}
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
	path := filepath.Join(root, harness+"-session.jsonl")
	if harness == "pi" {
		writePiSessionLog(t, path, piSessionLogFixture{
			cwd: workdir, sessionID: sessionID, sessionName: "Implementation", startedAt: time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC),
		})
	} else {
		path = filepath.Join(root, "sessions", harness+"-session.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		writeCodexSessionLog(t, path, workdir, sessionID)
	}
	return taskstate.AgentSession{ID: sessionID, LogPath: path}
}

func writeResumeTestSessionWithoutUsage(t *testing.T, harness string, workdir string, sessionID string) taskstate.AgentSession {
	t.Helper()
	session := writeResumeTestSession(t, harness, workdir, sessionID)
	timestamp := time.Date(2026, 7, 7, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	var content string
	if harness == "pi" {
		content = `{"type":"session","version":3,"id":"` + sessionID + `","timestamp":"` + timestamp + `","cwd":"` + workdir + `"}` + "\n"
	} else {
		content = `{"timestamp":"` + timestamp + `","type":"session_meta","payload":{"session_id":"` + sessionID + `","id":"` + sessionID + `","timestamp":"` + timestamp + `","cwd":"` + workdir + `","model":"gpt-5"}}` + "\n"
	}
	require.NoError(t, os.WriteFile(session.LogPath, []byte(content), 0o644))
	return session
}

func resumeTestEnvironment(harness string, session taskstate.AgentSession) map[string]string {
	if harness != "codex" {
		return nil
	}
	return map[string]string{"CODEX_HOME": filepath.Dir(filepath.Dir(session.LogPath))}
}
