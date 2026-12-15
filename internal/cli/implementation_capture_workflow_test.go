//go:build integration

package cli_test

import (
	"errors"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRetainsAgentEditsForManualReview(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()

	baseline := map[string]string{"filters.conf": "all\n", "obsolete.conf": "legacy\n"}
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, baseline)
	fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) {
		checkout.write("filters.conf", "alpha\n")
		checkout.remove("obsolete.conf")
		checkout.write("README.md", "Filter by repository.\n")
	})

	fixture.mustExecute("task", "run", taskID)

	checkout := fixture.requireTaskWorktree(repo, taskID)
	commit := checkout.head
	assert.Equal(t, map[string]string{"filters.conf": "alpha\n", "README.md": "Filter by repository.\n"}, checkout.filesAt(commit))
	assertReviewUsesRetainedOutput(t, fixture, taskID, checkout, commit)
	assert.Equal(t, baseline, checkout.filesAt(checkout.initial), "the baseline is unchanged")

	before, item := fixture.loadFinalTask(taskID)
	view := readWorkflowInspection(t, fixture.workflowFixture, taskID)
	pending := workflowJSONObject(t, view["pending"])
	id, ok := pending["id"].(string)
	require.True(t, ok)
	assert.NotEmpty(t, id)
	assert.Equal(t, map[string]any{
		"task_id": taskID, "repository_name": "alpha", "title": "An open task",
		"workflow": float64(1), "workflow_count": float64(1), "phase": "review",
		"phase_number": float64(3), "phase_attempt": float64(1),
		"step":        map[string]any{"name": "local-review", "kind": "manual", "attempt": float64(1), "number": float64(1)},
		"branch_sync": nil,
		"config":      map[string]any{"work_directory": "worktree", "interactive": false, "implementer": nil, "review_pipeline": nil},
		"experiments": map[string]any{"review_scope": "full"},
		"work": map[string]any{
			"directory": checkout.dir, "branch": checkout.branch, "checkpoint_ref": before.Work.ActiveWorkflow().Context().CheckpointRef,
			"baseline": map[string]any{"commit": checkout.initial, "tree": memoryTreeID(baseline)},
		},
		"execution":      nil,
		"revision":       map[string]any{"number": float64(1), "code": map[string]any{"commit": commit, "tree": memoryTreeID(checkout.filesAt(commit))}},
		"start_revision": nil, "scope": map[string]any{"baseline": checkout.initial, "head": commit}, "findings": []any{},
		"publication": nil, "published": nil, "publication_content_locked": false,
		"publication_content": map[string]any{
			"commit_subject": aCompletion().CommitSubject, "commit_body": aCompletion().CommitBody, "pr_description": aCompletion().PRDescription,
		},
		"reset_pending": false, "closure_intent_at": nil, "closure": nil,
		"next":    map[string]any{"action": "resume_review", "attempt": float64(1), "step": "local-review", "advice": "", "pr_url": nil, "recovery": nil},
		"pending": map[string]any{"id": id, "kind": "manual_review", "responses": []any{"pause", "abort", "approve", "request_changes"}, "findings": []any{}},
	}, view)
	after, afterItem := fixture.loadFinalTask(taskID)
	assert.Equal(t, before, after)
	assert.Equal(t, item, afterItem)
	assert.Len(t, fixture.agent.launches, 1)
}

