//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowImplementationRollingOutputRetainsClosingTailAndPassesThroughWhenRedirected(t *testing.T) {
	t.Run("terminal combines streams and retains last eight lines including flushed partial line", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"work.txt": "before\n"})
		f.configureImplementer("builder", agent.Profile{Command: "builder"})
		f.forceInteractiveReviewOutput(80)
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}
		var stdoutLines strings.Builder
		for i := 1; i <= 10; i++ {
			fmt.Fprintf(&stdoutLines, "impl stdout %02d\n", i)
		}
		stdoutLines.WriteString("impl partial 11")
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			runCommands: func(options cli.CommandOptions) error {
				checkout, err := repo.checkout(options.AgentWorkingDirectory)
				require.NoError(t, err)
				checkout.write("work.txt", "after\n")
				return recordAgentCompletion(options, aCompletion())
			},
			stdout: stdoutLines.String(),
			stderr: "impl stderr 12",
		})
		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(80)

		err := f.runWithWriters("", &stdout, stderr, "task", "run", taskID)
		require.NoError(t, err)

		assert.NotContains(t, stdout.String(), "impl stdout")
		assert.NotContains(t, stdout.String(), "impl partial")
		assert.NotContains(t, stdout.String(), "impl stderr")
		assert.Contains(t, stderr.Raw(), "\x1b[31mimpl stderr 12\x1b[0m")

		visible := stderr.Visible()
		assert.NotContains(t, visible, "impl stdout 04", "closing tail must retain at most eight lines")
		for _, want := range []string{"impl stdout 05", "impl stdout 10", "impl partial 11", "impl stderr 12"} {
			assert.Contains(t, visible, want)
		}
		assert.Equal(t, 1, strings.Count(visible, "impl stderr 12"), "rolling display must finish strictly once")

		tailEndIdx := strings.Index(visible, "impl stderr 12")
		resultIdx := strings.Index(visible, "  ✓ Agent finished successfully (")
		usageIdx := strings.Index(visible, "  ✓ Captured agent usage and costs")
		commitIdx := strings.Index(visible, "  ✓ Committed R1 for review (")
		require.NotEqual(t, -1, tailEndIdx)
		require.NotEqual(t, -1, resultIdx)
		require.NotEqual(t, -1, usageIdx)
		require.NotEqual(t, -1, commitIdx)
		assert.Less(t, tailEndIdx, resultIdx, "retained closing output must appear above execution result")
		assert.Less(t, resultIdx, usageIdx)
		assert.Less(t, usageIdx, commitIdx)

		final, _ := f.loadFinalTask(taskID)
		require.Len(t, final.Runs, 1)
		assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status)
		assert.Equal(t, 4242, final.Runs[0].Execution.ChildPID)
		assert.Equal(t, aCapturedPiUsage().Usage, final.Runs[0].Execution.Usage)
	})

	t.Run("terminal retains all lines when fewer than eight", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"work.txt": "before\n"})
		f.configureImplementer("builder", agent.Profile{Command: "builder"})
		f.forceInteractiveReviewOutput(80)
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			runCommands: func(options cli.CommandOptions) error {
				checkout, err := repo.checkout(options.AgentWorkingDirectory)
				require.NoError(t, err)
				checkout.write("work.txt", "after\n")
				return recordAgentCompletion(options, aCompletion())
			},
			stdout: "short line 1\nshort line 2\n",
			stderr: "short stderr 3",
		})
		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(80)

		require.NoError(t, f.runWithWriters("", &stdout, stderr, "task", "run", taskID))
		assert.NotContains(t, stdout.String(), "short line")
		visible := stderr.Visible()
		for _, want := range []string{"short line 1", "short line 2", "short stderr 3"} {
			assert.Contains(t, visible, want)
		}
		assert.Less(t, strings.Index(visible, "short stderr 3"), strings.Index(visible, "  ✓ Agent finished successfully ("))
	})

	for _, tc := range []struct {
		name      string
		stdoutTTY bool
		stderrTTY bool
	}{
		{name: "stdout redirected", stdoutTTY: false, stderrTTY: true},
		{name: "stderr redirected", stdoutTTY: true, stderrTTY: false},
		{name: "both redirected", stdoutTTY: false, stderrTTY: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"work.txt": "before\n"})
			f.configureImplementer("builder", agent.Profile{Command: "builder"})
			var stdout, stderr bytes.Buffer
			f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
			f.options.Dependencies.Terminal.OutputIsTerminal = func(w io.Writer) bool {
				return (tc.stdoutTTY && w == &stdout) || (tc.stderrTTY && w == &stderr)
			}
			f.options.Dependencies.Terminal.OutputWidth = func(io.Writer) (int, bool) { return 80, true }
			f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
				runCommands: func(options cli.CommandOptions) error {
					checkout, err := repo.checkout(options.AgentWorkingDirectory)
					require.NoError(t, err)
					checkout.write("work.txt", "after\n")
					return recordAgentCompletion(options, aCompletion())
				},
				stdout: "raw stdout line\n",
				stderr: "raw stderr line\n",
			})

			require.NoError(t, f.runWithWriters("", &stdout, &stderr, "task", "run", taskID))
			assert.Contains(t, stdout.String(), "raw stdout line\n")
			assert.NotContains(t, stdout.String(), "raw stderr line")
			assert.NotContains(t, stdout.String(), "\x1b[")
			assert.Contains(t, stderr.String(), "raw stderr line\n")
			assert.NotContains(t, stderr.String(), "raw stdout line")
			assert.NotContains(t, stderr.String(), "\x1b[1A")
			assert.NotContains(t, stderr.String(), "\x1b[2K")
			assert.NotContains(t, stderr.String(), "\x1b[31mraw stderr line")
		})
	}

	t.Run("interactive implementer preserves stdin and direct terminal streams", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.configureImplementer("builder", agent.Profile{Command: "builder"})
		f.mustExecute("task", "start", "--interactive", taskID)
		f.forceInteractiveReviewOutput(80)
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
			exitWithoutCompletion: true,
			readStdin:             true,
			stdout:                "interactive prompt output\n",
			stderr:                "interactive diagnostic\n",
		})
		var stdout bytes.Buffer
		stderr := newCLIVisualTerminal(80)

		require.NoError(t, f.runWithWriters("operator guidance\n", &stdout, stderr, "task", "run", taskID))
		launch := f.onlyAgentLaunch()
		assert.True(t, launch.hasStdin, "interactive implementer must receive operator stdin")
		assert.Equal(t, "operator guidance\n", launch.stdin)
		assert.Contains(t, stdout.String(), "interactive prompt output\n")
		assert.Contains(t, stderr.Raw(), "interactive diagnostic\n")
		assert.NotContains(t, stderr.Raw(), "\x1b[1A")
		assert.NotContains(t, stderr.Raw(), "\x1b[2K")
		visible := stderr.Visible()
		assert.Contains(t, visible, "  ✗ Agent exited successfully without completion (")
		assert.Equal(t, 1, strings.Count(visible, "Agent exited successfully without completion"))
	})
}

