//go:build integration

package cli_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRepeatedAutomatedPausePreservesDecisionTarget(t *testing.T) {
	for _, kind := range []string{"check", "agent_review"} {
		for _, action := range []string{"keep", "downgrade", "waive", "restart"} {
			t.Run(kind+"/"+action, func(t *testing.T) {
				var fixture *taskWorkflowFixture
				var script *reviewCommandScript
				var taskID string
				var implementerLaunches int
				if kind == "check" {
					fixture = newCommandWorkflow(t).withTaskRunner()
					taskID, _ = fixture.withCapturedImplementation()
					script = fixture.withReviewCommands()
					implementerLaunches = 1
				} else {
					taskID = "op-resume"
					legacy := newReviewWorkflowFixture(t, taskID, "Resume review", "Continue the existing decision.")
					fixture, script = legacy.taskWorkflowFixture, legacy.reviewCommandScript
					results := []semanticAgentOutcome{{findings: []taskstate.ReviewFinding{aBlockingFinding()}}}
					if action == "restart" {
						results = append(results, semanticAgentOutcome{})
					}
					legacy.reviewers(results...)
				}
				first := script.check("first", checkResult{})
				pending := map[string]any{"name": "pending", "kind": kind}
				if kind == "check" {
					results := []checkResult{{code: 7}}
					if action == "restart" {
						results = append(results, checkResult{})
					}
					pending["command"] = script.check("pending", results...)
				}
				last := "must-not-run"
				if action != "keep" {
					last = script.check("last", checkResult{})
				}
				fixture.pipelines("standard", map[string][]map[string]any{"standard": {
					{"kind": "check", "name": "first", "command": first}, pending,
					{"kind": "check", "name": "last", "command": last},
				}})
				fixture.budget(1)
				fixture.run("p\n", "task", "run", taskID)
				paused := loadLatestReview(t, fixture, taskID)
				require.Equal(t, taskstate.ReviewStatusWaitingForAutomatedDecision, paused.Status)
				require.Len(t, paused.Findings, 1)
				require.Len(t, paused.Steps, 2)

				_, stderr := fixture.run("p\n", "task", "run", taskID)

				assert.Contains(t, stderr, "Resuming review attempt 1 at automated blocker decision for step \"pending\".")
				assert.Contains(t, stderr, paused.Findings[0].Title)
				pausedAgain := loadLatestReview(t, fixture, taskID)
				assert.Equal(t, paused, pausedAgain, "pausing the same decision must retain its execution and findings")
				inputs := map[string]string{"keep": "k\n", "downgrade": "d\nNot blocking.\n", "waive": "w\nAccepted risk.\n", "restart": "r\n"}

				fixture.run(inputs[action], "task", "run", taskID)

				latest := loadLatestReview(t, fixture, taskID)
				assert.Equal(t, paused.Attempt, latest.Attempt)
				assert.Equal(t, paused.StartedAt, latest.StartedAt)
				assert.Equal(t, paused.Steps[0], latest.Steps[0], "earlier step must not rerun")
				wantChecks := []string{"first"}
				wantReviews := 0
				if kind == "check" {
					wantChecks = append(wantChecks, "pending")
					if action == "restart" {
						wantChecks = append(wantChecks, "pending")
					}
				} else {
					wantReviews = 1
					if action == "restart" {
						wantReviews++
					}
				}
				if action == "keep" {
					assert.Equal(t, taskstate.ReviewStatusBlocked, latest.Status)
					assert.True(t, latest.AutomatedBlockerDecisionKept)
					require.Len(t, latest.Findings, 1)
					assert.Equal(t, paused.Findings[0].Address, latest.Findings[0].Address)
					assert.Equal(t, paused.Findings[0].Title, latest.Findings[0].Title)
					indexes, eligible := taskstate.UntargetedBlockingFindingIndexesForFollowUp(latest)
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
				assert.Len(t, fixture.agent.launches, implementerLaunches+wantReviews)
			})
		}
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

	state, err = stateStore.Load("alpha", taskID)
	must.NoError(err)
	pausedAgain, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(paused.Attempt, pausedAgain.Attempt)
	is.Equal(taskstate.ReviewStatusWaitingForAutomatedDecision, pausedAgain.Status)
	must.Len(pausedAgain.Steps, 3)
	must.Len(pausedAgain.Findings, 2)
	is.True(pausedAgain.Findings[0].Superseded)

	finalStdout, finalStderr := fixture.run("w\nAccepted for this task.\n", "task", "run", taskID)
	is.Contains(finalStdout, "Review passed for "+taskID)
	is.Contains(finalStderr, "Resuming review attempt 1 at automated blocker decision for step \"blocked\".")
	is.Contains(finalStderr, "Finding 1:")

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
}
