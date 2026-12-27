//go:build integration

package cli_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowClosureSucceedsWhenWorktreeRemovalFails(t *testing.T) {
	for _, flow := range []publication.IntegrationFlow{publication.IntegrationFlowPullRequest, publication.IntegrationFlowDirectMerge} {
		t.Run(string(flow), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			var taskID string
			var checkout *memoryWorktree
			var repo *memoryWorktreeRepo
			var pr *memoryHostedPR
			if flow == publication.IntegrationFlowPullRequest {
				taskID, checkout, pr = f.withDeliveredPR()
				repo = pr.repo
				pr.state = pullrequest.StateMerged
			} else {
				var direct *memoryDirectGit
				taskID, checkout, direct = f.withCapturedDirectInput()
				repo = direct.memoryWorktreeRepo
			}
			f.withWorktreeCleanup(repo)
			dir := checkout.dir
			before, item := f.loadFinalTask(taskID)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Contains(t, repo.worktrees, dir)
			closes := 0
			backend := &publicationSourceFault{memoryTaskBackend: f.backend, beforeClose: func() {
				closes++
				// Introduce local changes after delivery but before cleanup.
				checkout.write("local.txt", "operator-owned changes\n")
			}}
			f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) { return backend, nil }

			var stdout, stderr string
			if pr != nil {
				stdout, stderr = f.run("", "task", "sync")
			} else {
				stdout, stderr = f.run("a\n", "task", "run", taskID)
			}
			assert.Contains(t, stderr, "TASK")
			finalIdx := strings.Index(stderr, "◆ FINALIZATION\n")
			require.NotEqual(t, -1, finalIdx)
			firstFinalSection := stderr[finalIdx:]
			assert.NotContains(t, firstFinalSection, "Merged PR:", "live handoff must not repeat delivery details")
			assert.NotContains(t, firstFinalSection, "Delivered:", "live handoff must not repeat delivery details")
			assert.NotContains(t, firstFinalSection, "Task already closed")
			assert.Contains(t, firstFinalSection, strings.Join([]string{
				"  ✓ Closed task",
				"  ! Retained worktree " + dir,
				"    Reason: remove deterministic worktree without force: worktree contains modified or untracked files",
				"    Retry with: orpheus task run " + taskID,
			}, "\n")+"\n")
			assert.NotContains(t, firstFinalSection, "Removed worktree")
			assert.NotContains(t, firstFinalSection, "Confirmed worktree absent")
			assert.Contains(t, stdout, "task was closed")

			assert.Contains(t, stdout, "Worktree "+dir+" was retained")
			assert.Contains(t, stdout, "worktree contains modified or untracked files")
			assert.Contains(t, repo.worktrees, dir)
			assert.Equal(t, "operator-owned changes\n", checkout.files["local.txt"])
			saved, item := f.loadFinalTask(taskID)
			assert.Equal(t, taskmodel.StatusClosed, item.Status)
			require.NotEmpty(t, saved.Events)
			assert.Equal(t, taskstate.EventTaskClosed, saved.Events[len(saved.Events)-1].Type)
			for _, event := range saved.Events {
				assert.NotEqual(t, taskstate.EventWorktreeRemoved, event.Type)
			}
			checkout.remove("local.txt")
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
				next, err := workstate.Decode(data)
				if err != nil {
					return err
				}
				final := next.Workflows[0].LastPhase().(*work.FinalizationPhase)
				for _, observation := range final.Cleanup {
					if _, removed := observation.(*work.WorktreeRemoved); removed {
						return errors.New("cleanup receipt lost")
					}
				}
				return nil
			}))
			output, saveFailStderr := f.run("", "task", "run", taskID)
			assert.Contains(t, output, "cleanup receipt lost")
			assert.Equal(t, []string{"◆ FINALIZATION · resumed"}, extractPhaseHeadings(saveFailStderr))
			assert.Contains(t, saveFailStderr, strings.Join([]string{
				"◆ FINALIZATION · resumed",
				"  Task already closed",
			}, "\n")+"\n")
			assert.Contains(t, saveFailStderr, "  ! Removed worktree "+dir+" · cleanup history not saved\n")
			assert.Contains(t, saveFailStderr, "    Reason: ")
			assert.Contains(t, saveFailStderr, "cleanup receipt lost\n    Retry with: orpheus task run "+taskID+"\n")
			assert.NotContains(t, saveFailStderr, "Retained worktree", "failed local cleanup receipt must not claim a retained worktree")
			assert.NotContains(t, saveFailStderr, "  ✓ Removed worktree")
			assert.NotContains(t, saveFailStderr, "Closed task")
			assert.NotContains(t, saveFailStderr, "Confirmed task closed")
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			unrecorded, _ := f.loadFinalTask(taskID)
			assert.Equal(t, taskstate.EventTaskClosed, unrecorded.Events[len(unrecorded.Events)-1].Type)
			assert.NotContains(t, repo.worktrees, dir, "native removal survives a failed cleanup receipt")
			_, absentStderr := f.run("", "task", "sync")
			assert.Equal(t, []string{"◆ FINALIZATION · resumed"}, extractPhaseHeadings(absentStderr))
			assert.Contains(t, absentStderr, strings.Join([]string{
				"◆ FINALIZATION · resumed",
				"  Task already closed",
			}, "\n")+"\n")
			assert.Contains(t, absentStderr, "  ✓ Confirmed worktree absent\n")
			assert.NotContains(t, absentStderr, "Removed worktree", "retry when worktree is already absent must not claim a new removal")
			assert.NotContains(t, absentStderr, "Retained worktree")
			assert.NotContains(t, absentStderr, "Closed task")
			assert.NotContains(t, absentStderr, "Confirmed task closed")
			cleaned, _ := f.loadFinalTask(taskID)
			assert.Equal(t, 1, closes, "cleanup retries must not repeat source closure")
			assert.NotContains(t, repo.worktrees, dir)
			assert.Equal(t, taskstate.EventWorktreeRemoved, cleaned.Events[len(cleaned.Events)-1].Type)
			assert.Equal(t, before.Runs, cleaned.Runs)
			assert.Equal(t, saved.Reviews, cleaned.Reviews)
			facts := taskstate.FinalizationFacts(saved)
			require.NotNil(t, facts.PushedAt)
			assert.Equal(t, facts, taskstate.FinalizationFacts(cleaned), "cleanup retries preserve delivery and closure facts")
			if pr != nil {
				assert.Equal(t, pullrequest.StateMerged, pr.state)
			}
		})
	}
}

