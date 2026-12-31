//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/cli"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunSharedCodexProfileUsesEachTasksMode(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	interactiveTask := fixture.createOpenTask("Interactive task")
	fixture.withAgentExitingWithoutCompletion(2)
	fixture.configureImplementer("codex-medium", agent.Profile{Harness: "codex", Model: "gpt-5.4", Thinking: "high"})

	fixture.mustExecute("task", "start", interactiveTask, "--interactive")
	fixture.mustExecute("task", "run", interactiveTask)
	fixture.mustExecute("task", "run", taskID)

	require.Len(t, fixture.agent.launches, 2)
	interactive := fixture.agent.launches[0]
	assert.Equal(t, "codex-medium", interactive.command.Name)
	assert.NotContains(t, interactive.command.Args, "exec")
	started, _ := fixture.loadFinalTask(interactiveTask)
	require.Len(t, started.Runs, 1)
	assert.True(t, started.Runs[0].Execution.Interactive)

	launch := fixture.agent.launches[1]
	prompt := "Implementing " + taskID + " An open task - " + agent.RenderBootstrapPrompt()
	args := []string{"exec", "--model", "gpt-5.4", "--dangerously-bypass-approvals-and-sandbox", "-c", "model_reasoning_effort=high", prompt}
	assert.Equal(t, "codex", launch.command.Command)
	assert.Equal(t, args, launch.command.Args)
	assert.Equal(t, prompt, launch.environment["ORPHEUS_AGENT_PROMPT"])
	_, worktree := fixture.expectedTarget(taskID)
	assert.Equal(t, worktree, launch.dir)
	final, _ := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 1)
	execution := final.Runs[0].Execution
	assert.Equal(t, "codex-medium", execution.Agent)
	assert.Equal(t, "codex", execution.Harness)
	assert.Equal(t, "codex", execution.Command)
	assert.Equal(t, "gpt-5.4", execution.Model)
	assert.False(t, execution.Interactive)
	assert.Equal(t, args, execution.Args)
}

