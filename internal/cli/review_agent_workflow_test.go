//go:build integration

package cli_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskReviewAgentReviewStepLaunchesReviewerAndPassesWithoutFindings(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.reviewers(semanticAgentOutcome{captureContext: true})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	stdout, stderr, err := fixture.runError("p\n", "task", "run", taskID)
	must.ErrorIs(err, review.ErrInteractionRequired)

	is.Contains(stdout, "Review passed for "+taskID)
	must.Len(fixture.agent.contexts, 2)
	is.Contains(fixture.agent.contexts[1], "- Task baseline: "+checkout.initial)
	must.Len(fixture.agent.launches, 2)
	launch := fixture.agent.launches[1]
	is.Equal(checkout.dir, launch.dir)
	is.Equal("review", launch.environment["ORPHEUS_AGENT_PURPOSE"])
	is.Equal("1", launch.environment["ORPHEUS_REVIEW_ATTEMPT"])
	is.Equal("ai-review", launch.environment["ORPHEUS_REVIEW_STEP"])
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
	assertUnconsentedPublication(t, state)
	pending := inspectTaskRunWorkflow(t, fixture, taskID)
	must.NotNil(pending.Pending)
	is.Equal("publication_consent", pending.Pending.Kind)
	for _, fact := range []string{"PUBLICATION", "PUBLICATION COMMIT", aCompletion().CommitSubject, "FLOW", "DESTINATION", "EFFECTS"} {
		is.Contains(stderr, fact)
	}
	_, item := fixture.loadFinalTask(taskID)
	is.Equal(taskmodel.StatusInProgress, item.Status)
	is.Empty(item.OrpheusMetadata().PRURL)
}

func TestIntegrationWorkflowTaskRunAIBlockersAtRepairLimitResumeManualAssessment(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	firstBlocker, remainingBlocker := aBlockingFinding(), aBlockingFinding()
	remainingBlocker.Title = "Handle empty repository names"
	fixture.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{firstBlocker}})
	repair := aRepairCompletion()
	fixture.agent.outcomes = append(fixture.agent.outcomes,
		semanticAgentOutcome{completion: &repair, editWorktree: func(string) error {
			checkout.write("filters.conf", "repaired\n")
			return nil
		}},
		semanticAgentOutcome{review: true, findings: []taskstate.ReviewFinding{remainingBlocker}},
	)
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
	fixture.budget(1)

	_, stderr := fixture.run("q\n", "task", "run", taskID)

	assert.NotContains(t, stderr, "Decision for finding")
	assert.Contains(t, stderr, "Manual assessment is required before another autonomous repair.")
	assert.Contains(t, stderr, remainingBlocker.Title)
	paused, item := fixture.loadFinalTask(taskID)
	require.Len(t, paused.Runs, 2, "the budget allows only one repair")
	require.Len(t, paused.Reviews, 2)
	latest := paused.Reviews[1]
	assert.Equal(t, taskstate.ReviewStatusWaitingForManual, latest.Status)
	require.Len(t, latest.Findings, 1)
	assert.Equal(t, taskstate.FindingTypeBlocking, latest.Findings[0].Type)
	assert.Zero(t, latest.Findings[0].TargetedByRunAttempt)
	require.Len(t, latest.Steps, 2)
	assert.True(t, latest.Steps[1].RepairAssessment)
	pending := inspectTaskRunWorkflow(t, fixture, taskID).Pending
	require.NotNil(t, pending)
	assert.Equal(t, "manual_review", pending.Kind)
	assert.ElementsMatch(t, []string{"pause", "abort", "request_changes"}, pending.Responses)
	assertTaskNotPublished(t, paused, item)

	_, stderr = fixture.run("q\n", "task", "run", taskID)

	assert.Contains(t, stderr, "Resuming review attempt 2 at manual step \"repair-assessment\".")
	assert.Contains(t, stderr, remainingBlocker.Title)
	assert.NotContains(t, stderr, "Decision for finding")
	resumed, _ := fixture.loadFinalTask(taskID)
	assert.Equal(t, paused.Work, resumed.Work, "resuming preserves the exact pending assessment")
	assert.Len(t, fixture.agent.launches, 4, "resuming must not rerun the reviewer or dispatch another repair")
}

