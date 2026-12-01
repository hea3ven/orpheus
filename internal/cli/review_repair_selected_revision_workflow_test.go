//go:build integration

package cli_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowRepairCapturesOutputOnSelectedReviewRevision(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, selected := f.withOperatorReviewCommit()
	implementation := checkout.commits[selected].parent
	script := f.withReviewCommands()
	f.pipelines("standard", map[string][]map[string]any{"standard": {
		{"kind": "check", "name": "check", "command": script.check("check", checkResult{code: 7}, checkResult{})},
	}})
	f.budget(2)
	repair := aRepairCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair, editWorktree: func(dir string) error {
		require.Equal(t, checkout.dir, dir)
		require.Equal(t, selected, checkout.head)
		checkout.write("repair.txt", "Repair based on the operator's commit\n")
		return nil
	}})

	stdout, _ := f.run("k\n", "task", "run", taskID)

	assert.Contains(t, stdout, "Review passed for "+taskID)
	state, _ := f.loadFinalTask(taskID)
	require.Len(t, state.Runs, 2)
	require.Len(t, state.Reviews, 2)
	assert.Equal(t, taskstate.ReviewStatusBlocked, state.Reviews[0].Status)
	assert.Equal(t, taskstate.ReviewStatusPassed, state.Reviews[1].Status)
	assert.Equal(t, implementation, state.Runs[0].Completion.Commit)
	require.NotNil(t, state.Runs[1].Completion)
	repaired := state.Runs[1].Completion.Commit
	assert.Equal(t, selected, checkout.commits[repaired].parent)
	assert.Equal(t, map[string]string{
		"filters.conf": "alpha\n", "operator-change.txt": "Operator extension\n", "repair.txt": "Repair based on the operator's commit\n",
	}, checkout.filesAt(repaired))
	w := state.Work.ActiveWorkflow()
	earlier, _ := f.run("", "task", "show", "review", taskID, "1")
	assert.Contains(t, earlier, "Full-task comparison: "+checkout.initial+" -> "+selected+"\n")
	assert.NotContains(t, earlier, "Repair-delta comparison:")

	later, _ := f.run("", "task", "show", "review", taskID, "2")
	assert.Contains(t, later, "Full-task comparison: "+checkout.initial+" -> "+repaired+"\n")
	assert.Contains(t, later, "Repair-delta comparison: "+selected+" -> "+repaired+"\n")
	priorFinding := readReviewInspectionJSON(t, f.workflowFixture, taskID, "1", "1")
	assert.Equal(t, "open", priorFinding["status"], "successful repair and a passing review are not an addressed decision")
	assert.JSONEq(t, `[{"attempt":2,"status":"succeeded","completion_recorded":true,"required_findings":[1],"advisory_findings":[]}]`,
		reviewInspectionJSON(t, priorFinding["follow_up_runs"]))
	assertUnconsentedPublication(t, state)
	assert.Equal(t, repaired, w.LastPhase().(*work.PublicationPhase).Input.Code.Commit)
}