func TestIntegrationWorkflowImplementationRollingOutputExpandsOnBlockedFailureAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		complete    bool
		agentErr    error
		cancelCtx   bool
		wantOutcome string
		wantLabel   string
	}{
		{
			name:        "zero exit without completion",
			wantOutcome: "  ✗ Agent exited successfully without completion (",
			wantLabel:   "Agent exited successfully without completion",
		},
		{
			name:        "nonzero exit without completion",
			agentErr:    errors.New("agent failed"),
			wantOutcome: "  ✗ Agent exited with error without completion (",
			wantLabel:   "Agent exited with error without completion",
		},
		{
			name:        "nonzero exit after completion",
			complete:    true,
			agentErr:    errors.New("agent crashed after done"),
			wantOutcome: "  ✗ Agent exited with error after submitting completion (",
			wantLabel:   "Agent exited with error after submitting completion",
		},
		{
			name:        "cancellation",
			cancelCtx:   true,
			agentErr:    context.Canceled,
			wantOutcome: "  ✗ Agent exited with error without completion (",
			wantLabel:   "Agent exited with error without completion",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"work.txt": "before\n"})
			f.configureImplementer("builder", agent.Profile{Command: "builder"})
			f.forceInteractiveReviewOutput(160)
			f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				return aCapturedPiUsage()
			}

			var builder strings.Builder
			for i := 1; i <= 35; i++ {
				fmt.Fprintf(&builder, "impl line %02d\n", i)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			outcome := semanticAgentOutcome{
				stdout:                builder.String(),
				stderr:                "impl partial 36",
				err:                   tc.agentErr,
				exitWithoutCompletion: !tc.complete && tc.agentErr == nil,
			}
			if tc.complete || tc.cancelCtx {
				outcome.runCommands = func(options cli.CommandOptions) error {
					if tc.complete {
						checkout, err := repo.checkout(options.AgentWorkingDirectory)
						require.NoError(t, err)
						checkout.write("work.txt", "after\n")
						if err := recordAgentCompletion(options, aCompletion()); err != nil {
							return err
						}
					}
					if tc.cancelCtx {
						cancel()
					}
					return nil
				}
			}
			f.agent.outcomes = append(f.agent.outcomes, outcome)

			var stdout bytes.Buffer
			stderr := newCLIVisualTerminal(160)
			command := cli.NewRootCommandWithOptions(f.options)
			command.SetContext(ctx)
			command.SetIn(strings.NewReader(""))
			command.SetOut(&stdout)
			command.SetErr(stderr)
			command.SetArgs([]string{"task", "run", taskID})
			err := command.Execute()

			if tc.agentErr != nil {
				require.ErrorIs(t, err, tc.agentErr)
			} else {
				require.NoError(t, err)
			}
			assert.NotContains(t, stdout.String(), "impl line")
			assert.NotContains(t, stdout.String(), "impl partial")

			visible := stderr.Visible()
			assert.NotContains(t, visible, "impl line 06", "expanded tail must retain at most 30 lines")
			assert.Contains(t, visible, "impl line 07")
			assert.Contains(t, visible, "impl line 35")
			assert.Contains(t, visible, "impl partial 36")

			tailEndIdx := strings.Index(visible, "impl partial 36")
			outcomeIdx := strings.Index(visible, tc.wantOutcome)
			usageIdx := strings.Index(visible, "  ✓ Captured agent usage and costs")
			require.NotEqual(t, -1, tailEndIdx)
			require.NotEqual(t, -1, outcomeIdx)
			require.NotEqual(t, -1, usageIdx)
			assert.Less(t, tailEndIdx, outcomeIdx, "expanded tail must finish before execution receipt")
			assert.Less(t, outcomeIdx, usageIdx)
			assert.Equal(t, 1, strings.Count(visible, tc.wantLabel))
			assert.Equal(t, 1, strings.Count(visible, "Captured agent usage"))

			final, item := f.loadFinalTask(taskID)
			require.Len(t, final.Runs, 1)
			assert.Equal(t, aCapturedPiUsage().Usage, final.Runs[0].Execution.Usage)
			assert.Empty(t, final.Reviews)
			assertTaskNotPublished(t, final, item)
		})
	}
}

