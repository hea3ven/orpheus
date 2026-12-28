//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskReviewApprovalRecordsPassedAttemptAndPublishes(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()

	_, firstStderr := fixture.run("q\n", "task", "run", taskID)
	is.Contains(firstStderr, "    ⏸ Review paused\n      Resume with: orpheus task run "+taskID+"\n")
	is.Equal(1, strings.Count(firstStderr, "Review paused"))
	is.NotContains(firstStderr, "✓ Approved")
	is.NotContains(firstStderr, "Threads:")
	is.NotContains(firstStderr, "Submitted manual review")
	fixture.pipelines("default", map[string][]map[string]any{"default": {{"kind": "check", "name": "unrelated", "command": "must-not-run"}}})

	stdout, stderr := fixture.run("x\na\n", "task", "run", taskID)

	is.Contains(stderr, "  Full task: base → R1 (")
	is.Contains(stderr, "    ✓ Approved\n")
	is.NotContains(stderr, "✓ Approved (")
	is.NotContains(stderr, "Threads:")
	is.NotContains(stderr, "Submitted manual review")
	is.NotContains(stderr, "passed review")
	is.NotContains(stderr, "Next:")
	is.NotContains(stderr, "LOCAL COMMIT BODY")
	is.NotContains(stderr, "GIT STATUS")
	is.Empty(stdout)
	is.Contains(stderr, "  ◇ 1/1 · local-review · manual\n")

	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.Equal("default", latest.Pipeline)
	must.Len(latest.Steps, 1)
	is.Equal("local-review", latest.Steps[0].Name)
	is.Empty(latest.Findings)
	assertPRDelivered(t, state)
	_, task := fixture.loadFinalTask(taskID)
	is.Equal(taskmodel.StatusInProgress, task.Status)
	is.Equal(fixturePRURL, task.OrpheusMetadata().PRURL)
}

