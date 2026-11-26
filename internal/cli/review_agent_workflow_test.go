//go:build integration

package cli_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskReviewAgentReviewStepLaunchesReviewerAndPassesWithoutFindings(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewWorkflowFixture(t, "op-main", "Review agent", "Run attached reviewer.")
	paths := fixture.paths
	fixture.reviewers(semanticAgentOutcome{captureContext: true})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	stdout, stderr, err := fixture.runError("authorize\n", "task", "run", "op-main")
	must.ErrorIs(err, review.ErrInteractionRequired)

	is.Contains(stdout, "Review passed for op-main")
	must.Len(fixture.agent.contexts, 1)
	is.Contains(fixture.agent.contexts[0], "- Task baseline: initial-commit")
	must.Len(fixture.agent.launches, 1)
	launch := fixture.agent.launches[0]
	is.Equal(taskWorkflowRepoRoot, launch.dir)
	is.Equal("review", launch.environment["ORPHEUS_AGENT_PURPOSE"])
	is.Equal("1", launch.environment["ORPHEUS_REVIEW_ATTEMPT"])
	is.Equal("ai-review", launch.environment["ORPHEUS_REVIEW_STEP"])
	is.Contains(launch.environment["ORPHEUS_AGENT_PROMPT"], "You are an agent dispatched by Orpheus.")
	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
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
	is.Equal(4242, latest.Steps[0].Execution.ChildPID)
	is.Equal(taskstate.UsageCaptureUnknown, latest.Steps[0].Execution.UsageCapture.Status)
	is.Equal("not supplied by scenario", latest.Steps[0].Execution.UsageCapture.Reason)
	must.Len(latest.Steps[0].Execution.Args, 1)
	is.Contains(latest.Steps[0].Execution.Args[0], "Reviewing op-main Ready for review - ")
	is.Contains(latest.Steps[0].Execution.Args[0], "You are an agent dispatched by Orpheus.")
	is.Empty(latest.Findings)
	assertUnconsentedPublication(t, state)
	pending := fixture.inspectWorkflow("op-main")
	must.NotNil(pending.Pending)
	is.Equal("publication_consent", string(pending.Pending.ID.Kind))
	for _, fact := range []string{"PUBLICATION", "PUBLICATION COMMIT", "Review agent", "FLOW", "DESTINATION", "EFFECTS"} {
		is.Contains(stderr, fact)
	}
	is.Empty(fixture.candidate.pushes, "even piped authorization text cannot authorize an automated review pass")
	is.Empty(fixture.tasks.closed)
}

func TestIntegrationWorkflowTaskReviewAgentReviewBlockingFindingStopsPipeline(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewWorkflowFixture(t, "op-main", "Review agent blocker", "Record a blocker.")
	paths := fixture.paths
	fixture.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{{Type: "blocking", Title: "Generated blocker", Description: "The review agent found a blocker.", SuggestedAction: "Fix the blocker."}}})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}, {"kind": "manual", "name": "approval"}}})
	headBefore := fixture.candidate.head
	stdout, stderr := fixture.run("", "task", "run", "op-main")

	is.Contains(stdout, "Recorded blocking review finding 1 for op-main.")
	is.Contains(stderr, "-- STEP: ai-review (agent_review) --")
	is.Contains(stderr, "Automated blocker decisions for op-main were interrupted")
	is.NotContains(stderr, "Review action")
	is.NotEqual(headBefore, fixture.candidate.head)
	is.Equal("output-1", fixture.candidate.head)

	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusWaitingForAutomatedDecision, latest.Status)
	must.Len(latest.Findings, 1)
	is.Equal(taskstate.FindingTypeBlocking, latest.Findings[0].Type)
	is.Equal("ai-review", latest.Findings[0].Step)
	is.Empty(taskstate.FinalizationFacts(state).Commit)
}

