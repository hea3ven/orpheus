//go:build workflow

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
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskReviewAgentReviewStepLaunchesReviewerAndPassesWithoutFindings(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.reviewers(semanticAgentOutcome{})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	stdout, stderr := fixture.run("", "task", "run", taskID)

	is.Empty(stdout)
	is.Contains(stderr, "    ✓ Approved (")
	must.Len(fixture.agent.launches, 2)
	launch := fixture.agent.launches[1]
	is.Equal(checkout.dir, launch.dir)
	is.False(launch.hasStdin, "non-interactive reviewer must not attach stdin")
	for key, want := range map[string]string{
		"ORPHEUS_REPO_ID":        "alpha",
		"ORPHEUS_TASK_ID":        taskID,
		"ORPHEUS_WORKTREE":       checkout.dir,
		"ORPHEUS_BRANCH":         checkout.branch,
		"ORPHEUS_WORKFLOW":       "0",
		"ORPHEUS_PHASE":          "2",
		"ORPHEUS_STEP_INDEX":     "0",
		"ORPHEUS_AGENT_PURPOSE":  "review",
		"ORPHEUS_REVIEW_ATTEMPT": "1",
		"ORPHEUS_REVIEW_STEP":    "ai-review",
	} {
		is.Equal(want, launch.environment[key], "environment variable %s", key)
	}
	is.NotContains(launch.environment, "ORPHEUS_CONFLICT_FILES")
	is.NotContains(launch.environment, "ORPHEUS_BRANCH_SYNC_INDEX")
	is.Contains(launch.environment["ORPHEUS_AGENT_PROMPT"], "You are an agent dispatched by Orpheus.")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	must.Len(latest.Steps, 1)
	is.Equal("agent_review", latest.Steps[0].Kind)
	is.Equal("ai-review", latest.Steps[0].Name)
	must.NotNil(latest.Steps[0].Execution)
	is.Equal(taskstate.RunStatusSucceeded, latest.Steps[0].Execution.Status)
	is.Nil(latest.Steps[0].Execution.Launch, "review must not acquire an implicit resume")
	is.Equal("review-agent", latest.Steps[0].Execution.Command)
	must.NotNil(latest.Steps[0].Execution.FinishedAt)
	is.GreaterOrEqual(latest.Steps[0].Execution.DurationMillis, int64(0))
	is.Equal(4243, latest.Steps[0].Execution.ChildPID)
	is.Equal(taskstate.UsageCaptureUnknown, latest.Steps[0].Execution.UsageCapture.Status)
	is.Equal("not supplied by scenario", latest.Steps[0].Execution.UsageCapture.Reason)
	must.Len(latest.Steps[0].Execution.Args, 1)
	is.Contains(latest.Steps[0].Execution.Args[0], "Reviewing "+taskID+" An open task - ")
	is.Contains(latest.Steps[0].Execution.Args[0], "You are an agent dispatched by Orpheus.")
	is.Empty(latest.Findings)
	assertPRDelivered(t, state)
	pending := inspectTaskRunWorkflow(t, fixture, taskID)
	must.Nil(pending.Pending)
	is.NotContains(stderr, "Publication decision")
	for _, fact := range []string{"◆ PUBLICATION\n", "  Flow: ", "  Destination: ", "◆ EXTERNAL REVIEW\n"} {
		is.Contains(stderr, fact)
	}
	_, item := fixture.loadFinalTask(taskID)
	is.Equal(taskmodel.StatusInProgress, item.Status)
	is.Equal(fixturePRURL, item.OrpheusMetadata().PRURL)
	is.False(*pending.Publication.PRDraft, "unconfigured PRs are ready for review")
}

