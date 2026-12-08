//go:build integration

package cli_test

import (
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestIntegrationWorkflowTaskReviewApprovalRecordsPassedAttemptWithoutPublishing(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()

	fixture.run("q\n", "task", "run", taskID)
	fixture.pipelines("default", map[string][]map[string]any{"default": {{"kind": "check", "name": "unrelated", "command": "must-not-run"}}})

	stdout, stderr := fixture.run("x\na\n", "task", "run", taskID)

	is.Contains(stderr, taskID+" - An open task")
	is.Contains(stderr, "● LATEST COMPLETION\nfeat: add search filters")
	is.Contains(stderr, "LOCAL COMMIT BODY\nFilter search results by repository.")
	is.Contains(stderr, "TECHNICAL EXPLANATION\nApply the repository filter before paginating results.")
	is.NotContains(stderr, "Original completion:")
	is.NotContains(stderr, "Latest fix completion:")
	is.Contains(stderr, "≡ GIT STATUS --SHORT")
	is.Contains(stderr, "(clean)")
	is.NotContains(stderr, "git diff --stat:")
	is.Contains(stderr, "-- STEP: local-review (manual)")
	is.Contains(stderr, "Review action [a=approve, b=block, v=advisory, t=task, q=pause]")
	is.Contains(stderr, "Choose approve, block, advisory, task, or pause.")
	is.Contains(stdout, "Review passed for "+taskID)

	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.Equal("default", latest.Pipeline)
	must.Len(latest.Steps, 1)
	is.Equal("local-review", latest.Steps[0].Name)
	is.Empty(latest.Findings)
	assertUnconsentedPublication(t, state)
	_, task := fixture.loadFinalTask(taskID)
	is.Equal(taskmodel.StatusInProgress, task.Status)
	is.False(task.OrpheusMetadata().HasPRURL)
}

func TestIntegrationWorkflowTaskReviewBlockingFindingBlocksWithoutFinalizing(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	headBefore := checkout.head

	fixture.repairExitsWithoutCompletion()

	input := strings.Join([]string{
		"b",
		"Bug",
		"Must fix",
		"Patch it",
		"v",
		"Nit",
		"Small cleanup remains",
		"Consider later",
		"t",
		"Follow-up",
		"Extract helper later",
		"Track separately",
		"Create helper extraction task",
		"Extract the helper in a focused follow-up.",
		"Helper extraction has acceptance tests.",
		"f",
		"",
	}, "\n")
	stdout, stderr := fixture.run(input, "task", "run", taskID)

	is.Empty(stdout)
	is.Contains(stderr, "Review action [f=finish/block, b=block, v=advisory, t=task, q=pause]")
	is.Contains(stderr, "Review blocked for "+taskID+".")
	is.Equal(headBefore, checkout.head)
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusBlocked, latest.Status)
	must.Len(latest.Findings, 3)
	is.Equal(taskstate.FindingTypeBlocking, latest.Findings[0].Type)
	is.Equal(taskstate.FindingTypeAdvisory, latest.Findings[1].Type)
	is.Equal(taskstate.FindingTypeSeparateTask, latest.Findings[2].Type)
	is.Empty(taskstate.FinalizationFacts(state).Commit)
}

func TestIntegrationWorkflowTaskReviewAdvisoryAndSeparateTaskFindingsDoNotBlockApproval(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()

	input := strings.Join([]string{
		"v",
		"Nit",
		"Small cleanup remains",
		"Consider later",
		"t",
		"Follow-up",
		"Extract helper later",
		"Track separately",
		"Create helper extraction task",
		"Extract the helper in a focused follow-up.",
		"Helper extraction has acceptance tests.",
		"a",
		"n",
		"",
	}, "\n")
	stdout, stderr := fixture.run(input, "task", "run", taskID)

	is.Contains(stdout, "Review passed for "+taskID)
	is.Contains(stderr, "Finding title:")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	must.Len(latest.Findings, 2)
	is.Equal(taskstate.FindingTypeAdvisory, latest.Findings[0].Type)
	is.Equal(taskstate.FindingTypeSeparateTask, latest.Findings[1].Type)
	is.Empty(latest.Findings[1].CreatedTaskID)
	is.Nil(latest.Findings[1].CreatedTaskAt)
}

