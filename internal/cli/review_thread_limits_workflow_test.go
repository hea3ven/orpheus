//go:build workflow

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowCleanReviewerExitWithoutVerdictCannotAdvance(t *testing.T) {
	for _, tc := range []struct {
		name         string
		exitErr      error
		wantStatus   taskstate.RunStatus
		wantOutcome  string
		writeComment bool
	}{
		{
			name:         "exit 0 with comment only",
			wantStatus:   taskstate.RunStatusSucceeded,
			wantOutcome:  "    ✗ Reviewer submitted no usable verdict (",
			writeComment: true,
		},
		{
			name:        "nonzero exit without verdict",
			exitErr:     checkExit(3),
			wantStatus:  taskstate.RunStatusFailed,
			wantOutcome: "    ✗ Reviewer exited with exit code 3 without a usable verdict (",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, _ := f.withCapturedImplementation()
			f.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "review"}, {"kind": "manual", "name": "inspect"}}})
			outcome := semanticAgentOutcome{noVerdict: true, err: tc.exitErr}
			if tc.writeComment {
				outcome.runCommands = func(opts cli.CommandOptions) error {
					opts.Dependencies.ReadAgentInputFile = func(string) ([]byte, error) { return []byte(" \n"), nil }
					_, err := agentSubcommand(opts, "agent", "thread", "open", "--body-file", "/fixture/report/blank.md")
					require.ErrorContains(t, err, "file is empty")
					return recordThreadFixture(opts, "Posted, but not a verdict.")
				}
			}
			f.reviewers(outcome)
			_, stderr, err := f.runError("a\n", "task", "run", id)
			require.ErrorContains(t, err, "did not complete with a usable verdict")
			assert.Contains(t, stderr, tc.wantOutcome)
			assert.Contains(t, stderr, "      Retry with: orpheus task run "+id)
			if tc.writeComment {
				assert.Contains(t, stderr, "    Threads: 1 opened\n")
			} else {
				assert.NotContains(t, stderr, "    Threads:")
			}
			assert.NotContains(t, stderr, "✓ Approved")
			assert.NotContains(t, stderr, "↩ Sent back")
			assert.NotContains(t, stderr, "T-01")
			state, item := f.loadFinalTask(id)
			require.Len(t, state.Reviews, 1)
			attempt := state.Reviews[0]
			require.Len(t, attempt.Steps, 1)
			assert.Equal(t, taskstate.ReviewStatusFailed, attempt.Status)
			assert.Equal(t, tc.wantStatus, attempt.Steps[0].Execution.Status)
			assert.Nil(t, attempt.Steps[0].Verdict)
			if tc.writeComment {
				assert.Equal(t, "Posted, but not a verdict.", readThreadFixture(t, f, id).Comments[0].Body)
			}
			assertTaskNotPublished(t, state, item)
		})
	}
}

