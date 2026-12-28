//go:build workflow

package cli_test

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/cli"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRetainsAgentEditsForManualReview(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()

	baseline := map[string]string{"filters.conf": "all\n", "obsolete.conf": "legacy\n"}
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, baseline)
	fixture.configureImplementer("recorder", agent.Profile{Command: "unused-agent"})
	var stderrBuf bytes.Buffer
	var stderrBeforeHandoff, stderrAfterHandoff string
	fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{
		runCommands: func(options cli.CommandOptions) error {
			stderrBeforeHandoff = stderrBuf.String()
			checkout, err := repo.checkout(options.AgentWorkingDirectory)
			require.NoError(t, err)
			checkout.write("filters.conf", "alpha\n")
			checkout.remove("obsolete.conf")
			checkout.write("README.md", "Filter by repository.\n")
			completion := aCompletion()
			_, doneErrOut, err := executeRootCommand(
				cli.NewRootCommandWithOptions(options),
				"agent", "done",
				"--commit-subject", completion.CommitSubject,
				"--commit-body", completion.CommitBody,
				"--pr-description", completion.PRDescription,
				"--technical-explanation", completion.TechnicalExplanation,
			)
			require.NoError(t, err)
			assert.Empty(t, doneErrOut)
			stderrAfterHandoff = stderrBuf.String()
			return nil
		},
	})

	require.NoError(t, fixture.runWithWriters("", io.Discard, &stderrBuf, "task", "run", taskID))

	checkout := fixture.requireTaskWorktree(repo, taskID)
	commit := checkout.head
	stderr := stderrBuf.String()
	assert.Contains(t, stderrBeforeHandoff, "◆ IMPLEMENTATION\n  Implementer: recorder\n")
	assert.NotContains(t, stderrBeforeHandoff, "Attempt: 1\n")
	assert.Equal(t, stderrBeforeHandoff, stderrAfterHandoff, "no progress emitted while agent runs or submits completion")
	assert.Contains(t, stderr, "  ✓ Agent finished successfully (")
	assert.Contains(t, stderr, "  ✓ Committed R1 for review ("+commit[:7]+")\n")
	assert.NotContains(t, stderr, "Retained output:", "freshly captured output must not also be reported as pre-existing context")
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
		"config":      map[string]any{"work_directory": "worktree", "interactive": false, "implementer": nil, "review_pipeline": nil, "integration_flow": nil, "pr_draft": nil},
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

			_, stderr1, err := fixture.execute("task", "run", taskID)

			require.ErrorIs(t, err, lostResult)
			assert.ErrorContains(t, err, "retry this effort without changing its input")
			require.NoError(t, state.SetMemoryDataWriteError(fixture.paths, nil))
			if tc.loseObservation {
				require.ErrorIs(t, err, lostObservation)
			}
			checkout, err := repo.checkout(dir)
			require.NoError(t, err)
			originalCommit := checkout.head
			commitShort := originalCommit[:7]
			require.NotEqual(t, checkout.initial, originalCommit, "Git committed before the result was lost")
			assert.Contains(t, stderr1, "  ✓ Agent finished successfully (")
			assert.Contains(t, stderr1, "    Retry with: orpheus task run "+taskID+" (without changing its input)\n")
			assert.NotContains(t, stderr1, "for review (", "failed capture must not claim review readiness")
			switch {
			case tc.loseReceipt:
				assert.Contains(t, stderr1, "  ✓ Committed "+commitShort+" in Git\n")
				assert.Contains(t, stderr1, "  ! Could not save retained output\n")
				assert.NotContains(t, stderr1, "Committed R1", "save failure must not claim a saved revision")
			case tc.loseObservation:
				assert.Contains(t, stderr1, "  ✗ Could not retain output for review\n")
				assert.NotContains(t, stderr1, "Committed ")
				assert.NotContains(t, stderr1, "Retained ")
				assert.NotContains(t, stderr1, "Recovered ")
			default:
				assert.Contains(t, stderr1, "  ✓ Captured agent usage and costs\n")
				assert.Contains(t, stderr1, "  ✓ Retained "+commitShort+" in Git\n")
				assert.Contains(t, stderr1, "  ! Could not save retained output\n")
				assert.NotContains(t, stderr1, "Committed ")
			}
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
			_, stderr2, err := fixture.execute("task", "run", taskID)

			require.ErrorContains(t, err, "uncommitted changes")
			assert.Contains(t, stderr2, "◆ IMPLEMENTATION · resumed\n")
			if tc.loseObservation {
				assert.Contains(t, stderr2, "  ✓ Recovered R1 for review ("+commitShort+")\n")
			} else {
				assert.Contains(t, stderr2, "  ✓ Retained R1 for review ("+commitShort+")\n")
			}
			assert.NotContains(t, stderr2, "Committed R1", "recovery or adoption must not claim a fresh commit")
			assert.NotContains(t, stderr2, "Retained output:", "in-visit resumed capture must not also emit pre-existing output context")
			assert.NotContains(t, stderr2, "Agent finished successfully", "resumed capture must not replay prior execution")
			assert.NotContains(t, stderr2, "Agent exited", "resumed capture must not replay prior exit")
			assert.NotContains(t, stderr2, "Captured agent usage", "resumed capture must not replay prior usage")
			recovered := inspectTaskRunWorkflow(t, fixture, taskID)
			assert.Equal(t, originalCommit, assertCapturedFiles(t, recovered, checkout, map[string]string{file: implemented}))
			assert.Equal(t, originalCommit, checkout.refs[namespace+"/output"])
			assert.Nil(t, recovered.Pending, "review waits for a clean checkout")
			assert.Equal(t, operatorEdit, checkout.files[file], "the operator's edit remains in the worktree")
			assert.Equal(t, operatorEdit, checkout.index[file], "the operator's edit remains staged")

			checkout.write(file, implemented)
			checkout.stageWorkingFiles()
			if !tc.loseReceipt && !tc.loseObservation {
				writeErr := errors.New("stderr closed before retained output context")
				err = fixture.runWithWriters("", io.Discard, failingOutputWriter{trigger: "Retained output:", err: writeErr}, "task", "run", taskID)
				require.ErrorIs(t, err, writeErr)
				blocked, _ := fixture.loadFinalTask(taskID)
				assert.Empty(t, blocked.Reviews, "context write failure must stop before Review")
				assert.IsType(t, &work.ImplementationPhase{}, blocked.Work.ActiveWorkflow().LastPhase())
			}
			_, stderr3 := fixture.mustExecute("task", "run", taskID)
			review := inspectTaskRunWorkflow(t, fixture, taskID)

			assert.Contains(t, stderr3, "◆ IMPLEMENTATION · resumed\n  Retained output: R1 ("+commitShort+")\n")
			assert.Contains(t, stderr3, "◆ REVIEW\n")
			assert.NotContains(t, stderr3, "Committed R1", "existing saved output must not claim a fresh commit")
			assert.NotContains(t, stderr3, "Retained R1", "existing saved output must be context, not a new accomplishment")
			assert.NotContains(t, stderr3, "Recovered R1", "existing saved output must be context, not recovery")
			assert.NotContains(t, stderr3, "Agent finished successfully", "resuming existing output must not replay execution")
			assert.NotContains(t, stderr3, "Captured agent usage", "resuming existing output must not replay prior usage")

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

			stdout, approveStderr := fixture.run("a\n", "task", "run", taskID)

			assert.Empty(t, stdout)
			assert.Contains(t, approveStderr, "    ✓ Approved\n")
			assert.Contains(t, approveStderr, "◆ PUBLICATION\n")
			publication := inspectTaskRunWorkflow(t, fixture, taskID)
			require.Nil(t, publication.Pending)
			require.NotNil(t, publication.Publication)
			assert.Equal(t, originalCommit, publication.Publication.Input.Code.Commit)
			approved, _ := fixture.loadFinalTask(taskID)
			assertPRDelivered(t, approved)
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

