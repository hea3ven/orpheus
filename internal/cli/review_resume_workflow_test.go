//go:build integration

package cli_test

import (
	"strings"
	"testing"
	"time"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRepeatedCheckDecisionPausePreservesTarget(t *testing.T) {
	for _, action := range []string{"keep", "downgrade", "waive", "restart"} {
		t.Run(action, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			script := fixture.withReviewCommands()
			first := script.check("first", checkResult{})
			results := []checkResult{{code: 7}}
			if action == "restart" {
				results = append(results, checkResult{})
			}
			pending := map[string]any{"name": "pending", "kind": "check", "command": script.check("pending", results...)}
			last := "must-not-run"
			if action != "keep" {
				last = script.check("last", checkResult{})
			}
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {
				{"kind": "check", "name": "first", "command": first}, pending,
				{"kind": "check", "name": "last", "command": last},
			}})
			if action == "keep" {
				fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true})
			}
			_, firstStderr := fixture.run("p\n", "task", "run", taskID)
			assert.Contains(t, firstStderr, "    ✗ Failed with exit code 7 (")
			assert.Contains(t, firstStderr, "    ⏸ Decision paused\n      Resume with: orpheus task run "+taskID+"\n")
			paused := loadLatestReview(t, fixture, taskID)
			require.Equal(t, taskstate.ReviewStatusWaitingForAutomatedDecision, paused.Status)
			require.Len(t, paused.Findings, 1)
			require.Len(t, paused.Steps, 2)

			_, stderr := fixture.run("p\n", "task", "run", taskID)

			assert.Contains(t, stderr, "Resuming review attempt 1 at automated blocker decision for step \"pending\".")
			assert.Contains(t, stderr, paused.Findings[0].Title)
			assert.Contains(t, stderr, "  Failed check: pending (exit code 7)\n")
			assert.Contains(t, stderr, "  ⏸ Decision paused\n    Resume with: orpheus task run "+taskID+"\n")
			assert.Empty(t, extractStepHeadings(stderr))
			assert.NotContains(t, stderr, "Failed with exit code")
			assert.NotContains(t, stderr, "✓ Passed")
			pausedAgain := loadLatestReview(t, fixture, taskID)
			assert.Equal(t, paused, pausedAgain, "pausing the same decision must retain its execution and findings")
			inputs := map[string]string{"keep": "k\n", "downgrade": "d\nNot blocking.\n", "waive": "w\nAccepted risk.\n", "restart": "r\n"}

			_, thirdStderr := fixture.run(inputs[action], "task", "run", taskID)
			assert.Contains(t, thirdStderr, "  Failed check: pending (exit code 7)\n")
			switch action {
			case "keep":
				assert.Contains(t, thirdStderr, "  ✗ Finding 1 kept as blocker\n")
				assert.NotContains(t, thirdStderr, "✓ Passed")
			case "downgrade":
				assert.Contains(t, thirdStderr, "  ! Finding 1 downgraded to advisory: Not blocking.\n")
				assert.Equal(t, 1, strings.Count(thirdStderr, "Not blocking."))
				lastIdx := strings.Index(thirdStderr, "  ◇ 3/3 · last · check\n")
				require.NotEqual(t, -1, lastIdx)
				assert.NotContains(t, thirdStderr[:lastIdx], "✓ Passed")
				waivedIdx := strings.Index(thirdStderr, "\n  ✓ R1 passed review with waivers\n")
				pubIdx := strings.Index(thirdStderr, "\n◆ PUBLICATION\n")
				require.NotEqual(t, -1, waivedIdx)
				require.NotEqual(t, -1, pubIdx)
				assert.Less(t, lastIdx, waivedIdx)
				assert.Less(t, waivedIdx, pubIdx)
			case "waive":
				assert.Contains(t, thirdStderr, "  ! Finding 1 waived: Accepted risk.\n")
				assert.Equal(t, 1, strings.Count(thirdStderr, "Accepted risk."))
				lastIdx := strings.Index(thirdStderr, "  ◇ 3/3 · last · check\n")
				require.NotEqual(t, -1, lastIdx)
				assert.NotContains(t, thirdStderr[:lastIdx], "✓ Passed")
				waivedIdx := strings.Index(thirdStderr, "\n  ✓ R1 passed review with waivers\n")
				pubIdx := strings.Index(thirdStderr, "\n◆ PUBLICATION\n")
				require.NotEqual(t, -1, waivedIdx)
				require.NotEqual(t, -1, pubIdx)
				assert.Less(t, lastIdx, waivedIdx)
				assert.Less(t, waivedIdx, pubIdx)
			case "restart":
				retryIdx := strings.Index(thirdStderr, "  ◇ 2/3 · pending · check · attempt 2\n")
				require.NotEqual(t, -1, retryIdx)
				beforeRetry := strings.ToLower(thirdStderr[:retryIdx])
				for _, forbidden := range []string{"kept as blocker", "waived:", "downgraded to advisory:", "decision paused", "decision input unavailable", "decision canceled", "✓ passed"} {
					assert.NotContains(t, beforeRetry, forbidden)
				}
				assert.NotContains(t, thirdStderr, "passed review with waivers", "a passing check retry must not report waivers")
			}

			latest := loadLatestReview(t, fixture, taskID)
			assert.Equal(t, paused.Attempt, latest.Attempt)
			assert.Equal(t, paused.StartedAt, latest.StartedAt)
			assert.Equal(t, paused.Steps[0], latest.Steps[0], "earlier step must not rerun")
			wantChecks := []string{"first", "pending"}
			if action == "restart" {
				wantChecks = append(wantChecks, "pending")
			}
			if action == "keep" {
				assert.Equal(t, taskstate.ReviewStatusBlocked, latest.Status)
				assert.True(t, latest.AutomatedBlockerDecisionKept)
				require.Len(t, latest.Findings, 1)
				assert.Equal(t, paused.Findings[0].Address, latest.Findings[0].Address)
				assert.Equal(t, paused.Findings[0].Title, latest.Findings[0].Title)
				current, _ := fixture.loadFinalTask(taskID)
				indexes, eligible := taskstate.UntargetedBlockingFindingIndexesForFollowUpInState(current, latest)
				assert.True(t, eligible)
				assert.Equal(t, []int{0}, indexes)
				assert.Equal(t, paused.Steps[1], latest.Steps[1], "keeping a finding cannot rewrite the native failure or reporting execution")
			} else {
				assert.Equal(t, taskstate.ReviewStatusPassed, latest.Status)
				wantChecks = append(wantChecks, "last")
			}
			switch action {
			case "downgrade":
				require.Len(t, latest.Findings, 1)
				assert.Equal(t, taskstate.FindingTypeAdvisory, latest.Findings[0].Type)
				assert.Equal(t, "Not blocking.", latest.Findings[0].DowngradeReason)
			case "waive":
				require.Len(t, latest.Findings, 1)
				assert.Equal(t, "Accepted risk.", latest.Findings[0].Waiver)
			case "restart":
				require.Len(t, latest.Steps, 4)
				assert.Equal(t, "pending", latest.Steps[1].Name)
				assert.Equal(t, "pending", latest.Steps[2].Name)
				require.Len(t, latest.Findings, 1)
				assert.True(t, latest.Findings[0].Superseded)
				assert.Equal(t, paused.Findings[0].Address, latest.Findings[0].Address)
			}
			assert.Equal(t, wantChecks, script.checkCalls)
			wantLaunches := 1
			if action == "keep" {
				wantLaunches++
			}
			assert.Len(t, fixture.agent.launches, wantLaunches)
		})
	}
}