func TestIntegrationWorkflowCappedAgentHandoffContinuesOnlyAfterTheNextManualStep(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout := f.withCapturedImplementation()
	startingCommit := checkout.head
	commands := f.withReviewCommands()
	commands.check("preflight", checkResult{}, checkResult{})
	commands.check("final-check", checkResult{code: 7})

	f.configureReviewPipeline("standard", []review.Step{
		{Kind: review.KindCheck, Name: "preflight", Command: "preflight"},
		{Kind: review.KindAgentReview, Name: "correctness"},
		{Kind: review.KindAgentReview, Name: "usability"},
		{Kind: review.KindCheck, Name: "middle-check", Command: "middle-check"},
		{Kind: review.KindManual, Name: "inspect"},
		{Kind: review.KindCheck, Name: "final-check", Command: "final-check"},
		{Kind: review.KindManual, Name: "sign-off"},
	})
	f.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.quick", "standard")
	f.mustExecute("task", "config", "--pipeline", "quick", id)
	f.budget(1)
	f.reviewers(semanticAgentOutcome{verdict: "send-back", runCommands: func(opts cli.CommandOptions) error {
		return recordThreadFixture(opts, "Private reviewer concern.")
	}})
	repair := aRepairCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})

	_, firstStderr := f.run("p\n", "task", "run", id)
	assert.Contains(t, firstStderr, "  Attempt: 2\n  Pipeline: standard\n  Full task: base → R1 ("+startingCommit[:7]+")\n")
	assert.NotContains(t, firstStderr, "Repair delta:", "unchanged follow-up must not report a repair delta")
	assert.Contains(t, firstStderr, "\n  ! Autonomous repair limit reached\n")
	assert.Contains(t, firstStderr, "  ⏸ Repair limit decision paused\n    Resume with: orpheus task run "+id+"\n")
	assert.NotContains(t, firstStderr, "⏸ Review paused", "pausing a repair-limit route prompt is not a manual assessment pause")
	assert.NotContains(t, firstStderr, "No approval")
	assert.Equal(t, []string{
		"  ◇ 1/7 · preflight · check",
		"  ◇ 2/7 · correctness · agent review · reviewer",
		"  ◇ 1/7 · preflight · check",
		"  ◇ 2/7 · correctness · agent review · reviewer",
	}, extractStepHeadings(firstStderr), "repair-limit route prompt must not emit a step heading")
	before, _ := f.loadFinalTask(id)
	require.Len(t, before.Reviews, 2)
	require.Len(t, before.Reviews[1].Steps, 2)
	assert.Nil(t, before.Reviews[1].AgentHandoff)
	assert.Equal(t, work.StepChangesRequired, before.Reviews[1].Steps[1].Outcome)
	pendingRoute := inspectTaskRunWorkflow(t, f, id).Pending
	require.NotNil(t, pendingRoute)
	assert.Equal(t, "repair_limit", pendingRoute.Kind)
	assert.ElementsMatch(t, []string{"pause", "repair", "skip_sender", "to_manual"}, pendingRoute.Responses)

	// Removing only the follow-up alias while keeping the recorded pipeline
	// intact must leave the capped review menu and valid continuation routes usable.
	f.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.quick", "")
	f.options.Dependencies.Terminal.AssessReview = func(input io.Reader, prompt review.ManualStepPrompt) (review.ManualResult, error) {
		if len(prompt.Routes) > 0 {
			require.Len(t, prompt.Routes, 3)
			assert.Equal(t, work.LimitRepair, prompt.Routes[0].Route)
			assert.Contains(t, prompt.Routes[0].Unavailable, "quick")
			assert.Empty(t, prompt.Routes[1].Unavailable)
			assert.Empty(t, prompt.Routes[2].Unavailable)
		}
		return scriptedAssessment(input, prompt)
	}
	_, stderr := f.run("to_manual\np\n", "task", "run", id)
	f.options.Dependencies.Terminal.AssessReview = scriptedAssessment
	assert.Contains(t, stderr, "◆ REVIEW · resumed\n  Attempt: 2\n  Pipeline: standard\n  Full task: base → R1 ("+startingCommit[:7]+")\n")
	assert.NotContains(t, stderr, "Repair delta:")
	assert.NotContains(t, stderr, "Sent back for changes", "resumed review must not replay prior agent verdict or timing")
	assert.Equal(t, []string{
		"  ◇ 5/7 · inspect · manual",
	}, extractStepHeadings(stderr), "resumed repair-limit route and skipped slots must not emit step headings")
	assert.Contains(t, stderr, "\n  ! Autonomous repair limit reached\n")
	assert.Contains(t, stderr, "  ! Selected manual review\n  ! Skipped: usability, middle-check\n")
	assert.NotContains(t, stderr, "No approval")
	assert.NotContains(t, stderr, "Repair limit ·")
	assert.Contains(t, stderr, "    ⏸ Review paused\n      Resume with: orpheus task run "+id+"\n")
	assert.NotContains(t, stderr, "✓ Approved")
	assert.NotContains(t, stderr, "Threads:")
	paused, item := f.loadFinalTask(id)
	require.Len(t, paused.Runs, 2, "unchanged follow-up consumes the budget")
	require.NotNil(t, paused.Runs[1].Completion)
	assert.Equal(t, startingCommit, paused.Runs[1].Completion.Commit, "the completed follow-up reused the original commit")
	require.Len(t, paused.Reviews, 2)
	latest := paused.Reviews[1]
	assert.True(t, latest.AutonomousBudgetExhausted)
	require.Len(t, latest.Steps, 3, "skips are requirements, not executed steps")
	assert.Equal(t, "inspect", latest.Step)
	assert.Equal(t, work.StepOverridden, latest.Steps[1].Outcome, "route is saved before manual assessment")
	assert.Equal(t, work.StepPending, latest.Steps[2].Outcome)
	pending := requirePendingManualReview(t, inspectTaskRunWorkflow(t, f, id))
	assert.ElementsMatch(t, []string{"pause", "abort", "approve", "request_changes"}, pending.Responses)
	assert.Equal(t, []string{"preflight", "preflight"}, commands.checkCalls)
	assertTaskNotPublished(t, paused, item)

	f.options.Dependencies.Terminal.AssessReview = func(input io.Reader, prompt review.ManualStepPrompt) (review.ManualResult, error) {
		assert.Equal(t, "inspect", prompt.Step.Name)
		require.Len(t, prompt.Revisions, 2)
		assert.Equal(t, "feat: add search filters", prompt.Revisions[1].Subject)
		assert.Equal(t, repair.CommitSubject, prompt.Revisions[1].Completion.CommitSubject)
		_, inc, since := prompt.Comparisons(2)
		assert.Empty(t, since.From, "a confirmed route is not a manual assessment")
		assert.Equal(t, startingCommit, inc.From)
		assert.Equal(t, startingCommit, inc.To)
		assert.Empty(t, prompt.Routes)
		require.Len(t, prompt.Threads, 1)
		assert.Equal(t, "Private reviewer concern.", prompt.Threads[0].Comments[0].Body)
		return scriptedAssessment(input, prompt)
	}
	reservationFault := errors.New("suffix check reservation unavailable")
	f.rejectWorkWrite(id, reservationFault, func(w *work.Workflow) bool {
		phase, ok := w.LastPhase().(*work.ReviewPhase)
		if !ok || len(phase.Steps) == 0 {
			return false
		}
		check, ok := phase.Steps[len(phase.Steps)-1].(*work.CheckStep)
		return ok && check.Result == nil && w.ReviewContracts[phase.Contract].Slots[check.Slot].ConfigKey == "final-check"
	})
	_, stderr, err := f.runError("a\n", "task", "run", id)
	require.ErrorIs(t, err, reservationFault)
	assert.Equal(t, []string{
		"  ◇ 5/7 · inspect · manual",
	}, extractStepHeadings(stderr), "re-presented manual step gets a heading; failed suffix check reservation does not")
	assert.Contains(t, stderr, "    ✓ Approved\n")
	assert.NotContains(t, stderr, "✓ Approved (")
	assert.Contains(t, stderr, "    ! Skipped: usability, middle-check\n")
	assert.NotContains(t, stderr, "Threads:")
	assert.NotContains(t, stderr, "Submitted manual review")
	assert.NotContains(t, stderr, "Next:")
	continued, item := f.loadFinalTask(id)
	require.Len(t, continued.Reviews, 2)
	saved := continued.Reviews[1]
	require.Len(t, saved.Steps, 3, "the failed suffix reservation records no attempt")
	assert.Equal(t, work.StepOverridden, saved.Steps[1].Outcome)
	assert.Equal(t, work.StepPassed, saved.Steps[2].Outcome)
	require.NotNil(t, saved.AgentHandoff)
	assert.Equal(t, []taskstate.SkippedReviewStep{
		{Slot: 2, Name: "usability", Kind: work.ReviewAgent},
		{Slot: 3, Name: "middle-check", Kind: work.ReviewCheck},
	}, saved.AgentHandoff.Skipped)
	assert.Equal(t, []string{"preflight", "preflight"}, commands.checkCalls)
	assertTaskNotPublished(t, continued, item)

	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	_, suffixStderr := f.run("p\n", "task", "run", id)
	assert.Equal(t, []string{
		"  ◇ 6/7 · final-check · check",
	}, extractStepHeadings(suffixStderr))

	view := inspectTaskRunWorkflow(t, f, id)
	require.NotNil(t, view.Pending, "the suffix check must keep its ordinary decision path")
	assert.Equal(t, "finding_dispositions", view.Pending.Kind)
	assert.Equal(t, []string{"preflight", "preflight", "final-check"}, commands.checkCalls)

	detail := readReviewInspectionJSON(t, f.workflowFixture, id, "2")
	required := reviewInspectionArray(t, detail, "required_steps", 7)
	assert.JSONEq(t, `{"id":3,"name":"usability","kind":"agent_review","outcome":"skipped","skip_reason":"autonomous follow-up limit"}`,
		reviewInspectionJSON(t, required[2]))
	assert.JSONEq(t, `{"id":4,"name":"middle-check","kind":"check","outcome":"skipped","skip_reason":"autonomous follow-up limit"}`,
		reviewInspectionJSON(t, required[3]))
	assert.JSONEq(t, `{"id":7,"name":"sign-off","kind":"manual"}`, reviewInspectionJSON(t, required[6]))
	assert.Equal(t, []any{float64(7)}, detail["pending_requirements"], "the later manual step has not run or been skipped")
	steps := reviewInspectionArray(t, detail, "steps", 4)
	assert.Equal(t, "overridden", steps[1].(map[string]any)["outcome"])
	assert.Equal(t, "to_manual", steps[1].(map[string]any)["limit_route"])
	assert.Equal(t, float64(1), steps[1].(map[string]any)["completed_repairs"])
	assert.Equal(t, "send-back", steps[1].(map[string]any)["verdict"].(map[string]any)["decision"])
	assert.JSONEq(t, `{"id":4,"requirement":6,"name":"final-check","kind":"check","command":"\"final-check\"","exit_code":7,"outcome":"failed","superseded":false}`,
		reviewInspectionJSON(t, steps[3]))

	inspection, _ := f.mustExecute("task", "show", "review", id, "2")
	assert.Contains(t, inspection, "usability (agent_review) · skipped (not run: autonomous follow-up limit)")
	assert.Contains(t, inspection, "middle-check (check) · skipped (not run: autonomous follow-up limit)")
	assert.Contains(t, inspection, "7: sign-off (manual)\n")
	assert.Contains(t, inspection, "Pending requirements: 7\n")

	// While the follow-up alias is still missing, repair admission must still
	// reject dispatch before creating an implementation phase.
	_, _, err = f.runError("k\n", "task", "run", id)
	require.ErrorContains(t, err, "quick")
	assert.Len(t, f.agent.launches, 4, "missing follow-up alias dispatches no repair")

	f.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.quick", "standard")
	fault := errors.New("repair reservation unavailable")
	f.rejectWorkWrite(id, fault, func(w *work.Workflow) bool {
		_, implementing := w.LastPhase().(*work.ImplementationPhase)
		return implementing
	})
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorIs(t, err, fault)
	assert.Len(t, f.agent.launches, 4, "failed reservation dispatches no repair")
	kept, item := f.loadFinalTask(id)
	assert.True(t, kept.Reviews[1].AutonomousBudgetExhausted, "the historical cap stop remains visible")
	assertTaskNotPublished(t, kept, item)
	assert.Equal(t, "targeted_repair", inspectTaskRunWorkflow(t, f, id).Next.Action)
	f.forceInteractiveReviewOutput(80)
	status, _ := f.mustExecute("status")
	assert.Contains(t, status, "1 finding")
	assert.NotContains(t, status, "budget spent")

	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	f.repairExitsWithoutCompletion()
	f.run("", "task", "run", id)
	after, _ := f.loadFinalTask(id)
	require.Len(t, after.Runs, 3, "resumption dispatches the kept check repair")
	require.NotNil(t, after.Runs[2].ReviewFollowUp)
	assert.Equal(t, 2, after.Runs[2].ReviewFollowUp.ReviewAttempt)
	assert.Equal(t, []int{0}, after.Runs[2].ReviewFollowUp.FindingIndexes)
}