func TestIntegrationWorkflowTaskReviewManualInterruptionDiscardsDraftAndPreservesRecordedFindings(t *testing.T) {
	for _, ending := range []string{"EOF", "pause"} {
		t.Run(ending, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true})
			fixture.run("q\n", "task", "run", taskID)
			waiting, _ := fixture.loadFinalTask(taskID)
			current, ok := taskstate.LatestReview(waiting)
			require.True(t, ok)
			owner := current.Steps[len(current.Steps)-1].Address
			// The CLI normally submits manual findings with the assessment. Supply
			// a previously recorded note on an otherwise undecided assessment.
			_, err := seedFixtureManualFinding(fixture.paths, owner, work.Finding{Classification: work.FindingAdvisory, Title: "Recorded note", Description: "Saved before this editing session", SuggestedAction: "Consider the boundary"})
			require.NoError(t, err)
			recorded, _ := fixture.loadFinalTask(taskID)
			prior := recorded.Reviews[0].Findings[0]
			assert.Equal(t, "Saved before this editing session", prior.Description)
			assert.Equal(t, "Consider the boundary", prior.SuggestedAction)
			input := "v\nUnsubmitted note\nDraft description\nConsider later\nb\nUnsubmitted blocker\nFix before submission\nAddress this\n"
			if ending == "pause" {
				input += "q\n"
			}
			_, stderr := fixture.run(input, "task", "run", taskID)
			if ending == "EOF" {
				assert.Contains(t, stderr, "manual review input is unavailable")
			} else {
				assert.Contains(t, stderr, "Review paused")
			}
			paused, _ := fixture.loadFinalTask(taskID)
			latest, ok := taskstate.LatestReview(paused)
			require.True(t, ok)
			assert.Equal(t, taskstate.ReviewStatusWaitingForManual, latest.Status)
			require.Len(t, latest.Findings, 1)
			assert.Equal(t, prior, latest.Findings[0])
			assert.True(t, owner.Equal(latest.Steps[len(latest.Steps)-1].Address))

			_, stderr = fixture.run("b\nSubmitted blocker\nFix the submitted issue\nAddress it\nf\n", "task", "run", taskID)
			assert.Contains(t, stderr, "Recorded note")
			assert.NotContains(t, stderr, "Unsubmitted note")
			assert.NotContains(t, stderr, "Unsubmitted blocker")
			final, item := fixture.loadFinalTask(taskID)
			latest, ok = taskstate.LatestReview(final)
			require.True(t, ok)
			assert.Equal(t, current.Attempt, latest.Attempt)
			assert.Equal(t, taskstate.ReviewStatusBlocked, latest.Status)
			require.Len(t, latest.Findings, 2)
			assert.Equal(t, prior, latest.Findings[0])
			assert.Equal(t, "Submitted blocker", latest.Findings[1].Title)
			assertTaskNotPublished(t, final, item)
		})
	}
}

func TestIntegrationWorkflowTaskReviewResumesManualWaitingAttempt(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	check := fixture.withReviewCommands().check("lint", checkResult{stdout: "lint ran\n"})
	fixture.pipelines("standard", map[string][]map[string]any{
		"standard": {
			{"kind": "check", "name": "lint", "command": check},
			{"kind": "manual", "name": "inspect"},
		},
	})
	fixture.run("q\n", "task", "run", taskID)
	paused := loadLatestReview(t, fixture, taskID)
	must.Equal(taskstate.ReviewStatusWaitingForManual, paused.Status)

	stdout, stderr := fixture.run("a\n", "task", "run", taskID)

	is.Contains(stdout, "Review passed for "+taskID)
	is.Contains(stderr, "Resuming review attempt 1 at manual step \"inspect\".")
	is.Contains(stderr, "-- STEP: inspect (manual)")
	is.NotContains(stdout, "lint ran")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(paused.Attempt, latest.Attempt)
	is.Equal(taskstate.ReviewStatusPassed, latest.Status)
	is.Equal(paused.Steps[0], latest.Steps[0])
	is.Equal(paused.Steps[1].Address, latest.Steps[1].Address)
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
	is.ErrorContains(err, "--pipeline cannot affect the selected workflow path")
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusWaitingForManual, latest.Status)
	is.Equal("standard", latest.Pipeline)
	is.Equal("inspect", latest.Step)
	is.Equal(paused, latest)
}