func TestIntegrationWorkflowTaskRunStructuredAntigravityProfileBuildsAttachedCommandAndCapturesSession(t *testing.T) {
	t.Run("unique match", func(t *testing.T) {
		fixture := newCommandWorkflow(t).withTaskRunner()
		taskID := fixture.withOpenTask()
		repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("change.txt", "done\n") })
		fixture.configureImplementer("agy-default", agent.Profile{Harness: "antigravity", Model: "gemini-2.5-pro"})
		sessions := fixture.captureAntigravitySession("agy-impl-conv")
		fixture.mustExecute("task", "start", taskID, "--interactive")

		stdout, stderr, err := fixture.execute("task", "run", taskID)

		require.NoError(t, err, "stderr: %s", stderr)
		assert.Contains(t, stdout, "Recorded completion for "+taskID)
		assert.NotContains(t, stderr, "session attribution is ambiguous")
		assert.Contains(t, stderr, "  ✓ Captured agent usage and costs\n")
		for _, forbidden := range []string{"22800", "12000", "49500", "$", "USD", "tokens"} {
			assert.NotContains(t, stderr, forbidden, "progress usage confirmation must omit counts and amounts")
		}
		launch := fixture.onlyAgentLaunch()
		_, worktree := fixture.expectedTarget(taskID)
		sessionName := "Implementing " + taskID + " An open task"
		prompt := sessionName + " - " + agent.RenderBootstrapPrompt()
		args := []string{"--model", "gemini-2.5-pro", "--dangerously-skip-permissions", "--prompt-interactive", prompt}
		assert.Equal(t, "agy", launch.command.Command)
		assert.Equal(t, args, launch.command.Args)
		assert.Equal(t, prompt, launch.environment["ORPHEUS_AGENT_PROMPT"])

		capture := sessions.onlyCapture(t)
		assert.Equal(t, "antigravity", capture.Harness)
		assert.Equal(t, worktree, capture.ExecutionDir)
		assert.Equal(t, sessionName, capture.SessionName)
		assert.Equal(t, antigravityWorkflowFixtureRoot, capture.Env["ANTIGRAVITY_CLI_DIR"])

		final, _ := fixture.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		execution := final.Runs[0].Execution
		assert.Equal(t, taskstate.RunStatusSucceeded, execution.Status)
		assert.Equal(t, "agy-default", execution.Agent)
		assert.Equal(t, "antigravity", execution.Harness)
		assert.Equal(t, "agy", execution.Command)
		assert.Equal(t, "gemini-4-neon-high", execution.Model)
		assert.Equal(t, "default", execution.Thinking)
		assert.True(t, execution.Interactive)
		assert.Equal(t, args, execution.Args)
		assert.Equal(t, &sessions.session, execution.Session)
		assert.Equal(t, "gemini-4-neon-high", execution.ObservedModel)
		assert.Equal(t, &taskstate.AgentUsage{
			InputTokens: 12_000, CachedInputTokens: 10_000, OutputTokens: 800, TotalTokens: 22_800,
		}, execution.Usage)
		require.NotNil(t, execution.UsageCost)
		assert.Equal(t, work.UsageCostKindEstimatedAPIEquivalent, execution.UsageCost.Kind)
		assert.Equal(t, int64(49_500), execution.UsageCost.AmountMicroUSD)
		assert.Equal(t, taskstate.UsageCaptureCaptured, execution.UsageCapture.Status)
		assert.Equal(t, "matched_antigravity_session", execution.UsageCapture.Reason)
		assert.Equal(t, 1, execution.UsageCapture.CandidateCount)

		statsOut, statsErr := fixture.mustExecute("task", "stats", taskID)
		assert.Empty(t, statsErr)
		assert.Contains(t, statsOut, "antigravity")
		assert.Contains(t, statsOut, "gemini-4-neon-high")
		assert.Contains(t, statsOut, "total=22800 input=12000 cached_input=10000 output=800 reasoning_output=0")
		assert.Contains(t, statsOut, "estimated API-equivalent cost=$0.049500 kind=estimated_api_equivalent pricing=google/gemini-4-neon/standard")

		closedAt := time.Now().UTC()
		item := fixture.backend.tasks[taskID]
		item.Status = taskmodel.StatusClosed
		item.ClosedAt = &closedAt
		fixture.backend.tasks[taskID] = item

		cohortOut, cohortErr := fixture.mustExecute("task", "stats", "--group", "day", "--view", "implementation-model", "--detail")
		assert.Empty(t, cohortErr)
		assert.Contains(t, cohortOut, "gemini-4-neon-high")
		assert.Contains(t, cohortOut, "Model gemini-4-neon-high · antigravity · default")
	})

	t.Run("ambiguous match reports candidate details without selecting session", func(t *testing.T) {
		fixture := newCommandWorkflow(t).withTaskRunner()
		taskID := fixture.withOpenTask()
		repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		fixture.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("change.txt", "done\n") })
		fixture.configureImplementer("agy-default", agent.Profile{Harness: "antigravity", Model: "gemini-2.5-pro"})
		sessions := fixture.captureAntigravityAmbiguousSessions("agy-impl-a", "agy-impl-b")

		stdout, stderr, err := fixture.execute("task", "run", taskID)

		require.NoError(t, err, "stderr: %s", stderr)
		assert.Contains(t, stdout, "Recorded completion for "+taskID)
		assert.NotContains(t, stderr, "Captured agent usage", "ambiguous usage capture must omit confirmation")
		_, worktree := fixture.expectedTarget(taskID)
		sessionName := "Implementing " + taskID + " An open task"
		capture := sessions.onlyCapture(t)
		assert.Equal(t, "antigravity", capture.Harness)
		assert.Equal(t, worktree, capture.ExecutionDir)
		assert.Equal(t, sessionName, capture.SessionName)
		assertAmbiguousAntigravityOutput(t, stderr, sessionName, worktree, "agy-impl-a", "agy-impl-b")

		final, _ := fixture.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		execution := final.Runs[0].Execution
		assert.Equal(t, taskstate.RunStatusSucceeded, execution.Status)
		assert.Nil(t, execution.Session)
		assert.Nil(t, execution.Usage)
		assert.Equal(t, taskstate.UsageCaptureAmbiguous, execution.UsageCapture.Status)
		assert.Equal(t, "multiple_matching_antigravity_sessions", execution.UsageCapture.Reason)
		assert.Equal(t, 2, execution.UsageCapture.CandidateCount)
	})
}