func TestIntegrationWorkflowTaskRunUnchangedFirstEffortRetainsBaselineAsFirstRevision(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"notes.md": "baseline\n"})
	f.implementerEditsAndHandsOff(repo, func(*memoryWorktree) {})

	saveErr := errors.New("baseline capture save failed")
	f.rejectWorkWrite(taskID, saveErr, func(w *work.Workflow) bool {
		p, ok := w.LastPhase().(*work.ImplementationPhase)
		return ok && p.Output != nil
	})

	_, stderr1, err := f.execute("task", "run", taskID)
	require.ErrorIs(t, err, saveErr)
	checkout := f.requireTaskWorktree(repo, taskID)
	baselineShort := checkout.initial[:7]
	assert.Equal(t, checkout.initial, checkout.head, "unchanged first effort creates no new commit")
	assert.Contains(t, stderr1, "  ✓ Retained baseline in Git ("+baselineShort+")\n")
	assert.Contains(t, stderr1, "  ! Could not save retained output\n")
	assert.Contains(t, stderr1, "    Retry with: orpheus task run "+taskID+" (without changing its input)\n")
	assert.NotContains(t, stderr1, "Committed")
	assert.NotContains(t, stderr1, "for review")

	before, _ := f.loadFinalTask(taskID)
	require.Len(t, before.Runs, 1)
	assert.Equal(t, taskstate.RunStatusSucceeded, before.Runs[0].Status)
	require.NotNil(t, before.Runs[0].Completion)
	assert.Empty(t, before.Runs[0].Completion.Commit, "failed save must leave captured commit unsaved")
	assert.Empty(t, before.Reviews, "failed save must not start Review")
	beforeImpl, ok := before.Work.ActiveWorkflow().LastPhase().(*work.ImplementationPhase)
	require.True(t, ok)
	assert.Nil(t, beforeImpl.Output, "failed save must leave workflow output unsaved")
	namespace := phaseexec.RevisionNamespace(before.Runs[0].Address)
	assert.Equal(t, checkout.initial, checkout.refs[namespace+"/output"], "Git ref retains baseline before workflow save fails")

	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	_, stderr2, err := f.execute("task", "run", taskID)
	require.NoError(t, err, "stderr: %s", stderr2)
	assert.Contains(t, stderr2, "◆ IMPLEMENTATION · resumed\n")
	assert.Contains(t, stderr2, "  ✓ No changes; retained baseline as R1 ("+baselineShort+")\n")
	assert.Contains(t, stderr2, "◆ REVIEW\n")
	assert.Contains(t, stderr2, "  Full task: base → R1 ("+baselineShort+")\n")
	assert.NotContains(t, stderr2, "Retained output:", "in-visit resumed capture must not also emit pre-existing output context")
	assert.NotContains(t, stderr2, "Committed", "unchanged baseline retention must not claim a new commit")
	assert.NotContains(t, stderr2, "Agent finished successfully", "resumed capture must not replay prior execution")
	assert.Len(t, f.agent.launches, 1, "capture retry must not relaunch agent")
	assert.Len(t, checkout.commits, 1, "no new Git commit created")

	after, _ := f.loadFinalTask(taskID)
	require.Len(t, after.Runs, 1)
	assert.Equal(t, checkout.initial, after.Runs[0].Completion.Commit)
	assert.Len(t, after.Reviews, 1)
	afterWorkflow := after.Work.ActiveWorkflow()
	assert.IsType(t, &work.ReviewPhase{}, afterWorkflow.LastPhase())
	afterImpl, ok := afterWorkflow.Phases[before.Runs[0].Address.Phase].(*work.ImplementationPhase)
	require.True(t, ok)
	savedCode, ok := afterImpl.Output.(*work.CodeOutput)
	require.True(t, ok, "unchanged first effort persists baseline as CodeOutput")
	assert.Equal(t, checkout.initial, savedCode.Commit)
	assert.Equal(t, namespace+"/output", savedCode.RetainedRef)
}