func TestIntegrationWorkflowFinalizationContextWriteFailureStopsBeforeEffects(t *testing.T) {
	t.Run("direct delivery entry stops before closure intent", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, direct := f.withCapturedDirectInput()
		intentErr := errors.New("closure intent write failed")
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
			next, err := workstate.Decode(data)
			if err != nil {
				return err
			}
			if final, ok := next.Workflows[0].LastPhase().(*work.FinalizationPhase); ok && final.ClosureIntentAt != nil {
				return intentErr
			}
			return nil
		}))
		_, _, err := f.runError("a\n", "task", "run", id)
		require.ErrorIs(t, err, intentErr)
		require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

		closes := 0
		backend := &publicationSourceFault{
			memoryTaskBackend: f.backend,
			beforeClose:       func() { closes++ },
		}
		f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) { return backend, nil }
		before, beforeItem := f.loadFinalTask(id)
		require.Nil(t, inspectTaskRunWorkflow(t, f, id).ClosureIntentAt)

		writeErr := errors.New("stderr unavailable before closure intent")
		stderr := &failOnStderrToken{token: "  Delivered: ", err: writeErr}
		err = f.runWithWriters("", io.Discard, stderr, "task", "run", id)

		require.ErrorIs(t, err, writeErr)
		assert.Contains(t, stderr.buf.String(), "◆ FINALIZATION\n")
		assert.Zero(t, closes, "failed context write must stop before closing the task")
		assert.Contains(t, direct.worktrees, checkout.dir)
		after, afterItem := f.loadFinalTask(id)
		assert.Equal(t, before, after)
		assert.Equal(t, beforeItem, afterItem)
		assert.Nil(t, inspectTaskRunWorkflow(t, f, id).ClosureIntentAt, "failed context write must stop before recording closure intent")
	})

	t.Run("pending closure stops before source close", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withDeliveredPR()
		pr.state = pullrequest.StateMerged
		f.withWorktreeCleanup(pr.repo)
		closes := 0
		backend := &publicationSourceFault{
			memoryTaskBackend: f.backend,
			closeError:        errors.New("temporary source failure"),
			beforeClose:       func() { closes++ },
		}
		f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) { return backend, nil }
		_, _, err := f.runError("", "task", "run", id)
		require.ErrorContains(t, err, "temporary source failure")
		require.Equal(t, 1, closes)

		backend.closeError = nil
		before, beforeItem := f.loadFinalTask(id)
		writeErr := errors.New("stderr unavailable before closure")
		stderr := &failOnStderrToken{token: "  Merged PR: ", err: writeErr}
		err = f.runWithWriters("", io.Discard, stderr, "task", "run", id)

		require.ErrorIs(t, err, writeErr)
		assert.Contains(t, stderr.buf.String(), "◆ FINALIZATION · resumed\n")
		assert.Equal(t, 1, closes, "failed context write must stop before closing the task")
		assert.Contains(t, pr.repo.worktrees, checkout.dir)
		after, afterItem := f.loadFinalTask(id)
		assert.Equal(t, before, after)
		assert.Equal(t, beforeItem, afterItem)
	})

	t.Run("pending cleanup stops before worktree removal", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id, checkout, pr := f.withDeliveredPR()
		pr.state = pullrequest.StateMerged
		f.withWorktreeCleanup(pr.repo)
		checkout.write("dirty.txt", "keep until clean\n")
		f.run("", "task", "run", id)
		checkout.remove("dirty.txt")
		before, beforeItem := f.loadFinalTask(id)

		writeErr := errors.New("stderr unavailable before cleanup")
		stderr := &failOnStderrToken{token: "  Task already closed", err: writeErr}
		err := f.runWithWriters("", io.Discard, stderr, "task", "run", id)

		require.ErrorIs(t, err, writeErr)
		assert.Contains(t, stderr.buf.String(), "◆ FINALIZATION · resumed\n")
		assert.Contains(t, pr.repo.worktrees, checkout.dir, "failed context write must stop before removing worktree")
		after, afterItem := f.loadFinalTask(id)
		assert.Equal(t, before, after)
		assert.Equal(t, beforeItem, afterItem)
	})
}

