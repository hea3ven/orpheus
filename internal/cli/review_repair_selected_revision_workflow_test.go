//go:build integration

package cli_test

import (
	"errors"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowRepairRecoversCaptureAndKeepsSelectedReviewPipeline(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, selected := f.withOperatorReviewCommit()
	implementation := checkout.commits[selected].parent
	script := f.withReviewCommands()
	f.pipelines("quick", map[string][]map[string]any{
		"quick":  {{"kind": "check", "name": "quick-check", "command": "quick-check"}},
		"strict": {{"kind": "check", "name": "strict-check", "command": script.check("strict-check", checkResult{code: 7}, checkResult{})}},
	})
	lostCapture := errors.New("lost repair capture result")
	repair := aRepairCompletion()
	f.agent.outcomes = append(f.agent.outcomes, semanticAgentOutcome{completion: &repair, editWorktree: func(dir string) error {
		require.Equal(t, checkout.dir, dir)
		require.Equal(t, selected, checkout.head)
		checkout.write("repair.txt", "Repair based on the operator's commit\n")
		afterCommit := checkout.afterCommit
		checkout.afterCommit = func(w *memoryWorktree) error {
			w.afterCommit = afterCommit
			return errors.Join(afterCommit(w), lostCapture)
		}
		return nil
	}})

	f.mustExecute("task", "config", "--pipeline", "strict", taskID)
	f.options.Dependencies.DispatchGit = unavailablePreparation{Git: f.options.Dependencies.DispatchGit, err: errors.New("repair repeated checkout setup")}
	_, _, err := f.runError("k\n", "task", "run", taskID)
	require.ErrorIs(t, err, lostCapture)
	interrupted, _ := f.loadFinalTask(taskID)
	require.Len(t, interrupted.Runs, 2)
	require.Len(t, interrupted.Reviews, 1, "no re-review has been reserved")
	assert.Equal(t, []string{taskID}, f.backend.markCalls, "only initial preparation activates the task")
	require.Len(t, f.agent.launches, 2)
	assert.Equal(t, checkout.branch, f.agent.launches[1].environment["ORPHEUS_BRANCH"])
	assert.Equal(t, checkout.initial, interrupted.BaselineCommit)
	effort := interrupted.Work.ActiveWorkflow().LastPhase().(*work.ImplementationPhase)
	assert.Equal(t, &work.OutputRef{Phase: 2}, effort.Input, "repair takes the revision retained by Review")
	assert.Equal(t, taskstate.RunStatusSucceeded, interrupted.Runs[1].Status)
	assert.Equal(t, "finish_implementation", inspectTaskRunWorkflow(t, f, taskID).Next.Action)
	committed := checkout.head

	stdout, _ := f.run("", "task", "run", taskID)

	assert.Contains(t, stdout, "Review passed for "+taskID)
	assert.Equal(t, []string{"strict-check", "strict-check"}, script.checkCalls)
	assert.Len(t, f.agent.launches, 2, "capture recovery does not relaunch the repair")
	state, _ := f.loadFinalTask(taskID)
	require.Len(t, state.Runs, 2)
	require.Len(t, state.Reviews, 2)
	assert.Equal(t, taskstate.ReviewStatusBlocked, state.Reviews[0].Status)
	assert.Equal(t, taskstate.ReviewStatusPassed, state.Reviews[1].Status)
	assert.Equal(t, implementation, state.Runs[0].Completion.Commit)
	require.NotNil(t, state.Runs[1].Completion)
	repaired := state.Runs[1].Completion.Commit
	assert.Equal(t, committed, repaired, "capture recovery keeps the repair commit")
	assert.Equal(t, "strict", state.Reviews[1].Pipeline)
	assert.Equal(t, selected, checkout.commits[repaired].parent)
	assert.Equal(t, map[string]string{
		"filters.conf": "alpha\n", "operator-change.txt": "Operator extension\n", "repair.txt": "Repair based on the operator's commit\n",
	}, checkout.filesAt(repaired))
	earlier, _ := f.run("", "task", "show", "review", taskID, "1")
	assert.Contains(t, earlier, "Full-task comparison: "+checkout.initial+" -> "+selected+"\n")
	assert.NotContains(t, earlier, "Repair-delta comparison:")

	later, _ := f.run("", "task", "show", "review", taskID, "2")
	assert.Contains(t, later, "Full-task comparison: "+checkout.initial+" -> "+repaired+"\n")
	assert.Contains(t, later, "Repair-delta comparison: "+selected+" -> "+repaired+"\n")
	prior := readReviewInspectionJSON(t, f.workflowFixture, taskID, "1")
	assert.JSONEq(t, `[{"attempt":2,"status":"succeeded","completion_recorded":true}]`, reviewInspectionJSON(t, prior["follow_up_runs"]))
	assert.Equal(t, repaired, assertPRDelivered(t, state).Input.Code.Commit)
}