func TestIntegrationWorkflowTaskReviewAgentOperationalFailureCapturesOnlyStartedUsage(t *testing.T) {
	runtimeErr := errors.New("exit status 7")
	signaled := checkExit(-1)
	for _, tt := range []struct {
		name        string
		outcome     semanticAgentOutcome
		cause       error
		started     bool
		interrupted bool
	}{
		{name: "runtime failure after reporting", outcome: semanticAgentOutcome{err: runtimeErr, findings: []taskstate.ReviewFinding{aBlockingFinding()}}, cause: runtimeErr, started: true},
		{name: "signal after approval", outcome: semanticAgentOutcome{err: signaled, runCommands: func(opts cli.CommandOptions) error {
			return recordThreadFixture(opts, "Retain this note despite the signal.")
		}}, cause: signaled, started: true, interrupted: true},
		{name: "canceled", outcome: semanticAgentOutcome{err: context.Canceled}, cause: context.Canceled, started: true},
		{name: "start failure", outcome: semanticAgentOutcome{startFailure: &agentexec.StartError{Err: context.Canceled}}, cause: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			outcome := tt.outcome
			if tt.name == "canceled" {
				outcome.runCommands = func(cli.CommandOptions) error {
					cancel()
					return nil
				}
			}
			fixture.reviewers(outcome)
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "review"}}})
			captures := 0
			fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				captures++
				require.Len(t, fixture.agent.launches, 2)
				assert.True(t, fixture.agent.launches[1].returned, "usage capture must wait for reviewer cleanup")
				assert.NoError(t, opts.Context.Err(), "cancellation must not prevent accounting")
				require.NotNil(t, fixture.agent.launches[1].exit)
				assert.Equal(t, fixture.agent.launches[1].exit.At, opts.ObservedExitAt)
				return aCapturedPiUsage()
			}

			_, stderr, err := fixture.executeContext(ctx, "task", "run", taskID)

			require.ErrorIs(t, err, tt.cause)
			assert.Len(t, fixture.agent.launches, 2, "reviewer execution must run once without telemetry rerun")
			assert.ErrorContains(t, err, "run agent_review step \"review\"")
			assert.NotContains(t, stderr, "✓ Approved")
			assert.NotContains(t, stderr, "↩ Sent back")
			switch tt.name {
			case "runtime failure after reporting":
				failIdx := strings.Index(stderr, "    ✗ Reviewer exited with error (")
				threadsIdx := strings.Index(stderr, "    Threads: 1 opened\n")
				usageIdx := strings.Index(stderr, "    ✓ Captured agent usage and costs\n")
				require.NotEqual(t, -1, failIdx)
				require.NotEqual(t, -1, threadsIdx)
				require.NotEqual(t, -1, usageIdx)
				assert.Less(t, failIdx, threadsIdx)
				assert.Less(t, threadsIdx, usageIdx)
				assert.Equal(t, 1, strings.Count(stderr, "Reviewer exited with error"))
				assert.Equal(t, 1, strings.Count(stderr, "Captured agent usage"))
				assert.Contains(t, stderr, "      Retry with: orpheus task run "+taskID)
			case "signal after approval":
				failIdx := strings.Index(stderr, "    ✗ Reviewer terminated by signal (")
				threadsIdx := strings.Index(stderr, "    Threads: 1 opened\n")
				usageIdx := strings.Index(stderr, "    ✓ Captured agent usage and costs\n")
				require.NotEqual(t, -1, failIdx)
				require.NotEqual(t, -1, threadsIdx)
				require.NotEqual(t, -1, usageIdx)
				assert.Less(t, failIdx, threadsIdx)
				assert.Less(t, threadsIdx, usageIdx)
				assert.Equal(t, 1, strings.Count(stderr, "Reviewer terminated by signal"))
				assert.Equal(t, 1, strings.Count(stderr, "Captured agent usage"))
				assert.Contains(t, stderr, "      Retry with: orpheus task run "+taskID)
			case "canceled":
				cancelIdx := strings.Index(stderr, "    ! Reviewer canceled (")
				usageIdx := strings.Index(stderr, "    ✓ Captured agent usage and costs\n")
				require.NotEqual(t, -1, cancelIdx)
				require.NotEqual(t, -1, usageIdx)
				assert.Less(t, cancelIdx, usageIdx)
				assert.Equal(t, 1, strings.Count(stderr, "Reviewer canceled"))
				assert.Equal(t, 1, strings.Count(stderr, "Captured agent usage"))
				assert.Contains(t, stderr, "      Retry with: orpheus task run "+taskID)
			case "start failure":
				assert.Contains(t, stderr, "    ✗ Reviewer failed to start\n")
				assert.NotContains(t, stderr, "Reviewer failed to start (")
				assert.Equal(t, 1, strings.Count(stderr, "Reviewer failed to start"))
				assert.Contains(t, stderr, "      Retry with: orpheus task run "+taskID)
				assert.NotContains(t, stderr, "Captured agent usage")
			}
			loaded, task := fixture.loadFinalTask(taskID)
			require.Len(t, loaded.Runs, 1, "a failed reviewer cannot trigger repair")
			require.Len(t, loaded.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			if len(tt.outcome.findings) > 0 {
				assert.Contains(t, readThreadFixture(t, fixture, taskID).Comments[0].Body, aBlockingFinding().Title)
			} else {
				assert.Empty(t, loaded.Reviews[0].Findings)
			}
			assert.Equal(t, "agent_review", loaded.Reviews[0].Steps[0].Kind)
			execution := loaded.Reviews[0].Steps[0].Execution
			require.NotNil(t, execution)
			if tt.interrupted {
				assert.Equal(t, taskstate.RunStatusInterrupted, execution.Status)
				step := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1", "--step", "1")
				assert.Equal(t, "approve", step["verdict"].(map[string]any)["decision"])
				assert.Equal(t, "interrupted", step["result"].(map[string]any)["kind"])
				assert.Equal(t, "Retain this note despite the signal.", readThreadFixture(t, fixture, taskID).Comments[0].Body)
			} else {
				assert.Equal(t, taskstate.RunStatusFailed, execution.Status)
			}
			if tt.started {
				assert.Equal(t, 1, captures)
				assert.Equal(t, aCapturedPiUsage().Usage, execution.Usage)
			} else {
				assert.Zero(t, captures)
				assert.Nil(t, execution.Usage)
				assert.Equal(t, taskstate.UsageCaptureUnknown, execution.UsageCapture.Status)
			}
			assertTaskNotPublished(t, loaded, task)
		})
	}
}