func TestIntegrationWorkflowTaskReviewAgentReviewMixedAutomatedBlockerDecisions(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewWorkflowFixture(t, "op-main", "Review agent blockers", "Record blockers.")
	paths := fixture.paths
	fixture.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{{Type: "blocking", Title: "Keep blocker", Description: "Still blocks.", SuggestedAction: "Fix kept."}, {Type: "blocking", Title: "Downgrade blocker", Description: "Can be advisory.", SuggestedAction: "Document it."}, {Type: "blocking", Title: "Cancel blocker", Description: "False positive.", SuggestedAction: "Ignore it."}}})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}, {"kind": "manual", "name": "approval"}}})
	fixture.budget(1)
	stdout, stderr := fixture.run("k\nd\nNot required for this task.\nw\nFalse positive from reviewer.\n", "task", "run", "--pipeline", "standard", "op-main")

	is.Contains(stdout, "Recorded blocking review finding 1 for op-main.")
	is.Contains(stdout, "Recorded blocking review finding 2 for op-main.")
	is.Contains(stdout, "Recorded blocking review finding 3 for op-main.")
	is.Contains(stderr, "Automated blocking findings from step \"ai-review\"")
	is.Contains(stderr, "Review blocked for op-main by agent_review \"ai-review\".")
	is.NotContains(stderr, "-- STEP: approval (manual)")

	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusBlocked, latest.Status)
	must.Len(latest.Findings, 3)
	is.Equal(taskstate.FindingTypeBlocking, latest.Findings[0].Type)
	is.Empty(latest.Findings[0].Waiver)
	is.Equal(taskstate.FindingTypeAdvisory, latest.Findings[1].Type)
	is.Equal("Not required for this task.", latest.Findings[1].DowngradeReason)
	is.Equal(taskstate.FindingTypeBlocking, latest.Findings[2].Type)
	is.Equal("False positive from reviewer.", latest.Findings[2].Waiver)
	showStdout, showStderr := fixture.run("", "task", "show", "review", "op-main", "1")
	is.Empty(showStderr)
	is.Contains(showStdout, "Title: Keep blocker")
	is.Contains(showStdout, "Resolution: open")
	is.Contains(showStdout, "Title: Downgrade blocker")
	is.Contains(showStdout, "Resolution: downgraded to advisory: Not required for this task.")
	is.Contains(showStdout, "Title: Cancel blocker")
	is.Contains(showStdout, "Resolution: waived: False positive from reviewer.")
	fixture.budget(2)
	fixture.repairExitsWithoutCompletion()

	_, runStderr := fixture.run("", "task", "run", "op-main")
	is.Contains(runStderr, "exited without completion")
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
	must.Len(state.Runs, 2)
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal([]int{0}, state.Runs[1].ReviewFollowUp.FindingIndexes)
	latest, ok = taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(2, latest.Findings[0].TargetedByRunAttempt)
	is.Zero(latest.Findings[1].TargetedByRunAttempt)
	is.Zero(latest.Findings[2].TargetedByRunAttempt)
}

func TestIntegrationWorkflowTaskReviewPromotesAgentReviewAdvisoryAndTargetsFollowUp(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewWorkflowFixture(t, "op-main", "Review agent advisory", "Promote advisory if needed.")
	paths := fixture.paths
	fixture.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{{Type: "advisory", Title: "Generated advisory", Description: "The review agent found a risky edge case.", SuggestedAction: "Handle the edge case before publishing."}, {Type: "advisory", Title: "Second generated advisory", Description: "The review agent found an issue that needs attention.", SuggestedAction: "Address it before publishing."}}})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}, {"kind": "manual", "name": "approval"}}})
	fixture.budget(1)
	headBefore := fixture.candidate.head
	firstInput := strings.Join([]string{
		"p",
		"k",
		"p",
		"",
	}, "\n")
	firstStdout, firstStderr, err := fixture.runError(firstInput, "task", "run", "op-main")
	must.NoError(err, "execute task run\nstderr: %s", firstStderr)

	is.Contains(firstStdout, "Recorded advisory review finding 1 for op-main.")
	is.Contains(firstStdout, "Recorded advisory review finding 2 for op-main.")
	is.Contains(firstStderr, "Promoted advisory finding 2 to blocking.")
	is.Contains(firstStderr, "Review for op-main is waiting for manual step \"approval\" because manual review input is unavailable.")
	var waiting taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &waiting))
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
	stdout, stderr := fixture.run(input, "task", "run", "op-main")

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
	is.Contains(stderr, "Review blocked for op-main.")
	is.NotEqual(headBefore, fixture.candidate.head)
	is.Equal("output-1", fixture.candidate.head)

	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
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

	showStdout, showStderr := fixture.run("", "task", "show", "review", "op-main", "1")
	is.Empty(showStderr)
	is.Contains(showStdout, "Status: blocked")
	is.Contains(showStdout, "Type: blocking")
	is.Contains(showStdout, "Title: Generated advisory")
	is.Contains(showStdout, "Resolution: open")
	is.Contains(showStdout, "Workflow next action: targeted_repair")

	fixture.budget(2)
	fixture.repairExitsWithoutCompletion()
	_, runStderr := fixture.run("", "task", "run", "op-main")
	is.Contains(runStderr, "exited without completion")
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
	latest, ok = taskstate.LatestReview(state)
	must.True(ok)
	must.Len(latest.Findings, 3)
	is.Zero(latest.Findings[0].TargetedByRunAttempt)
	is.Equal(2, latest.Findings[1].TargetedByRunAttempt)
	is.Zero(latest.Findings[2].TargetedByRunAttempt)
	must.Len(state.Runs, 2)
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal(latest.Attempt, state.Runs[1].ReviewFollowUp.ReviewAttempt)
	is.Equal([]int{1}, state.Runs[1].ReviewFollowUp.FindingIndexes)
}

