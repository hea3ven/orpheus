//go:build integration

package cli_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskSyncAllPollsPRBoundaryTasks(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	unpublished := f.createOpenTask("Not published")
	f.implementerEditsAndHandsOff(f.pr.repo, func(w *memoryWorktree) { w.write("unpublished.txt", "local output\n") })
	f.captureImplementationBeforeReview(unpublished, f.pr.repo)
	epic := f.createOpenTask("Tracking epic", "--type", "epic")
	closed := f.createOpenTask("Already closed")
	for id, url := range map[string]string{epic: "https://github.test/org/alpha/pull/88", closed: "https://github.test/org/alpha/pull/99"} {
		item := f.backend.tasks[id]
		item.Metadata = taskmodel.Metadata{taskmodel.MetadataPRURL: url}
		if id == closed {
			item.Status = taskmodel.StatusClosed
		}
		f.backend.tasks[id] = item
	}
	seedPreThreadHistory(t, f.workflowFixture, readerDeliveredHistory(t, "alpha", closed, taskWorkflowRepoRoot, "orpheus/"+closed, workflowTime("2026-07-07T10:00:00Z")))
	before, item := f.loadFinalTask(unpublished)
	reads := f.pr.statusReads

	guarded := &batchLockBackend{memoryTaskBackend: f.backend, check: func() {
		err := state.WithGlobalMutationLock(f.paths, "competing mutation", func() error { return nil })
		var busy *state.LockAcquisitionError
		require.ErrorAs(t, err, &busy)
	}}
	f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) { return guarded, nil }
	stdout, stderr := f.run("", "task", "sync", "--all")
	require.NoError(t, state.WithGlobalMutationLock(f.paths, "next mutation", func() error { return nil }))

	assert.Contains(t, stderr, "EXTERNAL REVIEW")
	assert.Contains(t, stdout, "Open/in-review PRs (1):")
	assert.Contains(t, stdout, f.taskID+" (alpha): PR "+fixturePRURL+" is still open for review")
	for _, omitted := range []string{unpublished, epic, closed} {
		assert.NotContains(t, stdout, omitted)
	}
	assert.Equal(t, reads+1, f.pr.statusReads)
	after, got := f.loadFinalTask(unpublished)
	assert.Equal(t, before, after)
	assert.Equal(t, item, got)
	assert.Empty(t, got.OrpheusMetadata().PRURL)
}

// A competing mutation must be excluded during both discovery and selected sync.
type batchLockBackend struct {
	*memoryTaskBackend
	check func()
}

func (b *batchLockBackend) List(ctx context.Context) ([]taskmodel.Task, error) {
	b.check()
	return b.memoryTaskBackend.List(ctx)
}

func (b *batchLockBackend) Get(ctx context.Context, id string) (taskmodel.Task, error) {
	b.check()
	return b.memoryTaskBackend.Get(ctx, id)
}

type unavailableSyncTasks struct{ *memoryTaskBackend }

func TestIntegrationWorkflowTaskSyncAllContinuesAfterGitAndConflictAgentFailures(t *testing.T) {
	for _, failure := range []string{"Git update", "conflict agent"} {
		t.Run(failure, func(t *testing.T) {
			f := newDeliveredSyncFixture(t)
			cause := errors.New("repair unavailable")
			if failure == "Git update" {
				f.syncGit.syncError = cause
			} else {
				f.resolvingAgent(cause)
			}
			current := f.createOpenTask("Already under external review")
			f.backend.tasks[current] = syncTask(current, "https://github.test/org/alpha/pull/99")
			seedPublishedPollingTask(t, f.workflowFixture, "alpha", current, taskWorkflowRepoRoot, "https://github.test/org/alpha/pull/99")
			f.pr.statuses = map[string]pullrequest.State{"https://github.test/org/alpha/pull/99": pullrequest.StateOpen}
			head := f.checkout.head
			remote := f.remoteHead()

			stdout, stderr, err := f.runError("", "task", "sync", "--all")

			require.ErrorContains(t, err, "task sync --all failed for 1 item", "stdout: %s; stderr: %s", stdout, stderr)
			assert.Contains(t, stderr, "EXTERNAL REVIEW")
			assert.Contains(t, stdout, "repair unavailable")
			assert.Contains(t, stdout, current+" (alpha): PR")
			assert.Contains(t, stdout, "Open/in-review PRs (1):")
			assert.Equal(t, head, f.checkout.head)
			assert.Equal(t, remote, f.remoteHead())
			state, item := f.loadFinalTask(f.taskID)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Nil(t, state.ActiveSyncConflict)
			require.Len(t, f.syncGit.calls, 1)
			assert.Equal(t, gitmeta.TaskBranchUpdateConflictsOnly, f.syncGit.calls[0].UpdatePolicy)
			native := state.Work.Workflows[0].Phases[4].(*work.ExternalReviewPhase).BranchSyncs
			require.Len(t, native, 1)
			require.NotNil(t, native[0].Rollback, "a failed native begin or resolver can settle only by independently verified restoration")
			assert.Contains(t, native[0].Rollback.Reason, cause.Error())
			if failure == "conflict agent" {
				assert.Equal(t, 1, f.syncGit.rollbacks)
				assert.False(t, f.syncGit.mergeActive)
				events := resolverEvents(state.Events)
				require.Len(t, events, 2)
				assert.Equal(t, taskstate.EventSyncConflictFailed, events[1].Type)
				assert.Equal(t, taskstate.RunStatusFailed, events[1].Execution.Status)
			} else {
				assert.Empty(t, resolverEvents(state.Events))
				assert.Len(t, f.agent.launches, 1)
			}

		})
	}
}