func TestIntegrationWorkflowTaskReviewPromotesAgentReviewAdvisoryAndTargetsFollowUp(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{{Type: "advisory", Title: "Generated advisory", Description: "The review agent found a risky edge case.", SuggestedAction: "Handle the edge case before publishing."}, {Type: "advisory", Title: "Second generated advisory", Description: "The review agent found an issue that needs attention.", SuggestedAction: "Address it before publishing."}}})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}, {"kind": "manual", "name": "approval"}}})
	fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true})
	headBefore := checkout.head
	firstInput := strings.Join([]string{
		"p",
		"k",
		"p",
		"",
	}, "\n")
	firstStdout, firstStderr, err := fixture.runError(firstInput, "task", "run", taskID)
	must.NoError(err, "execute task run\nstderr: %s", firstStderr)

	is.Contains(firstStdout, "Recorded advisory review finding 1 for "+taskID+".")
	is.Contains(firstStdout, "Recorded advisory review finding 2 for "+taskID+".")
	is.Contains(firstStderr, "Promoted advisory finding 2 to blocking.")
	is.Contains(firstStderr, "Review for "+taskID+" is waiting for manual step \"approval\" because manual review input is unavailable.")
	waiting, _ := fixture.loadFinalTask(taskID)
	paused, ok := taskstate.LatestReview(waiting)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusWaitingForManual, paused.Status)
	must.Len(paused.Findings, 2)
	is.Equal(taskstate.FindingTypeAdvisory, paused.Findings[1].Type, "an unsubmitted promotion is discarded on EOF")

	input := strings.Join([]string{
		"p", "k", "p",
		"v",
		"Manual advisory",
		"The human reviewer added a non-blocking note.",
		"Keep this in mind later.",
		"f",
		"",
	}, "\n")
	stdout, stderr := fixture.run(input, "task", "run", taskID)

	is.Empty(stdout)
	priorStart := strings.Index(firstStderr, "▲ PRIOR UNRESOLVED ADVISORIES")
	must.NotEqual(-1, priorStart)
	menuStart := strings.Index(firstStderr[priorStart:], "Review action [")
	must.NotEqual(-1, menuStart)
	priorSummary := firstStderr[priorStart : priorStart+menuStart]
	is.Contains(priorSummary, "Finding 1 · ai-review · advisory\nGenerated advisory")
	is.Contains(priorSummary, "Finding 2 · ai-review · advisory\nSecond generated advisory")
	is.Contains(priorSummary, "DESCRIPTION\nThe review agent found a risky edge case.")
	is.Contains(priorSummary, "SUGGESTED ACTION\nHandle the edge case before publishing.")
	is.Contains(firstStderr, "Review action [a=approve, b=block, p=review advisories")
	is.Contains(firstStderr, "Advisory finding 1 (ai-review): Generated advisory")
	is.Contains(firstStderr, "Description: The review agent found a risky edge case.")
	is.Contains(firstStderr, "Suggested action: Handle the edge case before publishing.")
	is.Contains(firstStderr, "Advisory finding 1 [k=keep advisory, p=promote, q=return]")
	is.Contains(firstStderr, "Advisory finding 2 (ai-review): Second generated advisory")
	is.Contains(firstStderr, "Description: The review agent found an issue that needs attention.")
	is.Contains(firstStderr, "Suggested action: Address it before publishing.")
	is.Contains(stderr, "Resuming review attempt 1 at manual step \"approval\".")
	is.Contains(stderr, "▲ PRIOR UNRESOLVED ADVISORIES")
	is.Contains(stderr, "Finding 2 · ai-review · advisory\nSecond generated advisory")
	is.Contains(stderr, "Promoted advisory finding 2 to blocking.")
	is.Contains(stderr, "DESCRIPTION\nThe review agent found an issue that needs attention.")
	is.Contains(stderr, "SUGGESTED ACTION\nAddress it before publishing.")
	is.Contains(stderr, "Review action [f=finish/block, b=block, p=review advisories, v=advisory, t=task, q=pause]")
	is.NotContains(stderr, "Finding 3 · approval · advisory\nManual advisory")
	is.Contains(stderr, "Review blocked for "+taskID+".")
	is.Equal(headBefore, checkout.head)

	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusBlocked, latest.Status)
	must.Len(latest.Findings, 3)
	is.Equal(taskstate.FindingTypeAdvisory, latest.Findings[0].Type)
	is.Equal("Generated advisory", latest.Findings[0].Title)
	is.Equal("ai-review", latest.Findings[0].Step)
	is.Empty(latest.Findings[0].DowngradeReason)
	is.Empty(latest.Findings[0].Waiver)
	is.Zero(latest.Findings[0].TargetedByRunAttempt)
	is.Equal(taskstate.FindingTypeBlocking, latest.Findings[1].Type)
	is.Equal("Second generated advisory", latest.Findings[1].Title)
	assert.Equal(t, paused.Findings[1].Address, latest.Findings[1].Address, "submission preserves the original automated finding reference")
	is.Equal("ai-review", latest.Findings[1].Step)
	is.Equal(taskstate.FindingTypeAdvisory, latest.Findings[2].Type)
	is.Equal("approval", latest.Findings[2].Step)
	is.Empty(taskstate.FinalizationFacts(state).Commit)

	showStdout, showStderr := fixture.run("", "task", "show", "review", taskID, "1")
	is.Empty(showStderr)
	is.Contains(showStdout, "Status: blocked")
	is.Contains(showStdout, "1/1 · advisory · open · Generated advisory")
	is.Contains(showStdout, "1/2 · blocking · open · Second generated advisory")
	is.Contains(showStdout, "Workflow next action: targeted_repair")

	stepText, _ := fixture.run("", "task", "show", "review", taskID, "1", "--step", "2")
	is.Contains(stepText, "Assessment targets:")
	is.Contains(stepText, "orpheus task show review "+taskID+" 1 2 --workflow 1")
	step := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1", "--step", "2")
	is.JSONEq(`[{"id":3,"title":"Manual advisory","type":"advisory","status":"open"}]`, reviewInspectionJSON(t, step["findings"]))
	assessment, ok := step["assessment"].(map[string]any)
	must.True(ok)
	is.Equal("changes_requested", assessment["kind"])
	must.JSONEq(`[{"workflow":1,"attempt":1,"finding":2}]`, reviewInspectionJSON(t, assessment["targets"]))
	target := reviewInspectionArray(t, assessment, "targets", 1)[0].(map[string]any)
	finding := readReviewInspectionJSON(t, fixture.workflowFixture, taskID,
		fmtReviewNumber(t, target["attempt"]), fmtReviewNumber(t, target["finding"]), "--workflow", fmtReviewNumber(t, target["workflow"]))
	is.Equal("Second generated advisory", finding["title"])
	is.Equal(float64(1), finding["step"])

	is.Equal(2, latest.Findings[1].TargetedByRunAttempt)
	is.Zero(latest.Findings[2].TargetedByRunAttempt)
	must.Len(state.Runs, 2)
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal(latest.Attempt, state.Runs[1].ReviewFollowUp.ReviewAttempt)
	is.Equal([]int{1}, state.Runs[1].ReviewFollowUp.FindingIndexes)
	is.Equal([]int{0, 2}, state.Runs[1].ReviewFollowUp.AdvisoryFindingIndexes, "repair receives unresolved advisories separately from required targets")
	inspection := readWorkflowInspection(t, fixture.workflowFixture, taskID)
	is.Equal([]any{map[string]any{
		"workflow": float64(1), "attempt": float64(1), "step": float64(1), "finding": float64(2), "report_number": nil,
	}}, inspection["findings"])
}

