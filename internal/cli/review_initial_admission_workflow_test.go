//go:build integration

package cli_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskReviewRejectsStaleMetadataMirror(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	captured := checkout.head
	item := fixture.backend.tasks[taskID]
	item.Metadata["orpheus.worktree"] = "/fixture/task-workflow/repos/stale"
	fixture.backend.tasks[taskID] = item

	stdout, _, err := fixture.runError("a\n", "task", "run", taskID)

	must.Error(err)
	is.Empty(stdout)
	is.ErrorContains(err, "metadata target is invalid")
	is.Len(fixture.agent.launches, 1)
	is.Equal(captured, checkout.head)
	state, _ := fixture.loadFinalTask(taskID)
	_, ok := taskstate.LatestReview(state)
	is.False(ok)
	must.NotNil(state.Runs[0].Completion)
	is.Equal(captured, state.Runs[0].Completion.Commit, "review refusal must not erase implementation output")
}

func TestIntegrationWorkflowTaskReviewAdmissionPreventsReviewUntilCandidateIsReady(t *testing.T) {
	for _, failure := range []struct{ name, reason string }{
		{"wrong branch", "requires HEAD on the owned task branch"},
		{"missing retained ref", "revision retention ref no longer identifies the recorded commit"},
		{"dirty index", "uncommitted changes"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout := fixture.withCapturedImplementation()
			script := fixture.withReviewCommands()
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {
				{"kind": "check", "name": "check", "command": script.check("check", checkResult{})},
				{"kind": "manual", "name": "approval"},
			}})
			before, beforeTask := fixture.loadFinalTask(taskID)
			workflow := before.Work.ActiveWorkflow()
			ref, ok := workflow.LatestOutput()
			require.True(t, ok)
			output, err := workflow.Output(ref)
			require.NoError(t, err)
			branch := checkout.branch
			switch failure.name {
			case "wrong branch":
				require.NoError(t, checkout.resetTo("other-branch", output.Commit))
			case "missing retained ref":
				delete(checkout.refs, output.RetainedRef)
			case "dirty index":
				checkout.index["filters.conf"] = "staged change\n"
			}

			stdout, stderr, err := fixture.runError("", "task", "run", taskID)

			require.ErrorContains(t, err, failure.reason)
			assert.Empty(t, stdout)
			assert.Empty(t, stderr)
			after, item := fixture.loadFinalTask(taskID)
			assert.Equal(t, before, after)
			assert.Equal(t, beforeTask, item)
			assert.Empty(t, script.checkCalls)
			assert.Equal(t, output.Commit, checkout.head)
			switch failure.name {
			case "wrong branch":
				assert.Equal(t, "other-branch", checkout.branch)
			case "missing retained ref":
				assert.NotContains(t, checkout.refs, output.RetainedRef)
			case "dirty index":
				assert.Equal(t, "staged change\n", checkout.index["filters.conf"])
				assert.Equal(t, "alpha\n", checkout.files["filters.conf"])
			}

			checkout.refs[output.RetainedRef] = output.Commit
			require.NoError(t, checkout.resetTo(branch, output.Commit))
			view := runWithoutReviewDecision(t, fixture, taskID)
			requirePendingManualReview(t, view)
			require.NotNil(t, view.Revision)
			assert.Equal(t, output.Commit, view.Revision.Code.Commit)
			assert.Equal(t, []string{"check"}, script.checkCalls)
			assert.Len(t, checkout.commits, 2, "admission never captures another implementation commit")
		})
	}
}
