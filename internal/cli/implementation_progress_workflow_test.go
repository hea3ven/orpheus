//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowImplementationProgressContextTimingAndNoMidRunOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		script := f.withReviewCommands()
		f.budget(4)
		f.configureAgentProfiles(
			agent.AgentDefaults{Implementer: "pi-impl"},
			map[string]agent.Profile{"pi-impl": {Harness: "pi", Model: "gpt-5"}},
		)

		check1 := script.check("unit", checkResult{code: 1}, checkResult{code: 1}, checkResult{})
		f.configureReviewPipeline("checks", []review.Step{
			{Kind: review.KindCheck, Name: "unit", Command: check1},
		})

		var session taskstate.AgentSession
		var sessionStartedAt time.Time
		captureCount := 0
		f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			captureCount++
			currentSession := session
			if captureCount == 1 {
				sessionStartedAt = opts.StartedAt
				session = taskstate.AgentSession{ID: "sess-1", LogPath: opts.SessionPath}
				currentSession = session
			} else if opts.SessionPath != "" {
				currentSession = taskstate.AgentSession{ID: "sess-fresh", LogPath: opts.SessionPath}
			}
			return taskstate.RecordRunUsageOptions{
				Session:      &currentSession,
				Usage:        &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 25, TotalTokens: 125},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session"},
			}
		}

		allowSessionReuse := true
		f.options.Dependencies.InspectResumeSession = func(harness string, recorded *taskstate.AgentSession, dir string, _ map[string]string) (agent.ResumeSessionSnapshot, error) {
			if !allowSessionReuse {
				return agent.ResumeSessionSnapshot{}, errors.New("session log rotated")
			}
			return agent.ResumeSessionSnapshot{Session: *recorded, StartedAt: sessionStartedAt}, nil
		}

		var stderrBuf bytes.Buffer
		var stderrBeforeHandoff, stderrAfterHandoff string

		// Attempt 1: initial implementation runs for 12s, calls agent done mid-run, and edits files.
		f.agent.outcomes = []semanticAgentOutcome{
			{
				runCommands: func(options cli.CommandOptions) error {
					stderrBeforeHandoff = stderrBuf.String()
					checkout, err := repo.checkout(options.AgentWorkingDirectory)
					require.NoError(t, err)
					checkout.write("app.go", "package app\n")
					time.Sleep(12 * time.Second)
					_, doneErrOut, err := executeRootCommand(
						cli.NewRootCommandWithOptions(options),
						"agent", "done",
						"--commit-subject", "Initial implementation",
						"--commit-body", "Added app.go.",
						"--pr-description", "Cumulative PR description.",
						"--technical-explanation", "Initial technical explanation.",
					)
					require.NoError(t, err)
					assert.Empty(t, doneErrOut)
					stderrAfterHandoff = stderrBuf.String()
					return nil
				},
			},
			// Attempt 2: reply-only follow-up reusing R1 and reusing Attempt 1 session, lasting 2m 34s.
			{
				runCommands: func(options cli.CommandOptions) error {
					allowSessionReuse = false
					time.Sleep(2*time.Minute + 34*time.Second)
					_, _, err := executeRootCommand(
						cli.NewRootCommandWithOptions(options),
						"agent", "done",
						"--commit-subject", "Unchanged reply follow-up",
						"--commit-body", "No file changes yet.",
						"--technical-explanation", "Replied without changing files.",
					)
					require.NoError(t, err)
					return nil
				},
			},
			// Attempt 3: second follow-up after R1 was reused, session falls back to fresh, lasting 5s.
			{
				runCommands: func(options cli.CommandOptions) error {
					checkout, err := repo.checkout(options.AgentWorkingDirectory)
					require.NoError(t, err)
					checkout.write("app.go", "package app\nfunc fixed() {}\n")
					time.Sleep(5 * time.Second)
					_, _, err = executeRootCommand(
						cli.NewRootCommandWithOptions(options),
						"agent", "done",
						"--commit-subject", "Fix unit check",
						"--commit-body", "Fixed unit.",
						"--technical-explanation", "Fixed unit check.",
					)
					require.NoError(t, err)
					return nil
				},
			},
		}

		f.mustExecute("task", "start", "--repo-root", "--pipeline", "checks", taskID)
		f.withPRDelivery(repo)
		err := f.runWithWriters("k\nk\n", io.Discard, &stderrBuf, "task", "run", taskID)
		require.NoError(t, err, "stderr: %s", stderrBuf.String())

		// Before child output: selected implementer was already reported, with no mid-run progress.
		assert.Contains(t, stderrBeforeHandoff, "◆ IMPLEMENTATION\n  Implementer: pi-impl\n")
		assert.NotContains(t, stderrBeforeHandoff, "Attempt: 1\n")
		assert.Equal(t, stderrBeforeHandoff, stderrAfterHandoff, "no progress emitted while agent runs or submits completion")

		stderr := stderrBuf.String()
		// Attempt 1 timed result.
		assert.Contains(t, stderr, "  ✓ Agent finished successfully (12s)\n  ✓ Captured agent usage\n")

		// Attempt 2: fresh Implementation entry (not workflow resumed), targeted finding 1, and actual session reuse.
		attempt2Block := strings.Join([]string{
			"◆ IMPLEMENTATION",
			"  Attempt: 2",
			"  Implementer: pi-impl",
			"  Follow-up: R1 · finding 1",
			"  Session: reused from attempt 1 (sess-1)",
		}, "\n")
		assert.Contains(t, stderr, attempt2Block+"\n")
		assert.Contains(t, stderr, "  ✓ Agent finished successfully (2m 34s)\n")
		assert.NotContains(t, stderr, "◆ IMPLEMENTATION · resumed", "session reuse must not be presented as workflow resumption")

		// Attempt 3: Attempt 2 reused R1 unchanged, so follow-up is still R1; fallback to fresh omits Session reuse.
		attempt3Block := strings.Join([]string{
			"◆ IMPLEMENTATION",
			"  Attempt: 3",
			"  Implementer: pi-impl",
			"  Follow-up: R1 · finding 1",
		}, "\n")
		assert.Contains(t, stderr, attempt3Block+"\n")
		assert.NotContains(t, stderr, attempt3Block+"\n  Session:", "fresh fallback must not claim session reuse")
		assert.Contains(t, stderr, "  ✓ Agent finished successfully (5s)\n")
	})

	t.Run("follow-up targeting multiple findings formats plural finding numbers", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "initial\n") })
		f.configureAgentProfiles(
			agent.AgentDefaults{Implementer: "builder"},
			map[string]agent.Profile{"builder": {Command: "builder"}},
		)
		checkout := f.captureImplementationBeforeReview(taskID, repo)
		store := workstate.NewStore(f.paths)
		priorState, err := store.Load("alpha", taskID)
		require.NoError(t, err)
		w := priorState.ActiveWorkflow()
		output, ok := w.LatestOutput()
		require.True(t, ok)
		at := time.Now().UTC()
		w.ReviewContracts = append(w.ReviewContracts, work.ReviewContract{
			PipelineKey: "checks",
			Slots:       []work.ReviewSlot{{Kind: work.ReviewCheck, ConfigKey: "unit"}},
		})
		w.Phases = append(w.Phases, &work.ReviewPhase{
			Contract:  len(w.ReviewContracts) - 1,
			StartedAt: at,
			Scope: work.ReviewScope{
				Requirements: "Check the filter",
				Output:       output,
				Destination:  &work.Destination{Remote: "origin", Branch: "main", Commit: checkout.initial},
			},
			Steps: []work.ReviewStep{&work.CheckStep{
				Slot:   0,
				Result: &work.CheckResult{ExitCode: fixtureExitCode(1), FinishedAt: at},
				Findings: []work.Finding{
					{Classification: work.FindingBlocking, Title: "First failure", Description: "First issue.", Dispositions: []work.FindingDisposition{&work.RepairRequired{At: at}}},
					{Classification: work.FindingBlocking, Title: "Second failure", Description: "Second issue.", Dispositions: []work.FindingDisposition{&work.RepairRequired{At: at}}},
				},
			}},
		})
		_, err = store.Save(priorState, priorState.Version)
		require.NoError(t, err)

		script := f.withReviewCommands()
		f.configureReviewPipeline("checks", []review.Step{
			{Kind: review.KindCheck, Name: "unit", Command: script.check("unit", checkResult{})},
		})
		f.budget(2)
		f.withPRDelivery(repo)
		f.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "repaired\n") })

		_, stderr, err := f.execute("task", "run", taskID)
		require.NoError(t, err, "stderr: %s", stderr)

		expectedBlock := strings.Join([]string{
			"◆ IMPLEMENTATION",
			"  Attempt: 2",
			"  Implementer: builder",
			"  Follow-up: R1 · findings 1, 2",
		}, "\n")
		assert.Contains(t, stderr, expectedBlock+"\n")
		assert.NotContains(t, stderr, "Follow-up: R1 · finding 1, 2")
		final, _ := f.loadFinalTask(taskID)
		require.Len(t, final.Runs, 2)
		require.NotNil(t, final.Runs[1].ReviewFollowUp)
		assert.Equal(t, []int{0, 1}, final.Runs[1].ReviewFollowUp.FindingIndexes)
	})
}