func TestIntegrationWorkflowTaskReviewResumesManualWaitingAttempt(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	head := checkout.head[:7]
	check := fixture.withReviewCommands().check("lint", checkResult{stdout: "lint ran\n"})
	fixture.reviewers(semanticAgentOutcome{runCommands: func(opts cli.CommandOptions) error {
		return recordThreadFixture(opts, "Document the architecture boundary.")
	}}, semanticAgentOutcome{})
	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "recorder", Reviewer: "reviewer"}, map[string]agent.Profile{
		"recorder":          {Command: "unused-implementer"},
		"reviewer":          {Command: "unused-reviewer"},
		"security-reviewer": {Command: "unused-security-reviewer"},
	})
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		return aCapturedPiUsage()
	}
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {
			{"kind": "check", "name": "lint", "command": check},
			{"kind": "agent_review", "name": "architecture"},
			{"kind": "agent_review", "name": "security", "agent": "security-reviewer"},
			{"kind": "manual", "name": "inspect"},
		},
	})
	firstStdout, firstStderr := fixture.run("q\n", "task", "run", taskID)
	is.Equal("lint ran\n", firstStdout, "non-terminal check stdout stays separate from stderr progress")
	is.Equal(1, strings.Count(firstStderr, taskID+"  An open task"), "admitted task banner appears once")
	is.Equal([]string{
		"◆ IMPLEMENTATION · resumed",
		"◆ REVIEW",
	}, extractPhaseHeadings(firstStderr), "changing reviewer profiles within one review must not repeat the Review phase heading")
	is.Contains(firstStderr, "◆ REVIEW\n  Pipeline: standard\n  Full task: base → R1 ("+head+")\n\n  ◇ 1/4 · lint · check\n")
	must.Equal([]string{
		"  ◇ 1/4 · lint · check",
		"  ◇ 2/4 · architecture · agent review · reviewer",
		"  ◇ 3/4 · security · agent review · security-reviewer",
		"  ◇ 4/4 · inspect · manual",
	}, extractStepHeadings(firstStderr))
	steps := strings.Split(firstStderr, "\n  ◇ ")
	must.Len(steps, 5)
	is.Regexp(`    ✓ Approved \(.+\)\n    Threads: 1 opened\n    ✓ Captured agent usage and costs\n`, steps[2])
	is.Regexp(`    ✓ Approved \(.+\)\n    ✓ Captured agent usage and costs\n`, steps[3])
	is.NotContains(steps[3], "Threads:")
	is.Contains(steps[4], "    ⏸ Review paused\n      Resume with: orpheus task run "+taskID+"\n")
	is.NotContains(steps[4], "✓ Approved")
	is.NotContains(steps[4], "Threads:")
	is.NotContains(steps[4], "Submitted manual review")
	paused := loadLatestReview(t, fixture, taskID)
	must.Equal(taskstate.ReviewStatusWaitingForManual, paused.Status)

	stdout, stderr := fixture.run("a\n", "task", "run", taskID)

	is.Empty(stdout)
	is.Equal([]string{
		"◆ REVIEW · resumed",
		"◆ PUBLICATION",
		"◆ EXTERNAL REVIEW",
	}, extractPhaseHeadings(stderr))
	resumedScope := "◆ REVIEW · resumed\n  Pipeline: standard\n  Full task: base → R1 (" + head + ")\n"
	is.Contains(stderr, resumedScope)
	is.Less(strings.Index(stderr, resumedScope), strings.Index(stderr, "  ◇ 4/4 · inspect · manual\n"))
	is.Equal([]string{
		"  ◇ 4/4 · inspect · manual",
	}, extractStepHeadings(stderr), "resumed manual step re-emits heading without replaying earlier slots")
	is.True(strings.HasSuffix(stderr, "◆ EXTERNAL REVIEW\n  Awaiting external review\n"))
	is.Contains(stderr, "    ✓ Approved\n")
	is.NotContains(stderr, "    ✓ Approved (")
	is.NotContains(stderr, "    Threads:")
	is.NotContains(stderr, "Submitted manual review")
	is.NotContains(stderr, "passed review")
	is.NotContains(stderr, "Next:")
	is.NotContains(stderr, "Captured agent usage")
	is.NotContains(stdout, "lint ran")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(paused.Attempt, latest.Attempt)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	must.Len(paused.Steps, 4)
	must.Len(latest.Steps, 4)
	is.Equal(paused.Steps[:3], latest.Steps[:3])
	is.Equal(paused.Steps[3].Address, latest.Steps[3].Address)
}

func TestIntegrationWorkflowTaskReviewRejectsConflictingPipelineForManualWaitingAttempt(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {{"kind": "manual", "name": "inspect"}},
		"other":    {{"kind": "manual", "name": "other-inspect"}},
	})
	fixture.run("q\n", "task", "run", taskID)
	paused := loadLatestReview(t, fixture, taskID)
	must.Equal(taskstate.ReviewStatusWaitingForManual, paused.Status)

	stdout, _, err := fixture.runError("", "task", "run", "--pipeline", "other", taskID)
	must.Error(err)
	is.Empty(stdout)
	is.ErrorContains(err, "unknown flag: --pipeline")

	// Updating workflow config while paused records the override for future fresh
	// reviews without replacing the paused review attempt's recorded pipeline.
	fixture.mustExecute("task", "config", "--pipeline", "other", taskID)
	fixture.run("q\n", "task", "run", taskID)
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusWaitingForManual, latest.Status)
	is.Equal("standard", latest.Pipeline)
	is.Equal("inspect", latest.Step)
	is.Equal(paused, latest)
}