func TestIntegrationWorkflowCappedRepairThenOverrideOneSender(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout := f.withCapturedImplementation()
	head := checkout.head
	f.configureReviewPipeline("standard", []review.Step{{Kind: review.KindAgentReview, Name: "correctness"}, {Kind: review.KindAgentReview, Name: "tests"}, {Kind: review.KindManual, Name: "inspect"}})
	f.budget(1)
	repair := aRepairCompletion()
	for range 2 {
		f.reviewers(semanticAgentOutcome{verdict: "send-back"})
		f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	}
	f.reviewers(semanticAgentOutcome{verdict: "send-back"}, semanticAgentOutcome{verdict: "send-back"})
	_, firstStderr := f.run("repair\np\n", "task", "run", id)
	assert.Contains(t, firstStderr, "\n  ! Autonomous repair limit reached\n")
	assert.Contains(t, firstStderr, "  ↩ Additional repair authorized\n")
	assert.Contains(t, firstStderr, "  ⏸ Repair limit decision paused\n    Resume with: orpheus task run "+id+"\n")
	assert.NotContains(t, firstStderr, "No approval")
	paused, item := f.loadFinalTask(id)
	assertTaskNotPublished(t, paused, item)
	require.Len(t, paused.Reviews, 3)
	assert.Equal(t, head, checkout.head)
	assert.Equal(t, work.StepChangesRequired, paused.Reviews[1].Steps[0].Outcome)
	require.NotNil(t, paused.Reviews[1].Steps[0].LimitDecision)
	assert.Equal(t, work.LimitRepair, paused.Reviews[1].Steps[0].LimitDecision.Route)
	require.Len(t, paused.Reviews[2].Steps, 1)
	assert.Equal(t, "correctness", paused.Reviews[2].Step)
	require.NotNil(t, paused.Reviews[2].Steps[0].BudgetStop)
	assert.Equal(t, 2, paused.Reviews[2].Steps[0].BudgetStop.Used)
	_, overrideStderr := f.run("skip_sender\np\n", "task", "run", id)
	assert.Contains(t, overrideStderr, "\n  ! Autonomous repair limit reached\n")
	assert.Contains(t, overrideStderr, "  ! Overrode correctness send-back\n")
	assert.Contains(t, overrideStderr, "  ⏸ Repair limit decision paused\n    Resume with: orpheus task run "+id+"\n")
	assert.NotContains(t, overrideStderr, "No approval")
	assert.NotContains(t, overrideStderr, "Skipped:")
	assert.Equal(t, []string{
		"  ◇ 2/3 · tests · agent review · reviewer",
	}, extractStepHeadings(overrideStderr), "overriding the sender does not invent a step heading")
	resumed, item := f.loadFinalTask(id)
	assertTaskNotPublished(t, resumed, item)
	require.Len(t, resumed.Reviews, 3)
	current := resumed.Reviews[2]
	require.Len(t, current.Steps, 2)
	assert.Nil(t, current.AgentHandoff)
	assert.Equal(t, work.StepOverridden, current.Steps[0].Outcome)
	assert.Equal(t, work.VerdictSendBack, current.Steps[0].Verdict.Decision)
	assert.Equal(t, "tests", current.Steps[1].Name)
	assert.Equal(t, work.StepChangesRequired, current.Steps[1].Outcome)
	pending := inspectTaskRunWorkflow(t, f, id).Pending
	require.NotNil(t, pending)
	assert.ElementsMatch(t, []string{"pause", "repair", "to_manual"}, pending.Responses)
	_, manualStderr := f.run("to_manual\na\n", "task", "run", id)
	assert.Contains(t, manualStderr, "\n  ! Autonomous repair limit reached\n")
	assert.Contains(t, manualStderr, "  ! Selected manual review\n")
	assert.NotContains(t, manualStderr, "Skipped:", "manual handoff without skipped slots must omit Skipped")
	assert.NotContains(t, manualStderr, "No approval")
	waivedIdx := strings.Index(manualStderr, "\n  ✓ R1 passed review with waivers\n")
	pubIdx := strings.Index(manualStderr, "\n◆ PUBLICATION\n")
	require.NotEqual(t, -1, waivedIdx, "passed review with overridden agent send-backs must announce waived pass")
	require.NotEqual(t, -1, pubIdx)
	assert.Less(t, waivedIdx, pubIdx)
	finished, _ := f.loadFinalTask(id)
	assert.Len(t, f.agent.launches, 7)
	require.NotNil(t, finished.Reviews[2].AgentHandoff)
	assert.Empty(t, finished.Reviews[2].AgentHandoff.Skipped)
	assertPRDelivered(t, finished)
}