func TestIntegrationWorkflowTaskRunRecoversInterruptedCaptureWithoutRecommitting(t *testing.T) {
	for _, tc := range []struct {
		name            string
		repoRoot        bool
		loseObservation bool
		loseReceipt     bool
	}{
		{name: "worktree with only the input checkpoint", loseObservation: true},
		{name: "repo-root with retained output", repoRoot: true},
		{name: "retained output with failed workflow receipt", loseReceipt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const file = "filters.conf"
			const implemented = "alpha\n"
			const operatorEdit = "operator's staged filter\n"
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{file: "all\n"})
			fixture.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
			fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write(file, implemented) })
			lostObservation := errors.New("could not observe checkout after commit")
			lostResult := interruptImplementationCapture(t, fixture, repo, tc.loseReceipt, tc.loseObservation, lostObservation)
			_, dir := fixture.expectedTarget(taskID)
			if tc.repoRoot {
				dir = taskWorkflowRepoRoot
				fixture.mustExecute("task", "start", "--repo-root", taskID)
				captured := aCapturedPiUsage()
				fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions { return captured }
			}

			_, _, err := fixture.execute("task", "run", taskID)

			require.ErrorIs(t, err, lostResult)
			assert.ErrorContains(t, err, "retry this effort without changing its input")
			require.NoError(t, state.SetMemoryDataWriteError(fixture.paths, nil))
			if tc.loseObservation {
				require.ErrorIs(t, err, lostObservation)
			}
			checkout, err := repo.checkout(dir)
			require.NoError(t, err)
			originalCommit := checkout.head
			require.NotEqual(t, checkout.initial, originalCommit, "Git committed before the result was lost")
			assert.Equal(t, map[string]string{file: "all\n"}, checkout.filesAt(checkout.initial), "checkout starts from origin/main")
			interrupted := inspectTaskRunWorkflow(t, fixture, taskID)
			assert.Equal(t, "finish_implementation", interrupted.Next.Action)
			assert.Nil(t, interrupted.Next.Recovery)
			assert.Nil(t, interrupted.Revision, "the commit has not been recorded in the workflow")
			assert.Nil(t, interrupted.Pending)
			before, _ := fixture.loadFinalTask(taskID)
			require.Len(t, before.Runs, 1)
			require.Equal(t, taskstate.RunStatusSucceeded, before.Runs[0].Status)
			assertCompletionRecorded(t, aCompletion(), before.Runs[0].Completion)
			namespace := phaseexec.RevisionNamespace(before.Runs[0].Address)
			assert.Equal(t, checkout.initial, checkout.refs[namespace+"/input"])
			if tc.loseObservation {
				require.NotContains(t, checkout.refs, namespace+"/output", "retry must recover a commit with no retained output ref")
			} else {
				require.Equal(t, originalCommit, checkout.refs[namespace+"/output"])
			}

			checkout.write(file, operatorEdit)
			checkout.stageWorkingFiles()
			_, _, err = fixture.execute("task", "run", taskID)

			require.ErrorContains(t, err, "uncommitted changes")
			recovered := inspectTaskRunWorkflow(t, fixture, taskID)
			assert.Equal(t, originalCommit, assertCapturedFiles(t, recovered, checkout, map[string]string{file: implemented}))
			assert.Equal(t, originalCommit, checkout.refs[namespace+"/output"])
			assert.Nil(t, recovered.Pending, "review waits for a clean checkout")
			assert.Equal(t, operatorEdit, checkout.files[file], "the operator's edit remains in the worktree")
			assert.Equal(t, operatorEdit, checkout.index[file], "the operator's edit remains staged")

			checkout.write(file, implemented)
			checkout.stageWorkingFiles()
			review := runWithoutReviewDecision(t, fixture, taskID)

			requirePendingManualReview(t, review)
			assert.Equal(t, recovered.Revision, review.Revision, "review uses the recovered revision")
			assertReviewUsesRetainedOutput(t, fixture, taskID, checkout, originalCommit)
			assert.Equal(t, originalCommit, checkout.head)
			assert.Len(t, checkout.commits, 2, "neither retry creates another commit")
			assert.Equal(t, dir, fixture.onlyAgentLaunch().dir)
			final, item := fixture.loadFinalTask(taskID)
			require.Len(t, final.Runs, 1, "recovery does not replace the successful run")
			wantRun := before.Runs[0]
			wantCompletion := *wantRun.Completion
			wantCompletion.Commit = originalCommit
			wantRun.Completion = &wantCompletion
			assert.Equal(t, wantRun, final.Runs[0], "recovery only adds the captured commit to the successful run")
			assertTaskNotPublished(t, final, item)

			stdout, _ := fixture.run("a\n", "task", "run", taskID)

			assert.Contains(t, stdout, "Review passed for "+taskID)
			publication := inspectTaskRunWorkflow(t, fixture, taskID)
			require.NotNil(t, publication.Pending)
			assert.Equal(t, "publication_consent", publication.Pending.Kind)
			require.NotNil(t, publication.Publication)
			assert.Equal(t, originalCommit, publication.Publication.Input.Code.Commit)
			approved, _ := fixture.loadFinalTask(taskID)
			assertUnconsentedPublication(t, approved)
			assert.Equal(t, final.Runs, approved.Runs)
			require.Len(t, approved.Reviews, 1, "approval resumes the same assessment")
			assert.Equal(t, final.Reviews[0].Address, approved.Reviews[0].Address)
			assert.Len(t, fixture.agent.launches, 1)
			assert.Len(t, checkout.commits, 2)
		})
	}
}

func interruptImplementationCapture(t *testing.T, fixture *taskWorkflowFixture, repo *memoryWorktreeRepo, loseReceipt, loseObservation bool, lostObservation error) error {
	t.Helper()
	if loseReceipt {
		lostReceipt := errors.New("workflow output receipt unavailable")
		repo.afterNextCommit = func(*memoryWorktree) error {
			return state.SetMemoryDataWriteError(fixture.paths, func(string, []byte) error { return lostReceipt })
		}
		return lostReceipt
	}
	lostResult := errors.New("lost Git commit result")
	repo.afterNextCommit = func(checkout *memoryWorktree) error {
		if loseObservation {
			checkout.nextIdentityError = lostObservation
		}
		return lostResult
	}
	return lostResult
}

func assertReviewUsesRetainedOutput(t *testing.T, fixture *taskWorkflowFixture, taskID string, checkout *memoryWorktree, reviewCommit string) {
	t.Helper()
	saved, _ := fixture.loadFinalTask(taskID)
	active := saved.Work.ActiveWorkflow()
	require.NotNil(t, active)
	ref, ok := active.LatestOutput()
	require.True(t, ok)
	output, err := active.Output(ref)
	require.NoError(t, err)
	assert.Equal(t, reviewCommit, checkout.refs[output.RetainedRef], "the pending review refers to retained output")
}