func TestIntegrationWorkflowImplementationProgressUsageAndCostConfirmations(t *testing.T) {
	capturedAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name            string
		usage           taskstate.RecordRunUsageOptions
		agentErr        error
		wantLine        string
		forbidSubstr    []string
		wantDiagnostics []string
	}{
		{
			name: "captured usage with positive cost omits counts and amounts",
			usage: taskstate.RecordRunUsageOptions{
				Session:      &taskstate.AgentSession{ID: "sess-pos"},
				Usage:        &taskstate.AgentUsage{InputTokens: 15432, OutputTokens: 987, TotalTokens: 16419},
				UsageCost:    &taskstate.AgentUsageCost{Kind: "reported", Currency: "USD", AmountMicroUSD: 456789},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CapturedAt: &capturedAt},
			},
			wantLine:     "  ✓ Captured agent usage and costs\n",
			forbidSubstr: []string{"15432", "16419", "987", "456789", "$", "USD", "tokens"},
		},
		{
			name: "captured usage with recorded zero cost confirms costs",
			usage: taskstate.RecordRunUsageOptions{
				Session:      &taskstate.AgentSession{ID: "sess-zero"},
				Usage:        &taskstate.AgentUsage{InputTokens: 50, OutputTokens: 10, TotalTokens: 60},
				UsageCost:    &taskstate.AgentUsageCost{Kind: "reported", Currency: "USD", AmountMicroUSD: 0},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CapturedAt: &capturedAt},
			},
			wantLine:     "  ✓ Captured agent usage and costs\n",
			forbidSubstr: []string{"50", "60", "$", "USD"},
		},
		{
			name: "captured usage without cost omits costs",
			usage: taskstate.RecordRunUsageOptions{
				Session:      &taskstate.AgentSession{ID: "sess-nocost"},
				Usage:        &taskstate.AgentUsage{InputTokens: 321, OutputTokens: 45, TotalTokens: 366},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CapturedAt: &capturedAt},
			},
			wantLine:     "  ✓ Captured agent usage\n",
			forbidSubstr: []string{"Captured agent usage and costs", "321", "366"},
		},
		{
			name: "session match without token usage omits confirmation",
			usage: taskstate.RecordRunUsageOptions{
				Session:      &taskstate.AgentSession{ID: "sess-only"},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CapturedAt: &capturedAt},
			},
			forbidSubstr: []string{"Captured agent usage"},
		},
		{
			name: "unknown usage omits confirmation",
			usage: taskstate.RecordRunUsageOptions{
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "session_not_found"},
			},
			forbidSubstr: []string{"Captured agent usage"},
		},
		{
			name: "ambiguous usage omits confirmation and retains diagnostics",
			usage: taskstate.RecordRunUsageOptions{
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureAmbiguous, Reason: "multiple_matching_pi_sessions", CandidateCount: 2},
				Candidates: []taskstate.UsageCaptureCandidate{
					{SessionID: "cand-a", CWD: "/fixture/a"},
					{SessionID: "cand-b", CWD: "/fixture/b"},
				},
			},
			forbidSubstr:    []string{"Captured agent usage"},
			wantDiagnostics: []string{"Warning: pi session attribution is ambiguous (multiple_matching_pi_sessions, candidates=2)", "id=cand-a", "id=cand-b"},
		},
		{
			name:     "captured usage confirmed even on nonzero agent exit",
			agentErr: errors.New("agent crashed"),
			usage: taskstate.RecordRunUsageOptions{
				Session:      &taskstate.AgentSession{ID: "sess-fail"},
				Usage:        &taskstate.AgentUsage{InputTokens: 90, OutputTokens: 10, TotalTokens: 100},
				UsageCost:    &taskstate.AgentUsageCost{Kind: "reported", Currency: "USD", AmountMicroUSD: 500},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CapturedAt: &capturedAt},
			},
			wantLine:     "  ✓ Captured agent usage and costs\n",
			forbidSubstr: []string{"✓ Agent finished successfully"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			f.withAgentExitingWithoutCompletion(1)
			f.configureAgentProfiles(
				agent.AgentDefaults{Implementer: "pi-impl"},
				map[string]agent.Profile{"pi-impl": {Harness: "pi", Model: "gpt-5"}},
			)
			f.agent.outcomes[0].err = tc.agentErr
			f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				return tc.usage
			}

			_, stderr, err := f.execute("task", "run", taskID)
			if tc.agentErr != nil {
				require.ErrorIs(t, err, tc.agentErr)
				assert.Contains(t, stderr, "✗ Agent exited with error without completion (")
			} else {
				require.NoError(t, err, "stderr: %s", stderr)
				assert.Contains(t, stderr, "✗ Agent exited successfully without completion (")
			}
			if tc.wantLine != "" {
				assert.Contains(t, stderr, tc.wantLine)
			}
			for _, forbidden := range tc.forbidSubstr {
				assert.NotContains(t, stderr, forbidden)
			}
			for _, diag := range tc.wantDiagnostics {
				assert.Contains(t, stderr, diag)
			}
		})
	}

	t.Run("resuming completed attempt never replays prior execution or usage as new", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("work.txt", "done\n") })
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}

		// Fail output capture save on run 1 so run 2 resumes the completed Implementation phase.
		saveErr := errors.New("capture save failed")
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
			if strings.Contains(string(data), "retained_ref: refs/orpheus/revisions/") {
				return saveErr
			}
			return nil
		}))
		_, stderr1, err := f.execute("task", "run", taskID)
		require.ErrorIs(t, err, saveErr)
		assert.Contains(t, stderr1, "✓ Agent finished successfully (")
		assert.Contains(t, stderr1, "✓ Captured agent usage and costs\n")

		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
		_, stderr2, err := f.execute("task", "run", taskID)
		require.NoError(t, err, "stderr: %s", stderr2)
		assert.Contains(t, stderr2, "◆ IMPLEMENTATION · resumed\n")
		assert.NotContains(t, stderr2, "Agent finished successfully", "resumed capture must not replay prior execution")
		assert.NotContains(t, stderr2, "Agent exited", "resumed capture must not replay prior exit")
		assert.NotContains(t, stderr2, "Captured agent usage", "resumed capture must not replay prior usage")
		assert.Len(t, f.agent.launches, 1, "resumed capture must not relaunch agent")
	})
}