func TestIntegrationWorkflowTaskReviewAgentOperationalFailureCapturesOnlyStartedUsage(t *testing.T) {
	runtimeErr := errors.New("exit status 7")
	for _, tt := range []struct {
		name    string
		outcome semanticAgentOutcome
		cause   error
		started bool
	}{
		{name: "runtime failure", outcome: semanticAgentOutcome{err: runtimeErr}, cause: runtimeErr, started: true},
		{name: "canceled", outcome: semanticAgentOutcome{err: context.Canceled}, cause: context.Canceled, started: true},
		{name: "start failure", outcome: semanticAgentOutcome{startFailure: &agentexec.StartError{Err: context.Canceled}}, cause: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newReviewWorkflowFixture(t, "op-review-usage", "Candidate", "Review this work.")
			fixture.reviewers(tt.outcome)
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "review"}}})
			captures := 0
			fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				captures++
				return aCapturedPiUsage()
			}

			_, _, err := fixture.runError("", "task", "run", "op-review-usage")

			require.ErrorIs(t, err, tt.cause)
			assert.ErrorContains(t, err, "run agent_review step \"review\"")
			loaded, task := fixture.loadFinalTask("op-review-usage")
			require.Len(t, loaded.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			assert.Empty(t, loaded.Reviews[0].Findings)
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

func TestIntegrationWorkflowReviewMutationRequiresExplicitRecoveryAndRemainsFailed(t *testing.T) {
	for _, tc := range []struct {
		name, input                           string
		noninteractive, restored, failRestore bool
	}{
		{name: "rollback", input: "r\n", restored: true},
		{name: "quit", input: "q\n"},
		{name: "EOF"},
		{name: "partial answer at EOF", input: "r"},
		{name: "noninteractive", input: "r\n", noninteractive: true},
		{name: "failed restoration", input: "r\n", failRestore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newReviewWorkflowFixture(t, "op-mutated", "Candidate", "Keep these changes.")
			fixture.reviewers(semanticAgentOutcome{
				findings:        []taskstate.ReviewFinding{aBlockingFinding()},
				mutateCandidate: func() { fixture.candidate.contents = "reviewer mutation" },
			})
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {
				{"kind": "agent_review", "name": "ai-review"},
				{"kind": "check", "name": "later-check", "command": "must-not-run"},
			}})
			fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return !tc.noninteractive }
			if tc.failRestore {
				fixture.candidate.restorationError = errors.New("checkout locked")
			}

			_, stderr, err := fixture.runError(tc.input, "task", "run", "op-mutated")
			require.ErrorContains(t, err, "changes preserved")
			assert.Contains(t, stderr, "staged, unstaged, and non-ignored untracked")
			assert.Contains(t, stderr, "Ignored files and unrelated branches are preserved")
			assert.Contains(t, stderr, "output-1")
			assert.NotContains(t, stderr, "Decision for finding")
			loaded, item := fixture.loadFinalTask("op-mutated")
			require.Len(t, loaded.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
			require.Len(t, loaded.Reviews[0].Steps, 1)
			require.NotNil(t, loaded.Reviews[0].Steps[0].Execution)
			assert.Equal(t, taskstate.RunStatusSucceeded, loaded.Reviews[0].Steps[0].Execution.Status)
			phase := loaded.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
			require.NotNil(t, phase.CheckoutRecovery)
			assert.Len(t, phase.Steps[0].(*work.AgentReviewStep).ReadOnlyFailures, 2, "independent process safety and final step safety retain their separate receipts")
			if tc.restored {
				require.NotNil(t, phase.CheckoutRecovery.RestoredAt)
				assert.Equal(t, 1, fixture.candidate.restorations)
				assert.Equal(t, "reviewed\n", fixture.candidate.contents)
			} else {
				assert.Nil(t, phase.CheckoutRecovery.RestoredAt)
				assert.Equal(t, "reviewer mutation", fixture.candidate.contents)
				if tc.failRestore {
					require.ErrorContains(t, err, "rollback failed or incomplete")
					assert.NotContains(t, stderr, "Checkout restored.")
					require.Len(t, phase.CheckoutRecovery.Failures, 1)
					assert.Contains(t, phase.CheckoutRecovery.Failures[0].Reason, "checkout locked")
					assert.Equal(t, 1, fixture.candidate.restorations)
				} else {
					assert.Zero(t, fixture.candidate.restorations)
				}
				// Continuation resolves the durable choice before another agent or check.
				fixture.candidate.restorationError = nil
				fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
				_, stderr, err = fixture.runError("r\n", "task", "run", "op-mutated")
				require.ErrorContains(t, err, "review remains failed")
				assert.Contains(t, stderr, "Checkout restored.")
				assert.Equal(t, "reviewed\n", fixture.candidate.contents)
				loaded, item = fixture.loadFinalTask("op-mutated")
				require.Len(t, loaded.Reviews, 1)
				assert.Equal(t, taskstate.ReviewStatusFailed, loaded.Reviews[0].Status)
				phase = loaded.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
				require.NotNil(t, phase.CheckoutRecovery.RestoredAt)
				assert.Len(t, phase.Steps[0].(*work.AgentReviewStep).ReadOnlyFailures, 2, "independent process safety and final step safety retain their separate receipts")
			}
			assert.Equal(t, 1, fixture.candidate.snapshots, "continuation must not launch review again")
			assert.Empty(t, fixture.checkCalls)
			assert.Len(t, fixture.candidate.commits, 1)
			assert.Empty(t, fixture.candidate.pushes)
			assertTaskNotPublished(t, loaded, item)
		})
	}
}