func TestIntegrationWorkflowImplementationRollingOutputDefersDiagnosticsAndAmbiguousUsageUntilTeardown(t *testing.T) {
	for _, tc := range []struct {
		name        string
		agentErr    error
		cancelCtx   bool
		wantOutcome string
	}{
		{
			name:        "success with ambiguous usage",
			wantOutcome: "  ✓ Agent finished successfully (",
		},
		{
			name:        "failure with ambiguous usage",
			agentErr:    errors.New("agent failed"),
			wantOutcome: "  ✗ Agent exited with error without completion (",
		},
		{
			name:        "cancellation with ambiguous usage",
			cancelCtx:   true,
			agentErr:    context.Canceled,
			wantOutcome: "  ✗ Agent exited with error without completion (",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"work.txt": "before\n"})
			f.configureImplementer("agy-default", agent.Profile{Harness: "antigravity", Model: "gemini-2.5-pro"})
			f.captureAntigravityAmbiguousSessions("agy-impl-a", "agy-impl-b")
			baseCapture := f.options.Dependencies.CaptureUsage
			const deferredMarker = "deferred-terminal-diagnostic-marker"
			f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				if opts.Logger != nil {
					opts.Logger.Warn(deferredMarker)
				}
				return baseCapture(opts)
			}
			f.forceInteractiveReviewOutput(160)

			var builder strings.Builder
			for i := 1; i <= 12; i++ {
				fmt.Fprintf(&builder, "diag impl line %02d\n", i)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			outcome := semanticAgentOutcome{
				stdout: builder.String(),
				stderr: "diag impl partial 13",
				err:    tc.agentErr,
			}
			if tc.agentErr == nil || tc.cancelCtx {
				outcome.runCommands = func(options cli.CommandOptions) error {
					if tc.cancelCtx {
						cancel()
						return nil
					}
					checkout, err := repo.checkout(options.AgentWorkingDirectory)
					require.NoError(t, err)
					checkout.write("work.txt", "after\n")
					return recordAgentCompletion(options, aCompletion())
				}
			}
			f.agent.outcomes = append(f.agent.outcomes, outcome)

			var stdout bytes.Buffer
			stderr := newCLIVisualTerminal(160)
			command := cli.NewRootCommandWithOptions(f.options)
			command.SetContext(ctx)
			command.SetIn(strings.NewReader(""))
			command.SetOut(&stdout)
			command.SetErr(stderr)
			command.SetArgs([]string{"--verbose", "task", "run", taskID})
			err := command.Execute()
			if tc.agentErr != nil {
				require.ErrorIs(t, err, tc.agentErr)
			} else {
				require.NoError(t, err)
			}

			raw := stderr.Raw()
			// Active redraws must stay free of diagnostics and receipts.
			firstRedraw := strings.Index(raw, "diag impl line 01")
			finalTailMarker := strings.LastIndex(raw, "diag impl partial 13")
			require.NotEqual(t, -1, firstRedraw)
			require.NotEqual(t, -1, finalTailMarker)
			activeRegion := raw[firstRedraw:finalTailMarker]
			assert.NotContains(t, activeRegion, deferredMarker, "terminal diagnostics must be deferred during active redraws")
			assert.NotContains(t, activeRegion, "session attribution is ambiguous", "ambiguous usage warning must wait for tail teardown")
			assert.NotContains(t, activeRegion, "Agent finished successfully")
			assert.NotContains(t, activeRegion, "Agent exited with error")

			visible := stderr.Visible()
			tailEndIdx := strings.Index(visible, "diag impl partial 13")
			diagIdx := strings.Index(visible, deferredMarker)
			ambigIdx := strings.Index(visible, "Warning: antigravity session attribution is ambiguous")
			outcomeIdx := strings.Index(visible, tc.wantOutcome)
			require.NotEqual(t, -1, tailEndIdx)
			require.NotEqual(t, -1, diagIdx)
			require.NotEqual(t, -1, ambigIdx)
			require.NotEqual(t, -1, outcomeIdx)
			assert.Less(t, tailEndIdx, diagIdx, "deferred diagnostics must be released after finalized tail")
			assert.Less(t, diagIdx, outcomeIdx, "deferred diagnostics must appear before permanent receipts")
			assert.Less(t, ambigIdx, outcomeIdx, "ambiguous usage warning must appear before permanent receipts")
			assert.Equal(t, 1, strings.Count(visible, "Warning: antigravity session attribution is ambiguous"), "ambiguous usage warning must be emitted once")
		})
	}
}