func TestIntegrationWorkflowCappedManualSendBackRestartsReview(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, _ := f.withCapturedImplementation()
	commands := f.withReviewCommands()
	commands.check("preflight", checkResult{}, checkResult{}, checkResult{}, checkResult{}, checkResult{})
	commands.check("suffix", checkResult{})
	f.configureReviewPipeline("standard", []review.Step{
		{Kind: review.KindCheck, Name: "preflight", Command: "preflight"},
		{Kind: review.KindAgentReview, Name: "correctness"},
		{Kind: review.KindAgentReview, Name: "usability"},
		{Kind: review.KindManual, Name: "inspect"},
		{Kind: review.KindCheck, Name: "suffix", Command: "suffix"},
	})
	f.budget(2)
	repair := aRepairCompletion()
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})
	f.repairExitsWithoutCompletion()
	f.run("", "task", "run", id)
	incomplete, _ := f.loadFinalTask(id)
	require.Len(t, incomplete.Runs, 2)
	assert.Nil(t, incomplete.Runs[1].Completion)
	require.Len(t, incomplete.Reviews, 1)

	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})
	f.run("to_manual\np\n", "task", "run", id)
	paused, _ := f.loadFinalTask(id)
	require.Len(t, paused.Runs, 4, "the incomplete retry does not exhaust the second loop")
	require.Len(t, paused.Reviews, 3)
	assert.Nil(t, paused.Reviews[1].AgentHandoff)
	require.NotNil(t, paused.Reviews[2].AgentHandoff)

	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{}, semanticAgentOutcome{})
	_, sendBackStderr := f.run("b\na\n", "task", "run", id)
	assert.Contains(t, sendBackStderr, "    ↩ Sent back for changes\n    ! Skipped: usability\n")
	assert.NotContains(t, sendBackStderr, "Submitted manual review")
	finished, _ := f.loadFinalTask(id)
	require.Len(t, finished.Runs, 6, "manual Send back resets the streak and permits another autonomous loop")
	require.NotNil(t, finished.Runs[4].ReviewFollowUp)
	assert.Equal(t, 3, finished.Runs[4].ReviewFollowUp.ReviewAttempt)
	require.Len(t, finished.Reviews, 5)
	assert.Equal(t, work.StepOverridden, finished.Reviews[2].Steps[1].Outcome, "the manual answer does not rewrite the confirmed route")
	var stepNames []string
	for _, step := range finished.Reviews[4].Steps {
		stepNames = append(stepNames, step.Name)
	}
	assert.Equal(t, []string{"preflight", "correctness", "usability", "inspect", "suffix"}, stepNames, "the fresh pass runs previously skipped steps")
	assert.Nil(t, finished.Reviews[3].AgentHandoff)
	assert.Nil(t, finished.Reviews[4].AgentHandoff)
	assert.Equal(t, taskstate.ReviewStatusPassed, finished.Reviews[4].Status)
	assert.Equal(t, []string{"preflight", "preflight", "preflight", "preflight", "preflight", "suffix"}, commands.checkCalls)
	assertPRDelivered(t, finished)
}

