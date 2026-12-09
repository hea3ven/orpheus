//go:build integration

package cli_test

import (
	"encoding/json"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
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

func TestIntegrationWorkflowUnchangedFollowUpConsumesAutonomousBudget(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout := f.withCapturedImplementation()
	f.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "review"}, {"kind": "manual", "name": "inspect"}}})
	f.budget(1)
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})
	repair := aRepairCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair})
	f.reviewers(semanticAgentOutcome{verdict: "send-back"})
	_, stderr := f.run("a\n", "task", "run", id)
	assert.Contains(t, stderr, "Autonomous follow-up limit reached")
	stopped, item := f.loadFinalTask(id)
	require.Len(t, stopped.Runs, 2)
	require.Len(t, stopped.Reviews, 2)
	latest := stopped.Reviews[1]
	require.Len(t, latest.Steps, 1, "T2 does not enter the manual step at the cap")
	assert.Equal(t, checkout.head, stopped.Runs[1].Completion.Commit)
	assert.Equal(t, work.VerdictSendBack, latest.Steps[0].Verdict.Decision)
	assert.True(t, latest.AutonomousBudgetExhausted)
	assert.Equal(t, "needs_attention", inspectTaskRunWorkflow(t, f, id).Next.Action)
	listed, _ := f.mustExecute("task", "list", "--json")
	var entries []taskViewJSONTaskEntry
	require.NoError(t, json.Unmarshal([]byte(listed), &entries))
	require.Len(t, entries, 1)
	assert.Equal(t, id, entries[0].ID)
	assert.Equal(t, "needs_attention", entries[0].Status)
	assert.Equal(t, "review_budget_spent", entries[0].Detail.Kind)
	f.forceInteractiveReviewOutput(80)
	compact, _ := f.mustExecute("status")
	assert.Contains(t, compact, "budget spent")
	assertTaskNotPublished(t, stopped, item)
	f.run("", "task", "run", id)
	after, _ := f.loadFinalTask(id)
	assert.Equal(t, stopped.Work, after.Work, "ordinary resume cannot bypass the saved stop")
	assert.Len(t, f.agent.launches, 4)
}