func TestIntegrationWorkflowManualAssessmentReceipts(t *testing.T) {
	isManualApprovedWrite := func(w *work.Workflow) bool {
		phase, ok := w.LastPhase().(*work.ReviewPhase)
		if !ok || len(phase.Steps) == 0 {
			return false
		}
		step, ok := phase.Steps[len(phase.Steps)-1].(*work.ManualReviewStep)
		if !ok {
			return false
		}
		_, approved := step.Decision.(*work.ApprovedReview)
		return approved
	}

	t.Run("send-back summarizes actual saved transitions and excludes no-ops", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.pipelines("standard", map[string][]map[string]any{
			"standard": {
				{"kind": "agent_review", "name": "audit"},
				{"kind": "manual", "name": "inspect"},
			},
		})
		// Agent opens T-01 (left open), T-02 (resolved), and T-03 (resolved) so
		// the manual send-back can prove actual transition counting and no-op exclusion.
		f.reviewers(semanticAgentOutcome{runCommands: func(opts cli.CommandOptions) error {
			for _, body := range []string{"Keep open for operator", "Already resolved to reopen", "Already resolved no-op"} {
				if err := recordThreadFixture(opts, body); err != nil {
					return err
				}
			}
			for _, threadID := range []string{"T-02", "T-03"} {
				if _, err := agentSubcommand(opts, "agent", "thread", "resolve", threadID); err != nil {
					return err
				}
			}
			return nil
		}})
		f.repairExitsWithoutCompletion()
		f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
			return threadAssessment(review.ManualRequestChanges, review.ThreadEdits{
				Openings: [][]string{{"New manual concern", "Additional context on new concern"}},
				Updates: []review.ThreadUpdate{
					{ID: "T-01", Replies: []string{"Operator reply"}, Resolved: new(true)},
					{ID: "T-02", Resolved: new(false)},
					{ID: "T-03", Resolved: new(true)}, // Already resolved: must not count as a transition.
				},
			}), nil
		}

		_, stderr := f.run("", "task", "run", id)
		steps := strings.Split(stderr, "\n  ◇ ")
		require.Len(t, steps, 3)
		manualSection := steps[2]
		assert.Contains(t, manualSection, "2/2 · inspect · manual\n")
		assert.Contains(t, manualSection, "    ↩ Sent back for changes\n")
		assert.NotContains(t, manualSection, "Sent back for changes (")
		assert.Contains(t, manualSection, "    Threads: 1 opened · 2 replies · 1 resolved · 1 reopened\n")
		assert.NotContains(t, manualSection, "T-01")
		assert.NotContains(t, manualSection, "T-02")
		assert.NotContains(t, manualSection, "T-03")
		assert.NotContains(t, manualSection, "T-04")
		assert.NotContains(t, manualSection, "Submitted manual review")
		assert.NotContains(t, manualSection, "Next:")

		saved, item := f.loadFinalTask(id)
		assertTaskNotPublished(t, saved, item)
		require.Len(t, saved.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusBlocked, saved.Reviews[0].Status)
		threads := saved.Work.ActiveWorkflow().Threads
		require.Len(t, threads, 4)
		assert.True(t, threads[0].Resolved())
		assert.False(t, threads[1].Resolved())
		assert.True(t, threads[2].Resolved())
		assert.Len(t, threads[2].Transitions, 1, "no-op resolve on already-resolved thread must not append a transition")
		assert.False(t, threads[3].Resolved())
		assert.Len(t, threads[3].Comments, 2)
	})

	t.Run("abort discards drafts and reports retry advice", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.pipelines("standard", map[string][]map[string]any{
			"standard": {{"kind": "manual", "name": "inspect"}},
		})
		f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
			return threadAssessment(review.ManualAbort, review.ThreadEdits{
				Openings: [][]string{{"Draft discarded on abort"}},
			}), nil
		}

		_, stderr := f.run("", "task", "run", id)
		assert.Contains(t, stderr, "    ✗ Review aborted\n      Retry with: orpheus task run "+id+"\n")
		assert.Equal(t, 1, strings.Count(stderr, "Review aborted"))
		assert.NotContains(t, stderr, "✓ Approved")
		assert.NotContains(t, stderr, "↩ Sent back")
		assert.NotContains(t, stderr, "⏸ Review paused")
		assert.NotContains(t, stderr, "Threads:")
		assert.NotContains(t, stderr, "Submitted manual review")
		assert.NotContains(t, stderr, "Draft discarded on abort")

		aborted, item := f.loadFinalTask(id)
		assertTaskNotPublished(t, aborted, item)
		require.Len(t, aborted.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusAborted, aborted.Reviews[0].Status)
		phase := aborted.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.Len(t, phase.Steps, 1)
		assert.IsType(t, &work.AbortedReview{}, phase.Steps[0].(*work.ManualReviewStep).Decision)
		assert.Empty(t, aborted.Work.ActiveWorkflow().Threads, "aborted manual review must not persist draft threads")
	})

	t.Run("non-interactive stdin pauses without saving a decision", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.pipelines("standard", map[string][]map[string]any{
			"standard": {{"kind": "manual", "name": "inspect"}},
		})
		f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }

		_, stderr, err := f.runError("", "task", "run", id)
		require.ErrorIs(t, err, review.ErrInteractionRequired)
		assert.Contains(t, stderr, "    ⏸ Review paused\n      Resume with: orpheus task run "+id+"\n")
		assert.NotContains(t, stderr, "✓ Approved")
		assert.NotContains(t, stderr, "↩ Sent back")
		assert.NotContains(t, stderr, "✗ Review aborted")
		assert.NotContains(t, stderr, "Threads:")
		assert.NotContains(t, stderr, "Submitted manual review")

		paused, item := f.loadFinalTask(id)
		assertTaskNotPublished(t, paused, item)
		require.Len(t, paused.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusWaitingForManual, paused.Reviews[0].Status)
		phase := paused.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.Len(t, phase.Steps, 1)
		assert.Nil(t, phase.Steps[0].(*work.ManualReviewStep).Decision)
		assert.Empty(t, paused.Work.ActiveWorkflow().Threads)
	})

	t.Run("post-commit cancellation reports verified saved verdict instead of pause", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.pipelines("standard", map[string][]map[string]any{
			"standard": {{"kind": "manual", "name": "inspect"}},
		})
		f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
			return threadAssessment(review.ManualApprove, review.ThreadEdits{
				Openings: [][]string{{"Saved before cancellation"}},
			}), nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		canceledOnApproval := false
		f.rejectWorkWrite(id, nil, func(w *work.Workflow) bool {
			if !canceledOnApproval && isManualApprovedWrite(w) {
				canceledOnApproval = true
				cancel()
			}
			return false
		})
		var outBuf, errBuf bytes.Buffer
		command := cli.NewRootCommandWithOptions(f.options)
		command.SetContext(ctx)
		command.SetIn(strings.NewReader(""))
		command.SetOut(&outBuf)
		command.SetErr(&errBuf)
		command.SetArgs([]string{"task", "run", id})

		err := command.Execute()
		require.True(t, canceledOnApproval, "expected cancellation right after approval commit")
		require.ErrorIs(t, err, context.Canceled)
		stderr := errBuf.String()
		assert.Contains(t, stderr, "    ✓ Approved\n    Threads: 1 opened\n")
		assert.NotContains(t, stderr, "⏸ Review paused")
		assert.NotContains(t, stderr, "Resume with:")
		assert.NotContains(t, stderr, "Submitted manual review")

		approved, item := f.loadFinalTask(id)
		assertTaskNotPublished(t, approved, item)
		require.Len(t, approved.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusPassed, approved.Reviews[0].Status)
		threads := approved.Work.ActiveWorkflow().Threads
		require.Len(t, threads, 1)
		require.Len(t, threads[0].Comments, 1)
		assert.Equal(t, "Saved before cancellation", threads[0].Comments[0].Body)
	})

	t.Run("submission save failure emits no verdict, thread summary, or pause", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.pipelines("standard", map[string][]map[string]any{
			"standard": {{"kind": "manual", "name": "inspect"}},
		})
		f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
			return threadAssessment(review.ManualApprove, review.ThreadEdits{
				Openings: [][]string{{"Unsaved approval note"}},
			}), nil
		}
		saveErr := errors.New("manual submission save unavailable")
		f.rejectWorkWrite(id, saveErr, isManualApprovedWrite)

		_, stderr, err := f.runError("", "task", "run", id)
		require.ErrorIs(t, err, saveErr)
		assert.NotContains(t, stderr, "✓ Approved")
		assert.NotContains(t, stderr, "Threads:")
		assert.NotContains(t, stderr, "⏸ Review paused")
		assert.NotContains(t, stderr, "Submitted manual review")

		retained, item := f.loadFinalTask(id)
		assertTaskNotPublished(t, retained, item)
		require.Len(t, retained.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusWaitingForManual, retained.Reviews[0].Status)
		phase := retained.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		require.Len(t, phase.Steps, 1)
		assert.Nil(t, phase.Steps[0].(*work.ManualReviewStep).Decision)
		assert.Empty(t, retained.Work.ActiveWorkflow().Threads)
	})

	t.Run("invalid blank thread edit rejects submission without mutating state", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, _ := f.withCapturedImplementation()
		f.pipelines("standard", map[string][]map[string]any{
			"standard": {{"kind": "manual", "name": "inspect"}},
		})
		f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
			return threadAssessment(review.ManualApprove, review.ThreadEdits{
				Openings: [][]string{{"   "}},
			}), nil
		}

		_, stderr, err := f.runError("", "task", "run", id)
		require.ErrorContains(t, err, "thread comment must not be blank")
		assert.NotContains(t, stderr, "✓ Approved")
		retained, item := f.loadFinalTask(id)
		assertTaskNotPublished(t, retained, item)
		phase := retained.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
		assert.Nil(t, phase.Steps[0].(*work.ManualReviewStep).Decision)
		assert.Empty(t, retained.Work.ActiveWorkflow().Threads)
	})

	t.Run("approval retains open thread without selecting publication and refuses late reviewer callback", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout := f.withCapturedImplementation()
		f.pipelines("review", map[string][]map[string]any{
			"review": {
				{"kind": "agent_review", "name": "ai"},
				{"kind": "manual", "name": "approval"},
			},
		})
		var reviewerOpts cli.CommandOptions
		f.reviewers(semanticAgentOutcome{runCommands: func(opts cli.CommandOptions) error {
			reviewerOpts = opts
			return recordThreadFixture(opts, "Optional improvement")
		}})
		f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
			return threadAssessment(review.ManualApprove, review.ThreadEdits{}), nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		canceledOnApproval := false
		f.rejectWorkWrite(id, nil, func(w *work.Workflow) bool {
			if !canceledOnApproval && isManualApprovedWrite(w) {
				canceledOnApproval = true
				cancel()
			}
			return false
		})
		var outBuf, errBuf bytes.Buffer
		command := cli.NewRootCommandWithOptions(f.options)
		command.SetContext(ctx)
		command.SetIn(strings.NewReader(""))
		command.SetOut(&outBuf)
		command.SetErr(&errBuf)
		command.SetArgs([]string{"task", "run", id})

		err := command.Execute()
		require.True(t, canceledOnApproval, "expected cancellation right after approval commit")
		require.ErrorIs(t, err, context.Canceled)

		approved, item := f.loadFinalTask(id)
		assertTaskNotPublished(t, approved, item)
		require.Len(t, approved.Reviews, 1)
		assert.Equal(t, taskstate.ReviewStatusPassed, approved.Reviews[0].Status)
		wf := approved.Work.ActiveWorkflow()
		require.Len(t, wf.Phases, 3, "approval does not select or authorize publication")
		phase := wf.LastPhase().(*work.ReviewPhase)
		require.NotNil(t, phase.Scope.Destination)
		assert.Equal(t, "main", phase.Scope.Destination.Branch)
		assert.Equal(t, checkout.initial, phase.Scope.Destination.Commit)
		require.Len(t, wf.Threads, 1)
		assert.False(t, wf.Threads[0].Resolved(), "approval retains open threads")

		// Advance past review into publication, then verify a late reviewer thread callback is refused without mutation.
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
		f.run("", "task", "run", id)
		downstream, _ := f.loadFinalTask(id)
		require.Greater(t, len(downstream.Work.ActiveWorkflow().Phases), 3, "workflow must advance past review into publication")

		lateOpts := reviewerOpts
		lateOpts.Dependencies.ReadAgentInputFile = func(string) ([]byte, error) {
			return []byte("Late callback"), nil
		}
		_, err = agentSubcommand(lateOpts, "agent", "thread", "reply", "T-01", "--body-file", "/fixture/report/late.md")
		require.Error(t, err)
		refused, _ := f.loadFinalTask(id)
		assert.Equal(t, downstream, refused, "refused late reviewer callback must not mutate persisted workflow state")
	})
}