func TestIntegrationWorkflowTaskReviewAgentOperationalFailureCapturesOnlyStartedUsage(t *testing.T) {
	runtimeErr := errors.New("exit status 7")
	for _, tt := range []struct {
		name    string
		outcome semanticAgentOutcome
		cause   error
		started bool
	}{
		{name: "runtime failure after reporting", outcome: semanticAgentOutcome{err: runtimeErr, findings: []taskstate.ReviewFinding{aBlockingFinding()}}, cause: runtimeErr, started: true},
		{name: "canceled", outcome: semanticAgentOutcome{err: context.Canceled}, cause: context.Canceled, started: true},
		{name: "start failure", outcome: semanticAgentOutcome{startFailure: &agentexec.StartError{Err: context.Canceled}}, cause: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			fixture.options.Environment["ORPHEUS_EXPERIMENT_AGENT_CONTEXT"] = "progressive"
			taskID, _ := fixture.withCapturedImplementation()
			fixture.reviewers(tt.outcome)
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "review"}}})
			captures := 0
			fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				captures++
				return aCapturedPiUsage()
			}

			_, _, err := fixture.runError("", "task", "run", taskID)

			require.ErrorIs(t, err, tt.cause)
			assert.ErrorContains(t, err, "run agent_review step \"review\"")
			loaded, task := fixture.loadFinalTask(taskID)
			require.Len(t, loaded.Runs, 1, "a failed reviewer cannot trigger repair")
			require.Len(t, loaded.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			if len(tt.outcome.findings) > 0 {
				reviewInspectionArray(t, readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1", "--workflow", "1"), "findings", 0)
				step := readReviewInspectionJSON(t, fixture.workflowFixture, taskID, "1", "--step", "1", "--workflow", "1")
				audit := reviewInspectionArray(t, step, "audit_findings", 1)[0].(map[string]any)
				assert.Equal(t, aBlockingFinding().Title, audit["title"])
				assert.Equal(t, "failed reviewer", audit["audit_reason"])
			} else {
				assert.Empty(t, loaded.Reviews[0].Findings)
			}
			assert.Equal(t, "agent_review", loaded.Reviews[0].Steps[0].Kind)
			execution := loaded.Reviews[0].Steps[0].Execution
			require.NotNil(t, execution)
			assert.Equal(t, taskstate.RunStatusFailed, execution.Status)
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

func TestIntegrationWorkflowTaskReviewCreatesSeparateTaskWithoutRepair(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	script := fixture.withReviewCommands()
	prior := script.check("prior", checkResult{})
	fixture.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{
		{Type: taskstate.FindingTypeSeparateTask, Title: "Follow-up", Description: "Extract helper later", TaskProposal: taskstate.ReviewTaskProposal{Title: "Extract helper", Description: "Extract the helper later.", AcceptanceCriteria: "Helper extraction has tests."}},
		{Type: taskstate.FindingTypeAdvisory, Title: "Possible cleanup", Description: "Consider simplifying the API later."},
	}})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "prior", "command": prior}, {"kind": "agent_review", "name": "local-review"}}})
	stdout, stderr := fixture.run("1\n", "task", "run", taskID)

	assert.Contains(t, stdout, "Review passed for "+taskID)
	assert.Contains(t, stderr, "Create follow-up tasks [numbers, a=all, n=none]")
	state, _ := fixture.loadFinalTask(taskID)
	require.Len(t, state.Reviews, 1)
	latest := state.Reviews[0]
	assert.Equal(t, taskstate.ReviewStatusPassed, latest.Status)
	assert.Len(t, state.Runs, 1, "advisory and separate-task findings cannot trigger repair")
	require.Len(t, latest.Findings, 2)
	followUp := latest.Findings[0].CreatedTaskID
	require.NotEmpty(t, followUp)
	assert.Contains(t, stderr, "Created follow-up task "+followUp+" for review finding 1.")
	_, created := fixture.loadFinalTask(followUp)
	assert.Equal(t, "Extract helper", created.Title)
	assert.Equal(t, "Extract the helper later.\n\nProvenance:\nDiscovered during review of "+taskID+" in repository alpha (review attempt 1, finding 1). Review step: local-review.", created.Description)
	assert.Equal(t, "Helper extraction has tests.", created.AcceptanceCriteria)
	assert.Equal(t, taskmodel.IssueTypeTask, created.IssueType)
	assert.Equal(t, taskmodel.StatusOpen, created.Status)
	assert.NotNil(t, latest.Findings[0].CreatedTaskAt)
	assert.Equal(t, []string{"prior"}, script.checkCalls)
	assert.Len(t, fixture.agent.launches, 2)
	assertUnconsentedPublication(t, state)
	_, stderr = fixture.run("", "task", "run", taskID)
	assert.NotContains(t, stderr, "Create follow-up tasks")
	assert.ElementsMatch(t, []string{taskID, followUp}, fixture.loadFinalTaskIDs(), "publication continuation cannot duplicate the selected task")
}