func TestIntegrationWorkflowFinalizationDistinguishesExternalCloseAndAbsentWorktreeSaveFailure(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := f.withDeliveredPR()
	pr.state = pullrequest.StateMerged
	f.withWorktreeCleanup(pr.repo)
	// Simulate an externally closed task and an already-removed worktree before Finalization runs.
	delete(pr.repo.worktrees, checkout.dir)
	closes := 0
	backend := &publicationSourceFault{
		memoryTaskBackend: f.backend,
		beforeClose:       func() { closes++ },
	}
	f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) { return backend, nil }
	// Mark the task closed in the backend right after External Review records PRMerged,
	// and fail saving the confirmed closure receipt first.
	closureSaveErr := errors.New("confirmed closure receipt lost")
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
		next, err := workstate.Decode(data)
		if err != nil {
			return err
		}
		if ext, ok := next.Workflows[0].LastPhase().(*work.ExternalReviewPhase); ok && ext.Outcome != nil && ext.Outcome.State == work.PRMerged {
			item := f.backend.tasks[id]
			item.Status = taskmodel.StatusClosed
			f.backend.tasks[id] = item
		}
		if final, ok := next.Workflows[0].LastPhase().(*work.FinalizationPhase); ok && final.Closure != nil && len(final.Cleanup) == 0 {
			return closureSaveErr
		}
		return nil
	}))

	_, closureSaveFailStderr, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, closureSaveErr)
	assert.Zero(t, closes, "externally closed task must not invoke Close")
	firstFinalIdx := strings.Index(closureSaveFailStderr, "◆ FINALIZATION\n")
	require.NotEqual(t, -1, firstFinalIdx)
	closureFailSection := closureSaveFailStderr[firstFinalIdx:]
	assert.Contains(t, closureFailSection, strings.Join([]string{
		"  ! Confirmed task closed · closure not saved",
		"    Retry with: orpheus task run " + id,
	}, "\n")+"\n")
	assert.NotContains(t, closureFailSection, "Closed task · closure not saved")
	assert.NotContains(t, closureFailSection, "  ✓ Confirmed task closed\n")
	assert.NotContains(t, closureFailSection, "  ✓ Closed task\n")
	assert.NotContains(t, closureFailSection, "Confirmed worktree absent")
	assert.NotContains(t, closureFailSection, "Removed worktree")
	assert.NotContains(t, closureFailSection, "Retained worktree")
	unrecordedClosure, itemAfterClosureFail := f.loadFinalTask(id)
	assert.Equal(t, taskmodel.StatusClosed, itemAfterClosureFail.Status)
	assert.Nil(t, taskstate.FinalizationFacts(unrecordedClosure).ClosedAt, "failed closure save must leave ClosedAt nil until retry succeeds")

	// Allow closure to save on retry, then fail saving the absent-worktree cleanup receipt.
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
		next, err := workstate.Decode(data)
		if err != nil {
			return err
		}
		if final, ok := next.Workflows[0].LastPhase().(*work.FinalizationPhase); ok && len(final.Cleanup) > 0 {
			return errors.New("absent cleanup receipt lost")
		}
		return nil
	}))

	_, cleanupSaveFailStderr := f.run("", "task", "run", id)

	assert.Zero(t, closes, "externally closed task must not invoke Close")
	assert.Equal(t, []string{"◆ FINALIZATION · resumed"}, extractPhaseHeadings(cleanupSaveFailStderr))
	assert.Contains(t, cleanupSaveFailStderr, strings.Join([]string{
		"◆ FINALIZATION · resumed",
		"  Merged PR: " + fixturePRURL,
	}, "\n")+"\n")
	assert.Contains(t, cleanupSaveFailStderr, strings.Join([]string{
		"  ✓ Confirmed task closed",
		"  ! Confirmed worktree absent · cleanup history not saved",
	}, "\n")+"\n")
	assert.Contains(t, cleanupSaveFailStderr, "    Reason: ")
	assert.Contains(t, cleanupSaveFailStderr, "absent cleanup receipt lost\n    Retry with: orpheus task run "+id+"\n")
	assert.NotContains(t, cleanupSaveFailStderr, "  ✓ Closed task\n")
	assert.NotContains(t, cleanupSaveFailStderr, "Removed worktree")
	assert.NotContains(t, cleanupSaveFailStderr, "Retained worktree")
	unrecordedCleanup, itemAfterCleanupFail := f.loadFinalTask(id)
	assert.Equal(t, taskmodel.StatusClosed, itemAfterCleanupFail.Status)
	require.NotNil(t, taskstate.FinalizationFacts(unrecordedCleanup).ClosedAt)
	require.NotEmpty(t, unrecordedCleanup.Events)
	assert.Equal(t, taskstate.EventTaskClosed, unrecordedCleanup.Events[len(unrecordedCleanup.Events)-1].Type)
	for _, event := range unrecordedCleanup.Events {
		assert.NotEqual(t, taskstate.EventWorktreeRemoved, event.Type)
	}

	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	_, retryStderr := f.run("", "task", "run", id)
	assert.Equal(t, []string{"◆ FINALIZATION · resumed"}, extractPhaseHeadings(retryStderr))
	assert.Contains(t, retryStderr, strings.Join([]string{
		"◆ FINALIZATION · resumed",
		"  Task already closed",
	}, "\n")+"\n")
	assert.Contains(t, retryStderr, "  ✓ Confirmed worktree absent\n")
	assert.NotContains(t, retryStderr, "Removed worktree")
	assert.NotContains(t, retryStderr, "Retained worktree")
	assert.NotContains(t, retryStderr, "Closed task")
	assert.NotContains(t, retryStderr, "Confirmed task closed")
	finalState, finalItem := f.loadFinalTask(id)
	assert.Zero(t, closes, "cleanup retry must not invoke Close")
	assert.Equal(t, taskmodel.StatusClosed, finalItem.Status)
	require.NotEmpty(t, finalState.Events)
	assert.Equal(t, taskstate.EventWorktreeRemoved, finalState.Events[len(finalState.Events)-1].Type)
	assert.Equal(t, taskstate.FinalizationFacts(unrecordedCleanup), taskstate.FinalizationFacts(finalState))
}
