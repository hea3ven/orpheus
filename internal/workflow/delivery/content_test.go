package delivery_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildPublicationPullRequestContentSummarizesOutcomesWithoutThreads(t *testing.T) {
	history := testutil.ReviewableWork("alpha", "op-1", "/fixture/repo", "orpheus/op-1")
	history.Workflows[0].Publication = &work.PublicationContent{CommitSubject: "Original summary", CommitBody: "Original public rationale", PRDescription: "Original PR body."}
	history.Workflows[0].Threads = []work.ReviewThread{{Comments: []work.ThreadComment{{Body: "Private opening\nPrivate transcript"}}}}
	snapshot := taskstate.TaskState{Work: &history, Reviews: []taskstate.ReviewAttempt{
		{Attempt: 1, Status: taskstate.ReviewStatusBlocked, Steps: []taskstate.ReviewStep{
			{Name: "checks", Outcome: work.StepPassed}, {Name: "correctness", Outcome: work.StepChangesRequired, Verdict: &work.ReviewVerdict{Decision: work.VerdictSendBack}},
		}},
		{Attempt: 2, Status: taskstate.ReviewStatusPassed, AutonomousBudgetExhausted: true,
			AgentHandoff: &taskstate.ReviewHandoff{
				AgentReviewHandoff: work.AgentReviewHandoff{ReviewerStep: 0, ManualStep: 1},
				Skipped:            []taskstate.SkippedReviewStep{{Name: "usability", Kind: work.ReviewAgent}},
			},
			Steps: []taskstate.ReviewStep{
				{Name: "correctness", Outcome: work.StepOverridden, LimitDecision: &work.LimitDecision{Route: work.LimitManual}, Verdict: &work.ReviewVerdict{Decision: work.VerdictSendBack}},
				{Name: "local-review", Outcome: work.StepPassed},
				{Name: "final-check", Outcome: work.StepFailed}, {Name: "final-check", Outcome: work.StepPassed},
			},
		},
	}, Runs: []taskstate.RunAttempt{
		{Attempt: 2, Status: taskstate.RunStatusSucceeded, ReviewFollowUp: &taskstate.ReviewFollowUp{ReviewAttempt: 1}},
		{Attempt: 3, Status: taskstate.RunStatusSucceeded, ReviewFollowUp: &taskstate.ReviewFollowUp{ReviewAttempt: 1}, Completion: &taskstate.Completion{CommitBody: "Private reply quoted by agent"}},
	}}

	authored, err := delivery.BuildPublicationPullRequestContentFromStateWithOptions(delivery.PublicationOptions{}, task.Task{ID: "op-1"}, snapshot)
	require.NoError(t, err)
	assert.Equal(t, "Original PR body.", authored.Body)
	content, err := delivery.BuildPublicationPullRequestContentFromStateWithOptions(delivery.PublicationOptions{IncludeReviewProcess: true}, task.Task{ID: "op-1"}, snapshot)
	require.NoError(t, err)
	assert.Equal(t, "Original summary", content.Title)
	for _, want := range []string{
		"Original PR body.\n\n## Review process", "Review attempt 1 — blocked", "- `checks`: passed",
		"- `correctness`: changes_required (verdict: send-back)", "Follow-up implementation attempt 2: incomplete (no handoff recorded)",
		"Follow-up implementation attempt 3: succeeded", "Review attempt 2 — passed", "- `correctness`: overridden (verdict: send-back) (limit route: to_manual)",
		"- `usability`: skipped (not run: autonomous follow-up limit)", "- `local-review`: passed", "- `final-check`: failed", "- `final-check`: passed",
	} {
		assert.Contains(t, content.Body, want)
	}
	assert.NotContains(t, content.Body, "Private")
	assert.NotContains(t, content.Body, "- `usability`: passed")
}