func TestIntegrationWorkflowSavedAgentCapStopResumesInBuiltinManualReview(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, _ := f.withCapturedImplementation()
	f.configureReviewPipeline("standard", []review.Step{
		{Kind: review.KindAgentReview, Name: "correctness"},
		{Kind: review.KindCheck, Name: "postflight", Command: "must-not-run"},
	})
	f.budget(1)
	f.reviewers(semanticAgentOutcome{verdict: "send-back", runCommands: func(opts cli.CommandOptions) error {
		return recordThreadFixture(opts, "Retain this saved thread unchanged.")
	}})
	repair := aRepairCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})
	fault := errors.New("stop before saving the manual handoff")
	f.rejectWorkWrite(id, fault, func(w *work.Workflow) bool {
		phase, ok := w.LastPhase().(*work.ReviewPhase)
		return ok && phase.AgentHandoff != nil
	})
	_, saveErrStderr, err := f.runError("to_manual\n", "task", "run", id)
	require.ErrorIs(t, err, fault)
	assert.Contains(t, saveErrStderr, "\n  ! Autonomous repair limit reached\n")
	assert.NotContains(t, saveErrStderr, "Selected manual review", "failed route save must not claim the route was confirmed")
	assert.NotContains(t, saveErrStderr, "Skipped:")
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	seedCapStopWithoutHandoff(t, f, id)
	assert.Equal(t, "resume_review", inspectTaskRunWorkflow(t, f, id).Next.Action)

	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	_, nonInteractiveStderr, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, review.ErrInteractionRequired)
	assert.Contains(t, nonInteractiveStderr, "  ! Repair limit input unavailable\n    Resume with: orpheus task run "+id+"\n")
	assert.NotContains(t, nonInteractiveStderr, "⏸ Review paused")
	assert.NotContains(t, nonInteractiveStderr, "⏸ Repair limit decision paused")
	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }

	beforeStop, _ := f.loadFinalTask(id)
	for _, stopCase := range []struct {
		name string
		err  error
		want string
	}{
		{
			name: "browser cancellation with uncanceled command context",
			err:  context.Canceled,
			want: "  ! Repair limit decision canceled\n    Resume with: orpheus task run " + id + "\n",
		},
		{
			name: "manual input unavailable",
			err:  review.ErrManualInputUnavailable,
			want: "  ! Repair limit input unavailable\n    Resume with: orpheus task run " + id + "\n",
		},
	} {
		t.Run(stopCase.name, func(t *testing.T) {
			f.options.Dependencies.Terminal.AssessReview = func(io.Reader, review.ManualStepPrompt) (review.ManualResult, error) {
				return review.ManualResult{}, stopCase.err
			}
			t.Cleanup(func() { f.options.Dependencies.Terminal.AssessReview = scriptedAssessment })
			_, stopStderr, err := f.runError("", "task", "run", id)
			require.NoError(t, err, "stderr: %s", stopStderr)
			assert.Contains(t, stopStderr, stopCase.want)
			assert.NotContains(t, stopStderr, "⏸ Repair limit decision paused")
			assert.NotContains(t, stopStderr, "⏸ Review paused")

			afterStop, err := f.taskStore.Load("alpha", id)
			require.NoError(t, err)
			assert.Equal(t, beforeStop, afterStop, "repair-limit cancellation or input loss must preserve persisted state")

			inspection, inspectStderr, err := f.runError("", "task", "show", "workflow", id, "--json")
			require.NoError(t, err, "stderr: %s", inspectStderr)
			assert.Empty(t, inspectStderr)
			var view workflowInspection
			require.NoError(t, json.Unmarshal([]byte(inspection), &view))
			assert.Equal(t, "resume_review", view.Next.Action)
		})
	}

	_, handoffStderr := f.run("to_manual\np\n", "task", "run", id)
	assert.Contains(t, handoffStderr, "  ! Selected manual review\n  ! Skipped: postflight\n")
	assert.NotContains(t, handoffStderr, "No approval")
	paused, _ := f.loadFinalTask(id)
	assertWaitingForManualReview(t, paused)
	require.Len(t, paused.Reviews, 2)
	handoff := paused.Reviews[1]
	assert.Equal(t, "standard", handoff.Pipeline)
	require.NotNil(t, handoff.AgentHandoff)
	assert.Equal(t, []taskstate.SkippedReviewStep{{Slot: 1, Name: "postflight", Kind: work.ReviewCheck}}, handoff.AgentHandoff.Skipped)
	requirePendingManualReview(t, inspectTaskRunWorkflow(t, f, id))
	f.run("p\n", "task", "run", id)
	afterPause, _ := f.loadFinalTask(id)
	assert.Equal(t, paused.Work, afterPause.Work, "unanswered fallback is retained verbatim")

	f.configureReviewPipeline("unrelated", []review.Step{{Kind: review.KindManual, Name: "different"}})
	_, builtinStderr := f.run("a\n", "task", "run", id)
	assert.Contains(t, builtinStderr, "    ✓ Approved\n    ! Skipped: postflight\n")
	assert.NotContains(t, builtinStderr, "✓ Approved (")
	assert.NotContains(t, builtinStderr, "Threads:")
	assert.NotContains(t, builtinStderr, "Submitted manual review")
	waivedIdx := strings.Index(builtinStderr, "\n  ✓ R1 passed review with waivers\n")
	pubIdx := strings.Index(builtinStderr, "\n◆ PUBLICATION\n")
	require.NotEqual(t, -1, waivedIdx)
	require.NotEqual(t, -1, pubIdx)
	assert.Less(t, waivedIdx, pubIdx)
	finished, _ := f.loadFinalTask(id)
	require.Len(t, finished.Reviews, 2)
	attempt := finished.Reviews[1]
	assert.Equal(t, work.ReviewPassedWithWaivers, attempt.Outcome)
	assert.Equal(t, work.StepOverridden, attempt.Steps[0].Outcome)
	assert.Equal(t, work.VerdictSendBack, attempt.Steps[0].Verdict.Decision)
	assert.Equal(t, "Retain this saved thread unchanged.", readThreadFixture(t, f, id).Comments[0].Body)
	assert.Len(t, f.agent.launches, 4)
	assertPRDelivered(t, finished)
}

