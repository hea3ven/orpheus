//go:build integration

package cli_test

import (
	"errors"
	"io"
	"path/filepath"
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
	f := newCommandWorkflow(t).withTaskRunner()
	id, _ := f.withCapturedImplementation()
	f.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "review"}, {"kind": "manual", "name": "inspect"}}})
	f.reviewers(semanticAgentOutcome{noVerdict: true, runCommands: func(opts cli.CommandOptions) error {
		opts.Dependencies.ReadAgentInputFile = func(string) ([]byte, error) { return []byte(" \n"), nil }
		_, err := agentSubcommand(opts, "agent", "thread", "open", "--body-file", "/fixture/report/blank.md")
		require.ErrorContains(t, err, "file is empty")
		return recordThreadFixture(opts, "Posted, but not a verdict.")
	}})
	_, _, err := f.runError("a\n", "task", "run", id)
	require.ErrorContains(t, err, "did not complete with a usable verdict")
	state, item := f.loadFinalTask(id)
	require.Len(t, state.Reviews, 1)
	attempt := state.Reviews[0]
	require.Len(t, attempt.Steps, 1)
	assert.Equal(t, taskstate.ReviewStatusFailed, attempt.Status)
	assert.Equal(t, taskstate.RunStatusSucceeded, attempt.Steps[0].Execution.Status)
	assert.Nil(t, attempt.Steps[0].Verdict)
	assert.Equal(t, "Posted, but not a verdict.", readThreadFixture(t, f, id).Comments[0].Body)
	assertTaskNotPublished(t, state, item)
}