func TestIntegrationWorkflowTaskRunResumesPausedAutomatedBlockerDecision(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	script := fixture.withReviewCommands()
	first := script.check("first", checkResult{})
	blocked := script.check("blocked", checkResult{code: 7}, checkResult{code: 7})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "first", "command": first}, {"kind": "check", "name": "blocked", "command": blocked}}})
	firstStdout, firstStderr := fixture.run("p\n", "task", "run", taskID)
	is.Empty(firstStdout)
	is.Contains(firstStderr, "Automated blocker decisions for "+taskID+" are paused; resume with `orpheus task run "+taskID+"`.")

	stateStore := fixture.taskStore
	state, err := stateStore.Load("alpha", taskID)
	must.NoError(err)
	paused, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusWaitingForAutomatedDecision, paused.Status)
	must.Len(paused.Steps, 2)
	must.Len(paused.Findings, 1)

	secondStdout, secondStderr := fixture.run("r\np\n", "task", "run", taskID)
	is.Empty(secondStdout)
	is.Contains(secondStderr, "Resuming review attempt 1 at automated blocker decision for step \"blocked\".")
	is.Contains(secondStderr, "Finding 1:")
	is.Contains(secondStderr, "Decision for finding 1 [k=keep, d=downgrade advisory, w=waive/cancel, r=restart step, p=pause]:")
	is.Contains(secondStderr, "Automated blocker decisions for "+taskID+" are paused; resume with `orpheus task run "+taskID+"`.")
	retryIdx := strings.Index(secondStderr, "  ◇ 2/2 · blocked · check · attempt 2\n")
	must.NotEqual(-1, retryIdx)
	beforeRetry := strings.ToLower(secondStderr[:retryIdx])
	for _, forbidden := range []string{"kept as blocker", "waived:", "downgraded to advisory:", "decision paused", "decision input unavailable", "decision canceled", "✓ passed"} {
		is.NotContains(beforeRetry, forbidden)
	}
	is.Contains(secondStderr[retryIdx:], "    ✗ Failed with exit code 7 (")
	is.Contains(secondStderr[retryIdx:], "    ⏸ Decision paused\n      Resume with: orpheus task run "+taskID+"\n")

	state, err = stateStore.Load("alpha", taskID)
	must.NoError(err)
	pausedAgain, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(paused.Attempt, pausedAgain.Attempt)
	is.Equal(taskstate.ReviewStatusWaitingForAutomatedDecision, pausedAgain.Status)
	must.Len(pausedAgain.Steps, 3)
	must.Len(pausedAgain.Findings, 2)
	is.True(pausedAgain.Findings[0].Superseded)

	exit := state.Work.ActiveWorkflow().Phases[pausedAgain.Address.Phase].(*work.ReviewPhase).Steps[2].(*work.CheckStep).Result.FinishedAt
	waiting := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1")
	is.Equal("waiting_for_automated_decision", waiting["status"])
	is.Equal(exit.UTC().Format(time.RFC3339Nano), waiting["last_result_observed_at"])
	is.NotContains(waiting, "finished_at")
	is.Nil(pausedAgain.FinishedAt, "a recorded result does not finish a paused attempt")

	finalStdout, finalStderr := fixture.run("w\nAccepted for this task.\n", "task", "run", taskID)
	is.Contains(finalStdout, "Review passed for "+taskID)
	is.Contains(finalStderr, "Resuming review attempt 1 at automated blocker decision for step \"blocked\".")
	is.Contains(finalStderr, "Finding 1:")
	is.Contains(finalStderr, "  Failed check: blocked (exit code 7)\n")
	is.Contains(finalStderr, "  ! Finding 1 waived: Accepted for this task.\n")
	is.NotContains(finalStderr, "Finding 2 waived", "receipt must use authoritative finding number after superseded retry")
	is.Equal(1, strings.Count(finalStderr, "Accepted for this task."))
	is.NotContains(finalStderr, "✓ Passed")
	waivedIdx := strings.Index(finalStderr, "  ✓ R1 passed review with waivers\n")
	pubIdx := strings.Index(finalStderr, "\n◆ PUBLICATION\n")
	must.NotEqual(-1, waivedIdx)
	must.NotEqual(-1, pubIdx)
	is.Less(waivedIdx, pubIdx)
	is.Empty(extractStepHeadings(finalStderr))

	state, err = stateStore.Load("alpha", taskID)
	must.NoError(err)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(paused.Attempt, latest.Attempt)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	must.Len(latest.Steps, 3)
	is.Equal(paused.Steps[1], latest.Steps[1], "restart keeps the original failed attempt as audit history")
	must.Len(latest.Findings, 2)
	is.True(latest.Findings[0].Superseded)
	is.Equal("Accepted for this task.", latest.Findings[1].Waiver)
	is.Equal([]string{"first", "blocked", "blocked"}, script.checkCalls)

	waiver := latest.Findings[1].Decision.(*work.WaivedFinding)
	must.True(exit.Before(waiver.At), "the waiver was recorded after the check exited")

	attempt := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1")
	is.Equal("passed_with_waivers", attempt["outcome"])
	is.NotContains(attempt, "finished_at")
	is.Equal(exit.UTC().Format(time.RFC3339Nano), attempt["last_result_observed_at"])
	attemptText, _ := fixture.run("", "task", "show", "review", taskID, "1")
	is.Contains(attemptText, "Last result observed: "+exit.UTC().Format(time.RFC3339))
	is.NotContains(attemptText, "Finished:")
	step := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1", "--step", "3")
	is.JSONEq(`{"kind":"exited","exit_code":7,"finished_at":"`+exit.UTC().Format(time.RFC3339Nano)+`"}`, reviewInspectionJSON(t, step["result"]))
}