func TestIntegrationWorkflowTaskRunUnchangedFollowUpReusesSelectedRevisionAcrossSaveAndReviewFailures(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
	f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "v1\n") })
	checkout := f.captureImplementationBeforeReview(taskID, repo)

	// Operator commits on top of R1 before Review 1; Review 1 selects that commit as R2 and sends back.
	checkout.write("filters.conf", "operator\n")
	checkout.stageWorkingFiles()
	require.NoError(t, checkout.commitIndex("operator adjustment", "commit"))
	operatorCommit := checkout.head
	operatorShort := operatorCommit[:7]

	script := f.withReviewCommands()
	f.configureReviewPipeline("checks", []review.Step{
		{Kind: review.KindCheck, Name: "unit", Command: script.check("unit", checkResult{code: 1}, checkResult{code: 1}, checkResult{})},
	})
	f.budget(4)
	f.withPRDelivery(repo)
	f.queueRepair(repo, aRepairCompletion(), func(*memoryWorktree) {})
	f.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "fixed\n") })

	// Run 1: Review 1 sends back, Attempt 2 makes no changes, and saving ReusedOutput fails.
	saveErr := errors.New("reused output save failed")
	f.rejectWorkWrite(taskID, saveErr, func(w *work.Workflow) bool {
		p, ok := w.LastPhase().(*work.ImplementationPhase)
		if !ok {
			return false
		}
		_, reused := p.Output.(*work.ReusedOutput)
		return reused
	})
	_, stderr1, err := f.runError("k\n", "task", "run", taskID)
	require.ErrorIs(t, err, saveErr)
	assert.Contains(t, stderr1, "  ✓ Verified unchanged output in Git ("+operatorShort+")\n")
	assert.Contains(t, stderr1, "  ! Could not save retained output\n")
	assert.Contains(t, stderr1, "    Retry with: orpheus task run "+taskID+" (without changing its input)\n")
	assert.NotContains(t, stderr1, "Committed "+operatorShort)
	assert.NotContains(t, stderr1, "reused R2")

	before, _ := f.loadFinalTask(taskID)
	require.Len(t, before.Runs, 2)
	require.Len(t, before.Reviews, 1, "failed save must not start Review 2")
	beforeImpl, ok := before.Work.ActiveWorkflow().LastPhase().(*work.ImplementationPhase)
	require.True(t, ok)
	require.NotNil(t, beforeImpl.Input)
	assert.Nil(t, beforeImpl.Output, "failed save must leave Attempt 2 output unsaved")
	attempt2Phase := before.Runs[1].Address.Phase
	expectedInput := *beforeImpl.Input

	// Run 2: Retry saves Attempt 2's ReusedOutput for R2 without relaunching, then fails reserving Review 2
	// so Attempt 2 remains the last saved phase with existing output.
	stopReview2Err := errors.New("stop before review 2")
	f.rejectWorkWrite(taskID, stopReview2Err, func(w *work.Workflow) bool {
		reviews := 0
		for _, phase := range w.Phases {
			if _, ok := phase.(*work.ReviewPhase); ok {
				reviews++
			}
		}
		return reviews >= 2
	})
	_, stderr2, err := f.execute("task", "run", taskID)
	require.ErrorIs(t, err, stopReview2Err)
	assert.Contains(t, stderr2, "◆ IMPLEMENTATION · resumed\n  Attempt: 2\n")
	assert.Contains(t, stderr2, "  ✓ No changes; reused R2 ("+operatorShort+")\n")
	assert.NotContains(t, stderr2, "Retained output:", "in-visit resumed capture must not also emit pre-existing output context")
	assert.NotContains(t, stderr2, "R3", "unchanged follow-up must reuse R2 without incrementing")
	assert.NotContains(t, stderr2, "Committed", "unchanged follow-up must not claim a new commit")
	assert.NotContains(t, stderr2, "Agent finished successfully", "resumed capture must not replay prior execution")
	assert.Len(t, f.agent.launches, 2, "resumed capture must not launch a third agent")

	mid, _ := f.loadFinalTask(taskID)
	require.Len(t, mid.Reviews, 1, "Review 2 reservation must remain unsaved")
	midWorkflow := mid.Work.ActiveWorkflow()
	midImpl, ok := midWorkflow.LastPhase().(*work.ImplementationPhase)
	require.True(t, ok)
	assert.Equal(t, &work.ReusedOutput{Input: expectedInput}, midImpl.Output, "retry persists ReusedOutput referencing R2")
	midRev, err := midWorkflow.Revision(work.OutputRef{Phase: attempt2Phase})
	require.NoError(t, err)
	assert.Equal(t, 2, midRev.Number)
	assert.Equal(t, operatorCommit, midRev.Code.Commit)

	// Run 3: Resuming Attempt 2 reports saved R2 as context (with Attempt: 2), Review 2 fails on R2,
	// and Attempt 3 commits R3 (proving multiple review passes do not increment revision numbers).
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	_, stderr3, err := f.runError("k\n", "task", "run", taskID)
	require.NoError(t, err, "stderr: %s", stderr3)
	final, _ := f.loadFinalTask(taskID)
	require.Len(t, final.Runs, 3)
	require.Len(t, final.Reviews, 3)
	r3Short := final.Runs[2].Completion.Commit[:7]
	assert.Contains(t, stderr3, "◆ IMPLEMENTATION · resumed\n  Attempt: 2\n  Retained output: R2 ("+operatorShort+")\n")
	assert.Contains(t, stderr3, "  Full task: base → R2 ("+operatorShort+")\n")
	assert.Contains(t, stderr3, "  ✓ Committed R3 for review ("+r3Short+")\n")
	assert.NotContains(t, stderr3, "No changes; reused", "existing saved output must be context, not a new accomplishment")
	assert.NotContains(t, stderr3, "R4", "review passes on reused R2 must not increment revision numbers")
	assert.Len(t, f.agent.launches, 3)
}