func TestIntegrationWorkflowTaskRunStructuredPiProfilePersistsUsageForEveryStartedOutcome(t *testing.T) {
	zeroCost := &taskstate.AgentUsageCost{Kind: "reported", Currency: "USD", AmountMicroUSD: 0}
	for _, test := range []struct {
		name           string
		err            error
		cancelCtx      bool
		expireDeadline bool
		status         taskstate.RunStatus
		adjustUsage    func(*taskstate.RecordRunUsageOptions)
		wantUsageLine  string
		forbidUsageSub string
	}{
		{
			name:          "success without completion",
			status:        taskstate.RunStatusSucceeded,
			wantUsageLine: "  ✓ Captured agent usage and costs\n",
		},
		{
			name:   "runtime failure",
			err:    errors.New("implementation failed"),
			status: taskstate.RunStatusFailed,
			adjustUsage: func(u *taskstate.RecordRunUsageOptions) {
				u.UsageCost = nil
			},
			wantUsageLine:  "  ✓ Captured agent usage\n",
			forbidUsageSub: "Captured agent usage and costs",
		},
		{
			name:      "cancellation",
			err:       context.Canceled,
			cancelCtx: true,
			status:    taskstate.RunStatusFailed,
			adjustUsage: func(u *taskstate.RecordRunUsageOptions) {
				u.UsageCost = zeroCost
			},
			wantUsageLine: "  ✓ Captured agent usage and costs\n",
		},
		{
			name:      "cancellation with unknown usage",
			err:       context.Canceled,
			cancelCtx: true,
			status:    taskstate.RunStatusFailed,
			adjustUsage: func(u *taskstate.RecordRunUsageOptions) {
				*u = taskstate.RecordRunUsageOptions{
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "session unavailable"},
				}
			},
			forbidUsageSub: "Captured agent usage",
		},
		{
			name:           "deadline with ambiguous usage",
			err:            context.DeadlineExceeded,
			expireDeadline: true,
			status:         taskstate.RunStatusFailed,
			adjustUsage: func(u *taskstate.RecordRunUsageOptions) {
				*u = taskstate.RecordRunUsageOptions{
					UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple sessions", CandidateCount: 2},
				}
			},
			forbidUsageSub: "Captured agent usage",
		},
		{
			name:   "session match without token usage",
			status: taskstate.RunStatusSucceeded,
			adjustUsage: func(u *taskstate.RecordRunUsageOptions) {
				u.Usage = nil
				u.UsageCost = nil
			},
			forbidUsageSub: "Captured agent usage",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			runCase := func(t *testing.T) {
				fixture := newCommandWorkflow(t).withTaskRunner()
				taskID := fixture.withOpenTask()
				fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
				fixture.withAgentExitingWithoutCompletion(1)
				fixture.agent.outcomes[0].err = test.err
				fixture.configureImplementer("pi-medium", agent.Profile{Harness: "pi", Model: "openai-codex/gpt-5.5", Thinking: "high"})
				captured := aCapturedPiUsage()
				if test.adjustUsage != nil {
					test.adjustUsage(&captured)
				}
				var ctx context.Context
				var cancel context.CancelFunc
				if test.expireDeadline {
					ctx, cancel = context.WithTimeout(t.Context(), time.Second)
				} else {
					ctx, cancel = context.WithCancel(t.Context())
				}
				defer cancel()
				if test.cancelCtx {
					fixture.agent.outcomes[0].runCommands = func(cli.CommandOptions) error {
						cancel()
						return nil
					}
				} else if test.expireDeadline {
					fixture.agent.outcomes[0].runCommands = func(cli.CommandOptions) error {
						<-ctx.Done()
						return nil
					}
				}
				var captures []agent.UsageCaptureOptions
				fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
					captures = append(captures, opts)
					require.Len(t, fixture.agent.launches, 1)
					assert.True(t, fixture.agent.launches[0].returned, "usage capture must wait for process cleanup")
					assert.NoError(t, opts.Context.Err(), "cancellation must not prevent accounting")
					require.NotNil(t, fixture.agent.launches[0].exit)
					assert.Equal(t, fixture.agent.launches[0].exit.At, opts.ObservedExitAt)
					result := captured
					if result.Session != nil {
						session := *result.Session
						session.LogPath = opts.SessionPath
						result.Session = &session
					}
					return result
				}

				_, stderr, err := fixture.executeContext(ctx, "task", "run", taskID)

				if test.err == nil {
					require.NoError(t, err, "stderr: %s", stderr)
					assert.Contains(t, stderr, "✗ Agent exited successfully without completion (")
				} else {
					require.ErrorIs(t, err, test.err)
					assert.Contains(t, stderr, "✗ Agent exited with error without completion (")
				}
				if test.wantUsageLine != "" {
					assert.Contains(t, stderr, test.wantUsageLine)
				}
				if test.forbidUsageSub != "" {
					assert.NotContains(t, stderr, test.forbidUsageSub)
				}
				final, _ := fixture.loadFinalTask(taskID)
				require.Len(t, final.Runs, 1)
				execution := final.Runs[0].Execution
				assert.Equal(t, test.status, execution.Status)
				assert.Equal(t, 4242, execution.ChildPID)
				require.IsType(t, &work.ExitedProcess{}, execution.Process)
				if test.err == nil {
					assert.Zero(t, *execution.Process.(*work.ExitedProcess).Code)
				} else {
					assert.Equal(t, 1, *execution.Process.(*work.ExitedProcess).Code)
				}
				assert.Nil(t, final.Runs[0].Completion)
				assert.Empty(t, final.Reviews)
				assert.Equal(t, "pi-medium", execution.Agent)
				assert.False(t, execution.Interactive)
				assert.Equal(t, "pi", execution.Harness)
				assert.Equal(t, "openai-codex/gpt-5.5", execution.Model)
				require.Len(t, captures, 1)
				capture := captures[0]
				expectedSessionDir, dirErr := fixture.paths.DataPath(filepath.Join("repos", "alpha", "sessions", taskID))
				require.NoError(t, dirErr)
				assert.Equal(t, expectedSessionDir, filepath.Dir(capture.SessionPath))
				assert.Equal(t, ".jsonl", filepath.Ext(capture.SessionPath))
				_, listErr := fixture.paths.ListDataFiles(filepath.Join("repos", "alpha", "sessions", taskID))
				require.NoError(t, listErr, "Pi session parent directory must exist before launch")
				launch := fixture.onlyAgentLaunch()
				assert.Equal(t, capture.SessionPath, piSessionArgValue(t, launch.command.Args))
				if captured.Session != nil {
					assert.Equal(t, &taskstate.AgentSession{ID: captured.Session.ID, LogPath: capture.SessionPath}, execution.Session)
				} else {
					assert.Equal(t, &taskstate.AgentSession{LogPath: capture.SessionPath}, execution.Session)
				}
				assert.Equal(t, captured.Usage, execution.Usage)
				assert.Equal(t, captured.UsageCost, execution.UsageCost)
				assert.Equal(t, captured.UsageCapture.Status, execution.UsageCapture.Status)
				assert.Equal(t, captured.UsageCapture.Reason, execution.UsageCapture.Reason)
				assert.Equal(t, captured.UsageCapture.CandidateCount, execution.UsageCapture.CandidateCount)
				assert.NotNil(t, execution.UsageCapture.CapturedAt)
				_, worktree := fixture.expectedTarget(taskID)
				assert.Equal(t, "pi", capture.Harness)
				assert.Equal(t, worktree, capture.ExecutionDir)
				assert.Equal(t, execution.SessionName, capture.SessionName)
				assert.Equal(t, execution.StartedAt, capture.StartedAt)
				assert.Equal(t, commandWorkflowRoot(t)+"/home", capture.Env["HOME"])
				assert.Equal(t, "alpha", capture.RepoID)
				assert.Equal(t, taskID, capture.TaskID)
				assert.Equal(t, 1, capture.Attempt)
				assert.NotNil(t, capture.Logger)
			}
			if test.expireDeadline {
				synctest.Test(t, runCase)
			} else {
				runCase(t)
			}
		})
	}
}