func TestIntegrationWorkflowAgentReviewFailureDiagnosticsPreventUnverifiedApproval(t *testing.T) {
	t.Run("unresolved process exit omits duration and usage", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.configureAgentProfiles(
			agent.AgentDefaults{Implementer: "impl", Reviewer: "reviewer"},
			map[string]agent.Profile{"impl": {Command: "impl"}, "reviewer": {Command: "reviewer"}},
		)
		f.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
		f.options.Dependencies.AgentLauncher = unresolvedExitLauncher{pid: 5555}
		f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			return aCapturedPiUsage()
		}

		_, stderr, err := f.runError("", "task", "run", id)

		require.ErrorContains(t, err, "reviewer exit is unresolved")
		assert.Contains(t, stderr, "    ! Reviewer process outcome unknown\n")
		assert.NotContains(t, stderr, "Reviewer process outcome unknown (")
		assert.Equal(t, 1, strings.Count(stderr, "Reviewer process outcome unknown"))
		assert.Contains(t, stderr, "      Next: inspect `orpheus task show review "+id+"` before retrying `orpheus task run "+id+"`")
		assert.NotContains(t, stderr, "✓ Approved")
		assert.NotContains(t, stderr, "Captured agent usage")
		loaded, item := f.loadFinalTask(id)
		require.Len(t, loaded.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusRunning, loaded.Reviews[0].Status, "unresolved exit must leave the review running for execution recovery")
		require.Len(t, loaded.Reviews[0].Steps, 1)
		require.NotNil(t, loaded.Reviews[0].Steps[0].Execution)
		assert.Equal(t, taskstate.RunStatusRunning, loaded.Reviews[0].Steps[0].Execution.Status)
		assert.Equal(t, 5555, loaded.Reviews[0].Steps[0].Execution.ChildPID)
		assert.Nil(t, loaded.Reviews[0].Steps[0].Execution.Usage)
		assertTaskNotPublished(t, loaded, item)
	})

	t.Run("unresolved process exit with checkout mutation records checkout recovery", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout := f.withCapturedImplementation()
		f.configureAgentProfiles(
			agent.AgentDefaults{Implementer: "impl", Reviewer: "reviewer"},
			map[string]agent.Profile{"impl": {Command: "impl"}, "reviewer": {Command: "reviewer"}},
		)
		f.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
		f.options.Dependencies.AgentLauncher = unresolvedExitLauncher{
			pid: 5556,
			onRun: func() {
				checkout.write("unresolved.txt", "mutated before unresolved exit\n")
			},
		}

		_, stderr, err := f.runError("q\n", "task", "run", id)

		require.ErrorContains(t, err, "reviewer exit is unresolved")
		require.ErrorContains(t, err, "changes preserved")
		assert.Contains(t, stderr, "    ! Reviewer process outcome unknown\n")
		assert.NotContains(t, stderr, "Reviewer process outcome unknown (")
		assert.Equal(t, 1, strings.Count(stderr, "Reviewer process outcome unknown"))
		assert.Contains(t, stderr, "  ! Review checkout violation:")
		assert.Contains(t, stderr, "[r] Roll back")
		assert.NotContains(t, stderr, "✓ Approved")
		loaded, item := f.loadFinalTask(id)
		require.Len(t, loaded.Reviews, 1)
		phase := loaded.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.Len(t, phase.Steps, 1)
		step := phase.Steps[0].(*work.AgentReviewStep)
		assert.IsType(t, &work.RunningProcess{}, step.Execution.Process)
		assert.Nil(t, step.CheckoutVerifiedAt)
		assert.Len(t, step.ReadOnlyFailures, 1)
		require.NotNil(t, phase.CheckoutRecovery)
		assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
		assert.Equal(t, "mutated before unresolved exit\n", checkout.files["unresolved.txt"])
		assertTaskNotPublished(t, loaded, item)
	})

	t.Run("PID checkpoint save failure with killed child reports checkpoint error not signal", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.configureAgentProfiles(
			agent.AgentDefaults{Implementer: "impl", Reviewer: "reviewer"},
			map[string]agent.Profile{"impl": {Command: "impl"}, "reviewer": {Command: "reviewer"}},
		)
		f.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
		checkpointErr := errors.New("pid checkpoint store unavailable")
		f.rejectWorkWrite(id, checkpointErr, func(w *work.Workflow) bool {
			p, ok := w.LastPhase().(*work.ReviewPhase)
			if !ok || len(p.Steps) == 0 {
				return false
			}
			step, ok := p.Steps[len(p.Steps)-1].(*work.AgentReviewStep)
			if !ok {
				return false
			}
			_, stillRunning := step.Execution.Process.(*work.RunningProcess)
			return stillRunning && step.Execution.ChildPID > 0
		})
		f.options.Dependencies.AgentLauncher = killOnStartErrorLauncher{pid: 6666}

		_, stderr, err := f.runError("", "task", "run", id)

		require.ErrorIs(t, err, checkpointErr)
		assert.Contains(t, stderr, "    ! Reviewer process checkpoint not saved; outcome unknown (")
		assert.Equal(t, 1, strings.Count(stderr, "Reviewer process checkpoint not saved; outcome unknown"))
		assert.Contains(t, stderr, "      Next: confirm the reviewer has stopped, then inspect `orpheus task show review "+id+"` before retrying `orpheus task run "+id+"`")
		assert.NotContains(t, stderr, "Reviewer terminated by signal")
		assert.NotContains(t, stderr, "✓ Approved")
		loaded, item := f.loadFinalTask(id)
		require.Len(t, loaded.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
		phase := loaded.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.Len(t, phase.Steps, 1)
		step := phase.Steps[0].(*work.AgentReviewStep)
		assert.IsType(t, &work.InterruptedProcess{}, step.Execution.Process)
		assert.Nil(t, step.CheckoutVerifiedAt)
		assert.Nil(t, step.Verdict)
		assertTaskNotPublished(t, loaded, item)
	})

	t.Run("post-execution cancellation after submitted verdict reports canceled not missing verdict", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, _ := f.withCapturedImplementation()
			f.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
			reviewerRan := false
			f.reviewers(semanticAgentOutcome{
				verdict: "approve",
				runCommands: func(cli.CommandOptions) error {
					time.Sleep(5 * time.Second)
					reviewerRan = true
					return nil
				},
			})

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			canceledAfterCheck := false
			f.options.Dependencies.ReviewCandidateGit = afterStatusCheckGit{
				ReviewCandidateGit: f.options.Dependencies.ReviewCandidateGit,
				afterCleanCheck: func() {
					if reviewerRan && !canceledAfterCheck {
						canceledAfterCheck = true
						time.Sleep(11 * time.Second)
						cancel()
					}
				},
			}

			var stdout, stderr bytes.Buffer
			command := cli.NewRootCommandWithOptions(f.options)
			command.SetIn(strings.NewReader(""))
			command.SetOut(&stdout)
			command.SetErr(&stderr)
			command.SetArgs([]string{"task", "run", id})
			err := command.ExecuteContext(ctx)

			require.ErrorIs(t, err, context.Canceled)
			assert.Contains(t, stderr.String(), "    ! Reviewer canceled (5s)\n")
			assert.NotContains(t, stderr.String(), "(16s)", "execution duration must exclude subsequent checkout verification")
			assert.Equal(t, 1, strings.Count(stderr.String(), "Reviewer canceled"))
			assert.Contains(t, stderr.String(), "      Retry with: orpheus task run "+id)
			assert.NotContains(t, stderr.String(), "submitted no usable verdict")
			assert.NotContains(t, stderr.String(), "✓ Approved")
			loaded, item := f.loadFinalTask(id)
			require.Len(t, loaded.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			require.NotNil(t, loaded.Reviews[0].Steps[0].Verdict)
			assert.Equal(t, work.VerdictApprove, loaded.Reviews[0].Steps[0].Verdict.Decision)
			assertTaskNotPublished(t, loaded, item)
		})
	})

	t.Run("state read failure after observed exit with submitted approval reports unsaved result", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, _ := f.withCapturedImplementation()
			f.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
			f.reviewers(semanticAgentOutcome{
				verdict: "approve",
				runCommands: func(cli.CommandOptions) error {
					time.Sleep(4 * time.Second)
					return nil
				},
			})
			readErr := errors.New("review state unreadable after exit")
			f.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				time.Sleep(9 * time.Second)
				require.NoError(t, state.SetMemoryDataReadError(f.paths, func(path string) error {
					if path == "repos/alpha/tasks/"+id+".yaml" {
						return readErr
					}
					return nil
				}))
				return aCapturedPiUsage()
			}
			t.Cleanup(func() { require.NoError(t, state.SetMemoryDataReadError(f.paths, nil)) })

			_, stderr, err := f.runError("", "task", "run", id)
			require.NoError(t, state.SetMemoryDataReadError(f.paths, nil))

			require.ErrorIs(t, err, readErr)
			assert.Contains(t, stderr, "    ! Reviewer result not saved; outcome unknown (4s)\n")
			assert.NotContains(t, stderr, "(13s)", "execution duration must exclude post-exit usage capture")
			assert.Equal(t, 1, strings.Count(stderr, "Reviewer result not saved; outcome unknown"))
			assert.Contains(t, stderr, "      Next: confirm the reviewer has stopped, then inspect `orpheus task show review "+id+"` before retrying `orpheus task run "+id+"`")
			assert.NotContains(t, stderr, "submitted no usable verdict")
			assert.NotContains(t, stderr, "✓ Approved")
			assert.NotContains(t, stderr, "Captured agent usage")
			loaded, item := f.loadFinalTask(id)
			require.Len(t, loaded.Reviews, 1)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			require.NotNil(t, loaded.Reviews[0].Steps[0].Execution)
			assert.Equal(t, taskstate.RunStatusRunning, loaded.Reviews[0].Steps[0].Execution.Status)
			assert.Nil(t, loaded.Reviews[0].Steps[0].Execution.Usage)
			require.NotNil(t, loaded.Reviews[0].Steps[0].Verdict)
			assert.Equal(t, work.VerdictApprove, loaded.Reviews[0].Steps[0].Verdict.Decision)
			assertTaskNotPublished(t, loaded, item)
		})
	})
}

type unresolvedExitLauncher struct {
	pid   int
	onRun func()
}

func (l unresolvedExitLauncher) Run(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
	if opts.OnStart != nil {
		if err := opts.OnStart(l.pid); err != nil {
			return err
		}
	}
	if l.onRun != nil {
		l.onRun()
	}
	return nil
}

type killOnStartErrorLauncher struct{ pid int }

func (l killOnStartErrorLauncher) Run(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
	if opts.OnStart != nil {
		if err := opts.OnStart(l.pid); err != nil {
			if opts.OnExit != nil {
				opts.OnExit(agentexec.ProcessExit{PID: l.pid, Code: -1, At: time.Now().UTC()})
			}
			return err
		}
	}
	return nil
}