func TestIntegrationWorkflowTaskReviewCreatesSeparateTaskAfterReviewerFindingDecision(t *testing.T) {
	fixture := newReviewWorkflowFixture(t, "op-main", "Review follow-up", "Create follow-up task.")
	prior := fixture.check("prior", checkResult{})
	fixture.reviewers(semanticAgentOutcome{findings: []taskstate.ReviewFinding{
		{Type: taskstate.FindingTypeSeparateTask, Title: "Follow-up", Description: "Extract helper later", TaskProposal: taskstate.ReviewTaskProposal{Title: "Extract helper", Description: "Extract the helper later.", AcceptanceCriteria: "Helper extraction has tests."}},
		aBlockingFinding(),
	}})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "prior", "command": prior}, {"kind": "agent_review", "name": "local-review"}}})
	fixture.run("p\n", "task", "run", "op-main")
	paused := loadLatestReview(t, fixture, "op-main")
	require.Len(t, paused.Steps, 2)
	assert.Empty(t, fixture.tasks.created)

	stdout, stderr := fixture.run("w\nAccepted risk\n1\n", "task", "run", "op-main")

	assert.Contains(t, stdout, "Review passed for op-main")
	assert.Contains(t, stderr, "Create follow-up tasks [numbers, a=all, n=none]")
	assert.Contains(t, stderr, "Created follow-up task op-41 for review finding 1.")
	require.Len(t, fixture.tasks.created, 1)
	assert.Equal(t, taskmodel.CreateOptions{Title: "Extract helper", Description: "Extract the helper later.\n\nProvenance:\nDiscovered during review of op-main in repository alpha (review attempt 1, finding 1). Review step: local-review.", AcceptanceCriteria: "Helper extraction has tests.", IssueType: taskmodel.IssueTypeTask}, fixture.tasks.created[0])
	created, err := fixture.tasks.Get(context.Background(), "op-41")
	require.NoError(t, err)
	assert.Equal(t, taskmodel.StatusOpen, created.Status)
	state, _ := fixture.loadFinalTask("op-main")
	require.Len(t, state.Reviews, 1)
	latest := state.Reviews[0]
	assert.Equal(t, taskstate.ReviewStatusPassed, latest.Status)
	assert.Equal(t, paused.StartedAt, latest.StartedAt)
	assert.Equal(t, paused.Steps[0], latest.Steps[0])
	require.Len(t, latest.Findings, 2)
	assert.Equal(t, "op-41", latest.Findings[0].CreatedTaskID)
	assert.NotNil(t, latest.Findings[0].CreatedTaskAt)
	assert.Equal(t, []string{"prior"}, fixture.checkCalls)
	assert.Len(t, fixture.agent.launches, 1)
	assertUnconsentedPublication(t, state)
	_, stderr = fixture.run("", "task", "run", "op-main")
	assert.NotContains(t, stderr, "Create follow-up tasks")
	assert.Len(t, fixture.tasks.created, 1, "publication continuation cannot duplicate the selected task")
}