// The previous writer recorded a budget stop without the new handoff field.
// Seed that wire shape directly so the current writer cannot mask a read regression.
func seedCapStopWithoutHandoff(t *testing.T, f *taskWorkflowFixture, id string) {
	t.Helper()
	path := filepath.Join("repos", "alpha", "tasks", id+".yaml")
	var record struct {
		FormatVersion int `yaml:"format_version"`
		State         struct {
			Version   int `yaml:"version"`
			Workflows []struct {
				Phases []struct {
					Kind  string         `yaml:"kind"`
					Value map[string]any `yaml:"value"`
				} `yaml:"phases"`
				Other map[string]any `yaml:",inline"`
			} `yaml:"workflows"`
			Other map[string]any `yaml:",inline"`
		} `yaml:"state"`
	}
	require.NoError(t, f.paths.ReadDataYAML(path, &record))
	record.FormatVersion = 4
	record.State.Version++
	require.Len(t, record.State.Workflows, 1)
	phases := record.State.Workflows[0].Phases
	for _, phase := range phases {
		if phase.Kind == "review" {
			delete(phase.Value, "agent_handoff")
		}
	}
	last := phases[len(phases)-1]
	require.Equal(t, "review", last.Kind)
	last.Value["repair_budget_stops"] = []map[string]any{{"at": time.Now().UTC(), "used": 1, "maximum": 1}}
	require.NoError(t, f.paths.WriteDataYAML(path, record))
}