func TestIntegrationWorkflowTaskRunAgentFlagOverridesConfiguredDefault(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.withAgentExitingWithoutCompletion(1)
	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "default"}, map[string]agent.Profile{
		"default": {Command: "must-not-run"},
		"custom":  {Command: "selected-agent", Args: []string{"selected", "{{prompt}}"}},
	})

	fixture.mustExecute("task", "start", "--agent", "custom", "--interactive=false", taskID)
	_, stderr, err := fixture.execute("task", "run", taskID)

	require.NoError(t, err, "stderr: %s", stderr)
	launch := fixture.onlyAgentLaunch()
	assert.Equal(t, "custom", launch.command.Name)
	assert.Equal(t, "selected-agent", launch.command.Command)
	assert.Equal(t, []string{"selected", agent.RenderBootstrapPrompt()}, launch.command.Args)
	final, _ := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 1)
	assert.Equal(t, "custom", final.Runs[0].Execution.Profile)
	assert.False(t, final.Runs[0].Execution.Interactive)
}

func TestIntegrationWorkflowTaskRunUnknownProfilePreventsLaunch(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.configureImplementer("known", agent.Profile{Command: "unused-agent"})

	stdout, stderr, err := fixture.execute("task", "start", "--agent", "missing", taskID)

	assert.ErrorContains(t, err, "resolve agent profile")
	assert.ErrorContains(t, err, `agent profile "missing" is not configured`)
	assert.Empty(t, stdout)
	assert.Empty(t, stderr)
	assert.Empty(t, fixture.agent.launches)
	final, _ := fixture.loadFinalTask(taskID)
	assert.Empty(t, final.Runs)
}

func aCapturedPiUsage() taskstate.RecordRunUsageOptions {
	capturedAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	return taskstate.RecordRunUsageOptions{
		Session:      &taskstate.AgentSession{ID: "task-run-session", LogPath: "/fixture/pi/session.jsonl"},
		Usage:        &taskstate.AgentUsage{InputTokens: 150, CachedInputTokens: 20, OutputTokens: 30, ReasoningOutputTokens: 5, TotalTokens: 180},
		UsageCost:    &taskstate.AgentUsageCost{Kind: "reported", Currency: "USD", AmountMicroUSD: 1240},
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CapturedAt: &capturedAt},
	}
}