func TestIntegrationWorkflowImplementationProgressUnknownStatesBookkeepingAndOutcomeWriteError(t *testing.T) {
	t.Run("unresolved exit reports unknown process outcome without duration and still confirms saved usage", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.configureImplementer("builder", agent.Profile{Command: "builder"})
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}
		f.options.Dependencies.AgentLauncher = progressTestLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
			if opts.OnStart != nil {
				if err := opts.OnStart(4242); err != nil {
					return err
				}
			}
			// Deliberately omit OnExit so the process outcome remains unresolved.
			return nil
		})

		_, stderr, err := f.execute("task", "run", taskID)
		require.ErrorContains(t, err, "unresolved")
		assert.Contains(t, stderr, "  ! Agent process outcome unknown\n")
		assert.Contains(t, stderr, "    Inspect: orpheus task show workflow "+taskID+"\n")
		assert.NotContains(t, stderr, "Agent process outcome unknown (")
		assert.NotContains(t, stderr, "Agent failed to start")
		assert.NotContains(t, stderr, "Agent exited")
		assert.Contains(t, stderr, "  ✓ Captured agent usage and costs\n")

		final, _ := f.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, taskstate.RunStatusRunning, final.Runs[0].Status, "unresolved exit must keep RunningProcess")
		assert.Equal(t, aCapturedPiUsage().Usage, final.Runs[0].Execution.Usage, "usage remains recorded despite unresolved exit")
		assert.Empty(t, final.Reviews, "unresolved exit must not proceed to capture or review")
	})

	t.Run("failed state reads after observed exit report unknown completion state instead of missing completion", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			agentErr    error
			wantOutcome string
			forbid      []string
		}{
			{
				name:        "zero exit",
				wantOutcome: "  ! Agent exited successfully; completion state unknown (",
				forbid:      []string{"without completion", "Agent exited with error", "Captured agent usage"},
			},
			{
				name:        "nonzero exit",
				agentErr:    errors.New("agent crashed"),
				wantOutcome: "  ✗ Agent exited with error; completion state unknown (",
				forbid:      []string{"without completion", "after submitting completion", "Agent exited successfully", "Captured agent usage"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				taskID := f.withOpenTask()
				repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
				readErr := errors.New("state file unreadable")
				f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("work.txt", "done\n") })
				f.agent.outcomes[0].err = tc.agentErr
				f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
					// Inject state read failure after the agent exited and handed off completion,
					// before RecordExecution commits usage and process.
					require.NoError(t, state.SetMemoryDataReadError(f.paths, func(path string) error {
						if path == "repos/alpha/tasks/"+taskID+".yaml" {
							return readErr
						}
						return nil
					}))
					return aCapturedPiUsage()
				}

				_, stderr, err := f.execute("task", "run", taskID)
				require.NoError(t, state.SetMemoryDataReadError(f.paths, nil))
				require.ErrorIs(t, err, readErr)
				if tc.agentErr != nil {
					require.ErrorIs(t, err, tc.agentErr)
				}
				assert.Contains(t, stderr, tc.wantOutcome)
				assert.Contains(t, stderr, "    Inspect: orpheus task show workflow "+taskID+"\n")
				for _, forbidden := range tc.forbid {
					assert.NotContains(t, stderr, forbidden)
				}

				final, _ := f.loadFinalTask(taskID)
				require.Len(t, final.Runs, 1)
				assert.Equal(t, taskstate.RunStatusRunning, final.Runs[0].Status, "failed state reads must leave process running")
				assert.Nil(t, final.Runs[0].Execution.Usage, "failed state reads must leave usage unsaved")
				assert.Empty(t, final.Reviews, "bookkeeping failure must not proceed to capture or review")
			})
		}
	})

	t.Run("usage save failure after zero exit with completion keeps zero-exit outcome without usage confirmation", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("work.txt", "done\n") })
		usageSaveErr := errors.New("usage write failed")
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}
		f.rejectWorkWrite(taskID, usageSaveErr, func(w *work.Workflow) bool {
			p, ok := w.LastPhase().(*work.ImplementationPhase)
			return ok && p.Execution.Usage != nil
		})

		_, stderr, err := f.execute("task", "run", taskID)
		require.ErrorIs(t, err, usageSaveErr)
		assert.Contains(t, stderr, "  ✓ Agent finished successfully (")
		assert.NotContains(t, stderr, "Agent exited with error", "bookkeeping error must not imply nonzero exit")
		assert.NotContains(t, stderr, "Captured agent usage", "failed usage write must not claim saved usage")

		final, _ := f.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status, "process observation still commits after usage save failure")
		assert.NotNil(t, final.Runs[0].Completion)
		assert.Nil(t, final.Runs[0].Execution.Usage, "failed usage write must leave usage unsaved")
		assert.Empty(t, final.Reviews, "bookkeeping failure must not proceed to capture")
	})

	t.Run("process save failure after usage commit keeps completed zero-exit outcome and saved usage", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("work.txt", "done\n") })
		processSaveErr := errors.New("process exit write failed")
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}
		f.rejectWorkWrite(taskID, processSaveErr, func(w *work.Workflow) bool {
			p, ok := w.LastPhase().(*work.ImplementationPhase)
			if !ok {
				return false
			}
			_, exited := p.Execution.Process.(*work.ExitedProcess)
			return exited
		})

		_, stderr, err := f.execute("task", "run", taskID)
		require.ErrorIs(t, err, processSaveErr)
		assert.Contains(t, stderr, "  ✓ Agent finished successfully (")
		assert.NotContains(t, stderr, "completion state unknown", "committed usage state still proves completion was recorded")
		assert.NotContains(t, stderr, "Agent exited with error", "process save error must not imply nonzero exit")
		assert.Contains(t, stderr, "  ✓ Captured agent usage and costs\n")

		final, _ := f.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, aCapturedPiUsage().Usage, final.Runs[0].Execution.Usage, "usage remains persisted despite process save failure")
		assert.Equal(t, taskstate.RunStatusRunning, final.Runs[0].Status, "failed process save must leave process running")
		assert.NotNil(t, final.Runs[0].Completion, "completion remains preserved")
		assert.Empty(t, final.Reviews, "process save failure must not proceed to capture or review")
	})

	t.Run("outcome write failure does not interrupt capture or review", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("work.txt", "done\n") })
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}

		writeErr := errors.New("stderr outcome write failed")
		err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "Agent finished successfully", err: writeErr}, "task", "run", taskID)
		require.NoError(t, err, "outcome write failure must be logged without failing workflow")
		final, _ := f.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status)
		assert.NotNil(t, final.Runs[0].Completion)
		assert.Equal(t, aCapturedPiUsage().Usage, final.Runs[0].Execution.Usage)
		assert.IsType(t, &work.ReviewPhase{}, final.Work.ActiveWorkflow().LastPhase(), "workflow still captured output and entered Review")
	})
}

type progressTestLauncherFunc func(context.Context, agentexec.Command, agentexec.LaunchOptions) error

func (f progressTestLauncherFunc) Run(ctx context.Context, command agentexec.Command, opts agentexec.LaunchOptions) error {
	return f(ctx, command, opts)
}