func TestIntegrationWorkflowCappedAgentHandoffContinuesOnlyAfterTheNextManualStep(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout := f.withCapturedImplementation()
	startingCommit := checkout.head
	commands := f.withReviewCommands()
	commands.check("preflight", checkResult{}, checkResult{})
	commands.check("final-check", checkResult{code: 7})
	commands.hunkCommand("hunk", hunkCommandResult{}, hunkCommandResult{notes: []review.HunkNote{{Body: "Inspection note"}}})
	f.configureReviewPipeline("standard", []review.Step{
		{Kind: review.KindCheck, Name: "preflight", Command: "preflight"},
		{Kind: review.KindAgentReview, Name: "correctness"},
		{Kind: review.KindAgentReview, Name: "usability"},
		{Kind: review.KindCheck, Name: "middle-check", Command: "middle-check"},
		{Kind: review.KindManual, Name: "inspect", Command: "hunk", HunkNotes: true},
		{Kind: review.KindCheck, Name: "final-check", Command: "final-check"},
		{Kind: review.KindManual, Name: "sign-off"},
	})
	f.budget(1)
	f.reviewers(semanticAgentOutcome{verdict: "send-back", runCommands: func(opts cli.CommandOptions) error {
		return recordThreadFixture(opts, "Private reviewer concern.")
	}})
	repair := aRepairCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})

	_, stderr := f.run("y\np\n", "task", "run", id)
	assert.Contains(t, stderr, `reviewer "correctness" submitted Send back`)
	assert.Contains(t, stderr, `Skipped "usability" (agent_review)`)
	assert.Contains(t, stderr, `Skipped "middle-check" (check)`)
	paused, item := f.loadFinalTask(id)
	require.Len(t, paused.Runs, 2, "unchanged follow-up consumes the budget")
	require.NotNil(t, paused.Runs[1].Completion)
	assert.Equal(t, startingCommit, paused.Runs[1].Completion.Commit, "the completed follow-up reused the original commit")
	require.Len(t, paused.Reviews, 2)
	latest := paused.Reviews[1]
	assert.True(t, latest.AutonomousBudgetExhausted)
	require.Len(t, latest.Steps, 3, "skips are requirements, not executed steps")
	assert.Equal(t, "inspect", latest.Step)
	assert.Equal(t, work.StepChangesRequired, latest.Steps[1].Outcome, "pause is not an override")
	assert.Equal(t, work.StepPending, latest.Steps[2].Outcome)
	pending := requirePendingManualReview(t, inspectTaskRunWorkflow(t, f, id))
	assert.ElementsMatch(t, []string{"pause", "abort", "continue", "request_changes"}, pending.Responses)
	assert.Equal(t, []string{"preflight", "preflight"}, commands.checkCalls)
	assertTaskNotPublished(t, paused, item)

	f.options.Dependencies.Terminal.AssessReview = func(input io.Reader, prompt review.ManualStepPrompt) (review.ManualResult, error) {
		assert.Equal(t, "inspect", prompt.Step.Name)
		require.Len(t, prompt.HunkNotes, 1, "resume reopens the configured inspection")
		assert.Equal(t, "Inspection note", prompt.HunkNotes[0].Body)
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
	_, stderr, err := f.runError("y\nc\n", "task", "run", id)
	require.ErrorIs(t, err, reservationFault)
	assert.Contains(t, stderr, `Submitted manual review "inspect": Continue (reviewer send-back overridden)`)
	assert.Contains(t, stderr, `Skipped "usability" (agent_review)`)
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
	f.run("p\n", "task", "run", id)
	assert.Equal(t, []string{"hunk", "hunk"}, commands.hunkCalls, "resumption must not reopen the answered inspection")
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
	assert.Equal(t, "send-back", steps[1].(map[string]any)["verdict"].(map[string]any)["decision"])
	assert.JSONEq(t, `{"id":4,"requirement":6,"name":"final-check","kind":"check","command":"\"final-check\"","exit_code":7,"outcome":"failed","superseded":false}`,
		reviewInspectionJSON(t, steps[3]))

	inspection, _ := f.mustExecute("task", "show", "review", id, "2")
	assert.Contains(t, inspection, "usability (agent_review) · skipped (not run: autonomous follow-up limit)")
	assert.Contains(t, inspection, "middle-check (check) · skipped (not run: autonomous follow-up limit)")
	assert.Contains(t, inspection, "7: sign-off (manual)\n")
	assert.Contains(t, inspection, "Pending requirements: 7\n")

	fault := errors.New("repair reservation unavailable")
	f.rejectWorkWrite(id, fault, func(w *work.Workflow) bool {
		_, implementing := w.LastPhase().(*work.ImplementationPhase)
		return implementing
	})
	_, _, err = f.runError("k\n", "task", "run", id)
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
	f.run("p\n", "task", "run", id)
	paused, _ := f.loadFinalTask(id)
	require.Len(t, paused.Runs, 4, "the incomplete retry does not exhaust the second loop")
	require.Len(t, paused.Reviews, 3)
	assert.Nil(t, paused.Reviews[1].AgentHandoff)
	require.NotNil(t, paused.Reviews[2].AgentHandoff)

	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{}, semanticAgentOutcome{})
	f.run("b\na\n", "task", "run", id)
	finished, _ := f.loadFinalTask(id)
	require.Len(t, finished.Runs, 6, "manual Send back resets the streak and permits another autonomous loop")
	require.NotNil(t, finished.Runs[4].ReviewFollowUp)
	assert.Equal(t, 3, finished.Runs[4].ReviewFollowUp.ReviewAttempt)
	require.Len(t, finished.Reviews, 5)
	assert.Equal(t, work.StepChangesRequired, finished.Reviews[2].Steps[1].Outcome, "Send back does not override the original verdict")
	var stepNames []string
	for _, step := range finished.Reviews[4].Steps {
		stepNames = append(stepNames, step.Name)
	}
	assert.Equal(t, []string{"preflight", "correctness", "usability", "inspect", "suffix"}, stepNames, "the fresh pass runs previously skipped steps")
	assert.Nil(t, finished.Reviews[3].AgentHandoff)
	assert.Nil(t, finished.Reviews[4].AgentHandoff)
	assert.Equal(t, taskstate.ReviewStatusPassed, finished.Reviews[4].Status)
	assert.Equal(t, []string{"preflight", "preflight", "preflight", "preflight", "preflight", "suffix"}, commands.checkCalls)
	assertUnconsentedPublication(t, finished)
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
	_, _, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, fault)
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	seedFormat3CapStop(t, f, id)
	assert.Equal(t, "resume_review", inspectTaskRunWorkflow(t, f, id).Next.Action)

	f.run("p\n", "task", "run", id)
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
	f.run("c\n", "task", "run", id)
	finished, _ := f.loadFinalTask(id)
	require.Len(t, finished.Reviews, 2)
	attempt := finished.Reviews[1]
	assert.Equal(t, work.ReviewPassedWithWaivers, attempt.Outcome)
	assert.Equal(t, work.StepOverridden, attempt.Steps[0].Outcome)
	assert.Equal(t, work.VerdictSendBack, attempt.Steps[0].Verdict.Decision)
	assert.Equal(t, "Retain this saved thread unchanged.", readThreadFixture(t, f, id).Comments[0].Body)
	assert.Len(t, f.agent.launches, 4)
	assertUnconsentedPublication(t, finished)
}

// The previous writer recorded a budget stop without the new handoff field.
// Seed that wire shape directly so the current writer cannot mask a read regression.
func seedFormat3CapStop(t *testing.T, f *taskWorkflowFixture, id string) {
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
	record.FormatVersion = 3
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