func TestIntegrationWorkflowTaskRunCaptureRefusesUnknownWorkWrongBranchUnfinishedOpAndRetriesHookFailure(t *testing.T) {
	setupReadyForCapture := func(t *testing.T, hookErr error) (*taskWorkflowFixture, string, *memoryWorktreeRepo, *memoryWorktree) {
		t.Helper()
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
		f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) {
			w.write("filters.conf", "updated\n")
			w.commitHookErr = hookErr
		})
		_, _, err := f.execute("task", "run", id)
		require.ErrorIs(t, err, hookErr)
		wt := f.requireTaskWorktree(repo, id)
		wt.commitHookErr = nil
		return f, id, repo, wt
	}

	t.Run("commit hook failure leaves output nil and retries cleanly", func(t *testing.T) {
		hookErr := errors.New("pre-commit hook rejected formatting")
		f, id, _, wt := setupReadyForCapture(t, hookErr)
		before, _ := f.loadFinalTask(id)
		require.Len(t, before.Runs, 1)
		assert.Nil(t, before.Work.ActiveWorkflow().Phases[1].(*work.ImplementationPhase).Output)

		// Retry captures cleanly and enters review without relaunching the implementer.
		_, _, err := f.runError("q\n", "task", "run", id)
		require.NoError(t, err)
		after, _ := f.loadFinalTask(id)
		require.NotNil(t, after.Work.ActiveWorkflow().Phases[1].(*work.ImplementationPhase).Output)
		assert.Len(t, f.agent.launches, 1)
		assert.Equal(t, "updated\n", wt.filesAt(wt.head)["filters.conf"])
	})

	t.Run("refuses unfinished native operation and wrong branch without recording output", func(t *testing.T) {
		hookErr := errors.New("stop before commit")
		f, id, repo, wt := setupReadyForCapture(t, hookErr)
		headBefore := wt.head
		refsBefore := maps.Clone(repo.refs)
		opErr := errors.New("native merge active")
		wt.operationErr = opErr
		_, _, err := f.execute("task", "run", id)
		require.ErrorIs(t, err, opErr)
		assert.Equal(t, "updated\n", wt.files["filters.conf"])
		assert.Equal(t, headBefore, wt.head)
		assert.Equal(t, refsBefore, repo.refs)
		for ref := range repo.refs {
			assert.False(t, strings.HasSuffix(ref, "/output"), "refused capture must not create retention ref %q", ref)
		}
		wt.operationErr = nil

		savedBranch := wt.branch
		wt.branch = "other"
		_, _, err = f.execute("task", "run", id)
		require.ErrorContains(t, err, "requires HEAD attached")
		assert.Equal(t, "updated\n", wt.files["filters.conf"])
		assert.Equal(t, headBefore, wt.head)
		assert.Equal(t, refsBefore, repo.refs)
		for ref := range repo.refs {
			assert.False(t, strings.HasSuffix(ref, "/output"), "refused capture must not create retention ref %q", ref)
		}
		wt.branch = savedBranch

		after, _ := f.loadFinalTask(id)
		assert.Nil(t, after.Work.ActiveWorkflow().Phases[1].(*work.ImplementationPhase).Output)
	})

	t.Run("interrupted capture retry refuses ordinary operator commit or different effort reflog prefix", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			action string
		}{
			{name: "ordinary operator commit", action: "commit"},
			{name: "different effort sharing action prefix", action: "orpheus revision refs/orpheus/revisions/other/other"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				hookErr := errors.New("stop after input checkpoint")
				f, id, repo, wt := setupReadyForCapture(t, hookErr)
				operatorCommit := f.commitOperatorChanges(wt, "Manual commit")
				wt.reflog = gitmeta.ReflogEntry{Commit: operatorCommit, Action: tc.action}
				refsBefore := maps.Clone(repo.refs)

				_, _, err := f.execute("task", "run", id)
				require.ErrorContains(t, err, "reflog does not identify this effort")
				assert.Equal(t, "updated\n", wt.files["filters.conf"])
				assert.Equal(t, operatorCommit, wt.head)
				assert.Equal(t, refsBefore, repo.refs)
				for ref := range repo.refs {
					assert.False(t, strings.HasSuffix(ref, "/output"), "refused capture must not create retention ref %q", ref)
				}
				after, _ := f.loadFinalTask(id)
				assert.Nil(t, after.Work.ActiveWorkflow().Phases[1].(*work.ImplementationPhase).Output)
			})
		}
	})
}