func TestIntegrationWorkflowImplementationRollingOutputPreservesTailAcrossCaptureFailureFollowUpAndReview(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"work.txt": "before\n"})
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "builder", Reviewer: "reviewer"}, map[string]agent.Profile{
		"builder":  {Command: "builder"},
		"reviewer": {Command: "reviewer"},
	})
	f.forceInteractiveReviewOutput(80)

	var attempt1Out strings.Builder
	for i := 1; i <= 15; i++ {
		fmt.Fprintf(&attempt1Out, "attempt1 line %02d\n", i)
	}
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{
		runCommands: func(options cli.CommandOptions) error {
			checkout, err := repo.checkout(options.AgentWorkingDirectory)
			require.NoError(t, err)
			checkout.write("work.txt", "v1\n")
			return recordAgentCompletion(options, aCompletion())
		},
		stdout: attempt1Out.String(),
	})

	// Inject a Git capture error after Attempt 1 exits 0 with saved completion.
	captureErr := errors.New("lost Git commit result")
	repo.afterNextCommit = func(checkout *memoryWorktree) error {
		checkout.nextIdentityError = errors.New("could not observe checkout after commit")
		return captureErr
	}

	var stdout1 bytes.Buffer
	stderr1 := newCLIVisualTerminal(80)
	err := f.runWithWriters("", &stdout1, stderr1, "task", "run", taskID)
	require.ErrorIs(t, err, captureErr)
	visible1 := stderr1.Visible()
	assert.NotContains(t, visible1, "attempt1 line 07", "later Git capture error must not expand completed agent output beyond eight lines")
	assert.Contains(t, visible1, "attempt1 line 08")
	assert.Contains(t, visible1, "attempt1 line 15")
	assert.Less(t, strings.Index(visible1, "attempt1 line 15"), strings.Index(visible1, "  ✓ Agent finished successfully ("))
	assert.Less(t, strings.Index(visible1, "  ✓ Agent finished successfully ("), strings.Index(visible1, "  ✗ Could not retain output for review"))

	// Now recover capture and run Review (passing check -> send-back reviewer -> follow-up -> passing check -> approving reviewer -> manual).
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	repo.afterNextCommit = nil
	script := f.withReviewCommands()
	checkCmd := script.check(
		"unit",
		checkResult{stdout: "check pass 1 output\n"},
		checkResult{stdout: "check pass 2 output\n"},
	)
	f.configureReviewPipeline("standard", []review.Step{
		{Kind: review.KindCheck, Name: "unit", Command: checkCmd},
		{Kind: review.KindAgentReview, Name: "ai-review"},
		{Kind: review.KindManual, Name: "local-review"},
	})
	f.budget(2)

	var review1Out, followupOut, review2Out strings.Builder
	for i := 1; i <= 32; i++ {
		fmt.Fprintf(&review1Out, "review1 line %02d\n", i)
	}
	for i := 1; i <= 14; i++ {
		fmt.Fprintf(&followupOut, "followup line %02d\n", i)
	}
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&review2Out, "review2 line %02d\n", i)
	}
	f.agent.outcomes = append(f.agent.outcomes,
		semanticAgentOutcome{review: true, stdout: review1Out.String(), verdict: "send-back"},
		semanticAgentOutcome{
			runCommands: func(options cli.CommandOptions) error {
				checkout, err := repo.checkout(options.AgentWorkingDirectory)
				require.NoError(t, err)
				checkout.write("work.txt", "v2\n")
				return recordAgentCompletion(options, aRepairCompletion())
			},
			stdout: followupOut.String(),
		},
		semanticAgentOutcome{review: true, stdout: review2Out.String(), verdict: "approve"},
	)

	manualPrompted := false
	f.options.Dependencies.Terminal.AssessReview = func(input io.Reader, prompt review.ManualStepPrompt) (review.ManualResult, error) {
		manualPrompted = true
		return scriptedAssessment(input, prompt)
	}

	var stdout2 bytes.Buffer
	stderr2 := newCLIVisualTerminal(80)
	err = f.runWithWriters("p\n", &stdout2, stderr2, "task", "run", taskID)
	require.NoError(t, err)
	assert.True(t, manualPrompted, "manual review must still run through its interactive assessment hook")

	visible2 := stderr2.Visible()
	assert.NotContains(t, visible2, "check pass 1 output", "passing checks must still clear")
	assert.NotContains(t, visible2, "check pass 2 output", "passing checks must still clear")
	assert.NotContains(t, visible2, "review2 line", "approving agent reviews must still clear")
	assert.Contains(t, visible2, "review1 line 03", "send-back review must still expand to 30 lines")
	assert.Contains(t, visible2, "review1 line 32")
	assert.NotContains(t, visible2, "review1 line 02")
	assert.NotContains(t, visible2, "followup line 06", "successful follow-up must retain at most eight lines")
	assert.Contains(t, visible2, "followup line 07")
	assert.Contains(t, visible2, "followup line 14")
	assert.Less(t, strings.Index(visible2, "followup line 14"), strings.Index(visible2, "  ✓ Agent finished successfully ("))
}

func recordAgentCompletion(options cli.CommandOptions, completion implementation.CompleteOptions) error {
	args := []string{
		"agent", "done",
		"--commit-subject", completion.CommitSubject,
		"--commit-body", completion.CommitBody,
		"--technical-explanation", completion.TechnicalExplanation,
	}
	if completion.PRDescription != "" {
		args = append(args, "--pr-description", completion.PRDescription)
	}
	_, _, err := executeRootCommand(cli.NewRootCommandWithOptions(options), args...)
	return err
}