func (*unavailableSyncTasks) List(context.Context) ([]taskmodel.Task, error) {
	return nil, errors.New("task source unavailable")
}

func TestIntegrationWorkflowTaskSyncAllGroupsCrossRepoResultsAndReturnsNonZeroAfterFailures(t *testing.T) {
	for _, factoryFailure := range []bool{false, true} {
		t.Run(fmt.Sprintf("factory failure=%t", factoryFailure), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			openID, _, pr := f.withDeliveredPR()
			alpha := f.loadFinalRegistry().Repos[0]
			beta := aRegisteredRepo("beta")
			gamma := aRegisteredRepo("gamma")
			f.withRegisteredRepos(alpha, beta, gamma)
			unpublished := f.createOpenTask("Not yet published")
			mergedURL, closedURL := "https://github.test/org/beta/pull/88", "https://github.test/org/beta/pull/99"
			betaTasks := newMemoryTaskBackend([]taskmodel.Task{syncTask("beta-merged", mergedURL), syncTask("beta-closed", closedURL)})
			gammaTasks := &unavailableSyncTasks{newMemoryTaskBackend(nil)}
			// Keep this case at the batch routing boundary: Alpha already has a
			// verified receipt, and Beta contributes imported external PR histories.
			pr.statuses = map[string]pullrequest.State{fixturePRURL: pullrequest.StateOpen, mergedURL: pullrequest.StateMerged, closedURL: pullrequest.StateClosed}
			f.backend.tasks[openID] = syncTask(openID, fixturePRURL)
			reads := pr.statusReads
			f.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				switch source.Repository.ID {
				case "alpha":
					return f.backend, nil
				case "beta":
					return betaTasks, nil
				case "gamma":
					if factoryFailure {
						return nil, errors.New("task source unavailable")
					}
					return gammaTasks, nil
				default:
					return nil, errors.New("unknown repository")
				}
			}
			seedPublishedPollingTask(t, f.workflowFixture, "beta", "beta-merged", beta.Path, mergedURL)
			seedPublishedPollingTask(t, f.workflowFixture, "beta", "beta-closed", beta.Path, closedURL)
			failedBefore, err := betaTasks.Get(context.Background(), "beta-closed")
			require.NoError(t, err)
			failedStateBefore, err := f.taskStore.Load("beta", "beta-closed")
			require.NoError(t, err)

			stdout, stderr, err := f.runError("", "task", "sync", "--all")

			require.ErrorContains(t, err, "task sync --all failed for 2 item")
			assert.Contains(t, stderr, "EXTERNAL REVIEW")
			for _, want := range []string{
				"Open/in-review PRs (1):", openID + " (alpha): PR " + fixturePRURL + " is still open for review",
				"Merged/closed tasks (1):", "beta-merged (beta): PR " + mergedURL + " is merged; backend task was closed",
				"Errors (2):", "repo gamma:", "task source unavailable", "beta-closed (beta): sync:", "closed without merge",
			} {
				assert.Contains(t, stdout, want)
			}
			if factoryFailure {
				assert.Contains(t, stdout, "create_scan_backend:")
			} else {
				assert.Contains(t, stdout, "scan_tasks:")
			}
			assert.NotContains(t, stdout, unpublished)
			assert.Equal(t, reads+3, pr.statusReads)
			merged, err := betaTasks.Get(t.Context(), "beta-merged")
			require.NoError(t, err)
			assert.Equal(t, taskmodel.StatusClosed, merged.Status)
			closed, err := betaTasks.Get(context.Background(), "beta-closed")
			require.NoError(t, err)
			assert.Equal(t, failedBefore, closed)
			failedStateAfter, err := f.taskStore.Load("beta", "beta-closed")
			require.NoError(t, err)
			assert.Equal(t, failedStateBefore.Runs, failedStateAfter.Runs)
			assert.Equal(t, failedStateBefore.Reviews, failedStateAfter.Reviews)
			assert.Equal(t, work.PRClosedUnmerged, failedStateAfter.Work.Workflows[0].LastPhase().(*work.ExternalReviewPhase).Outcome.State)
			state, err := f.taskStore.Load("beta", "beta-merged")
			require.NoError(t, err)
			assertMergedAudit(t, state.Events[len(state.Events)-1], mergedURL)
		})
	}
}