func TestIntegrationWorkflowExternallyAnsweredReviewDecisionsReportOnlyExceptionalOutcomes(t *testing.T) {
	applyExternalAnswer := func(t *testing.T, f *taskWorkflowFixture, taskID string, answer review.Answer) {
		t.Helper()
		store := workstate.NewStore(f.paths)
		current, err := store.Load("alpha", taskID)
		require.NoError(t, err)
		pending, err := review.PendingDecision(current)
		require.NoError(t, err)
		require.NotNil(t, pending)
		repo := f.loadFinalRegistry().Repos[0]
		assessments := review.Assessments{
			Paths: f.paths,
			Repository: taskmodel.Repository{
				ID:            repo.ID,
				Name:          repo.Name,
				Path:          repo.Path,
				DefaultBranch: repo.DefaultBranch,
			},
			Git: f.options.Dependencies.ReviewCandidateGit,
		}
		op, err := assessments.Respond(current, pending.ID, answer)
		require.NoError(t, err)
		runner := phaseexec.Runner{Paths: f.paths, Store: store, RepositoryID: "alpha", TaskID: taskID}
		_, err = runner.Execute(t.Context(), current, op)
		require.NoError(t, err)
	}

	t.Run("externally waived check reports pass with waivers before publication without repeating reason", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID, _ := f.withCapturedImplementation()
		script := f.withReviewCommands()
		f.pipelines("standard", map[string][]map[string]any{
			"standard": {{"kind": "check", "name": "unit", "command": script.check("unit", checkResult{code: 7})}},
		})
		f.run("p\n", "task", "run", taskID)

		store := workstate.NewStore(f.paths)
		current, err := store.Load("alpha", taskID)
		require.NoError(t, err)
		pending, err := review.PendingDecision(current)
		require.NoError(t, err)
		require.NotNil(t, pending)
		applyExternalAnswer(t, f, taskID, review.FindingsAnswer{
			Decisions: []review.FindingDecision{{
				Ref:    pending.Findings[0].Ref,
				Action: review.DecisionWaive,
				Reason: "External waiver rationale",
			}},
		})

		_, stderr := f.run("", "task", "run", taskID)
		assert.Empty(t, extractStepHeadings(stderr))
		waivedIdx := strings.Index(stderr, "\n  ✓ R1 passed review with waivers\n")
		pubIdx := strings.Index(stderr, "\n◆ PUBLICATION\n")
		require.NotEqual(t, -1, waivedIdx)
		require.NotEqual(t, -1, pubIdx)
		assert.Less(t, waivedIdx, pubIdx)
		assert.NotContains(t, stderr, "External waiver rationale")

		final, _ := f.loadFinalTask(taskID)
		assertPRDelivered(t, final)
	})

	t.Run("externally approved manual review proceeds to publication without redundant summary", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID, _ := f.withCapturedImplementation()
		f.pipelines("standard", map[string][]map[string]any{
			"standard": {{"kind": "manual", "name": "approval"}},
		})
		f.run("q\n", "task", "run", taskID)
		applyExternalAnswer(t, f, taskID, review.ManualSubmission{Decision: review.ManualApprove})

		_, stderr := f.run("", "task", "run", taskID)
		assert.Empty(t, extractStepHeadings(stderr))
		assert.Contains(t, stderr, "◆ REVIEW · resumed\n  Pipeline: standard\n  Full task: base → R1 (")
		assert.Contains(t, stderr, "\n◆ PUBLICATION\n")
		assert.NotContains(t, stderr, "passed review")

		final, _ := f.loadFinalTask(taskID)
		assertPRDelivered(t, final)
	})

	t.Run("externally kept blocker admits repair without redundant summary", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID, _ := f.withCapturedImplementation()
		script := f.withReviewCommands()
		f.pipelines("standard", map[string][]map[string]any{
			"standard": {{"kind": "check", "name": "unit", "command": script.check("unit", checkResult{code: 7})}},
		})
		f.run("p\n", "task", "run", taskID)

		store := workstate.NewStore(f.paths)
		current, err := store.Load("alpha", taskID)
		require.NoError(t, err)
		pending, err := review.PendingDecision(current)
		require.NoError(t, err)
		require.NotNil(t, pending)
		applyExternalAnswer(t, f, taskID, review.FindingsAnswer{
			Decisions: []review.FindingDecision{{
				Ref:    pending.Findings[0].Ref,
				Action: review.DecisionKeep,
			}},
		})
		f.repairExitsWithoutCompletion()

		_, stderr := f.run("", "task", "run", taskID)
		assert.NotContains(t, stderr, "passed review")
		assert.NotContains(t, stderr, "Review blocked by remaining findings")
		assert.Contains(t, stderr, "◆ IMPLEMENTATION\n  Attempt: 2\n")
	})
}
