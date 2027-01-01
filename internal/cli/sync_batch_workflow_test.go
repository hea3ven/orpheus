//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskSyncPollsPRBoundaryTasksAndGuardsUnexpectedPRMetadata(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	unpublished := f.createOpenTask("Not published")
	f.implementerEditsAndHandsOff(f.pr.repo, func(w *memoryWorktree) { w.write("unpublished.txt", "local output\n") })
	f.captureImplementationBeforeReview(unpublished, f.pr.repo)
	unexpectedPROpen := f.createOpenTask("Unexpected PR metadata without workflow")
	unexpectedPRInProgress := f.createOpenTask("Unexpected in-progress PR metadata")
	epic := f.createOpenTask("Tracking epic", "--type", "epic")
	f.mustExecute("task", "start", epic)
	closed := f.createOpenTask("Already closed")
	for id, url := range map[string]string{
		unexpectedPROpen:       "https://github.test/org/alpha/pull/77",
		unexpectedPRInProgress: "https://github.test/org/alpha/pull/78",
		epic:                   "https://github.test/org/alpha/pull/88",
		closed:                 "https://github.test/org/alpha/pull/99",
	} {
		item := f.backend.tasks[id]
		item.Metadata = taskmodel.Metadata{taskmodel.MetadataPRURL: url}
		switch id {
		case closed:
			item.Status = taskmodel.StatusClosed
		case unexpectedPRInProgress:
			item.Status = taskmodel.StatusInProgress
		}
		f.backend.tasks[id] = item
	}
	seedPublishedPollingTask(t, f.workflowFixture, "alpha", epic, taskWorkflowRepoRoot, "https://github.test/org/alpha/pull/88")
	seedPreThreadHistory(t, f.workflowFixture, readerDeliveredHistory(t, "alpha", closed, taskWorkflowRepoRoot, "orpheus/"+closed, workflowTime("2026-07-07T10:00:00Z")))
	before, item := f.loadFinalTask(unpublished)
	epicBefore, epicItem := f.loadFinalTask(epic)
	reads := f.pr.statusReads

	// Unstarted tasks with unexpected orpheus.pr_url surface as Needs attention and are refused by task run.
	statusOut, statusErr := f.run("", "status", "--no-truncate")
	assert.Empty(t, statusErr)
	assert.Contains(t, tableRowForTask(statusOut, unexpectedPROpen), "Needs attention")
	assert.Contains(t, tableRowForTask(statusOut, unexpectedPRInProgress), "Needs attention")
	_, _, runOpenErr := f.runError("", "task", "run", unexpectedPROpen)
	require.ErrorContains(t, runOpenErr, "orpheus.pr_url")
	_, _, runInProgressErr := f.runError("", "task", "run", unexpectedPRInProgress)
	require.ErrorContains(t, runInProgressErr, "orpheus.pr_url")

	stdout, stderr := f.run("", "task", "sync")
	require.NoError(t, state.WithGlobalMutationLock(f.paths, "next mutation", func() error { return nil }))

	assert.Empty(t, stdout)
	assert.Equal(t, 1, strings.Count(stderr, f.taskID+"  An open task"))
	assert.Contains(t, stderr, f.taskID+"  An open task\n\n◆ EXTERNAL REVIEW · resumed\n")
	assert.Contains(t, stderr, "  PR: "+fixturePRURL+"\n")
	assert.Contains(t, stderr, "  PR still open\n")
	assert.NotContains(t, stderr, "No published tasks awaiting sync")
	for _, omitted := range []string{unpublished, unexpectedPROpen, unexpectedPRInProgress, epic, closed} {
		assert.NotContains(t, stdout, omitted)
		assert.NotContains(t, stderr, omitted, "skipped batch candidate must get no progress banner")
	}
	assert.Equal(t, reads+1, f.pr.statusReads)
	after, got := f.loadFinalTask(unpublished)
	assert.Equal(t, before, after)
	assert.Equal(t, item, got)
	assert.Empty(t, got.OrpheusMetadata().PRURL)
	epicAfter, epicGot := f.loadFinalTask(epic)
	assert.Equal(t, epicBefore, epicAfter)
	assert.Equal(t, epicItem, epicGot)
	assert.NotZero(t, epicAfter.Version)
}

func TestIntegrationWorkflowTaskSyncSkipsCandidateResetDuringEarlierResolver(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	later := f.createOpenTask("Another published task")
	const url = "https://github.test/org/alpha/pull/99"
	branch, dir := f.expectedTarget(later)
	item := syncTask(later, url)
	item.Metadata[taskmodel.MetadataBranch] = branch
	item.Metadata[taskmodel.MetadataWorktree] = dir
	f.backend.tasks[later] = item
	seedPublishedPollingTask(t, f.workflowFixture, "alpha", later, dir, url)
	repo := f.pr.repo
	head := repo.originHeads["main"]
	repo.addCheckout(dir, branch, head)
	checkout := f.requireTaskWorktree(repo, later)
	checkout.write("operator.txt", "keep this edit\n")
	checkout.stageWorkingFiles()
	checkout.write("operator.txt", "unstaged changes\n")
	f.resolvingAgent(nil)
	f.agent.afterStart = func() error {
		out, _ := f.run("y\n", "task", "reset", later)
		require.Contains(t, out, "Restart scheduled")
		return nil
	}

	stdout, stderr := f.run("", "task", "sync")

	assert.Empty(t, stdout)
	assert.Contains(t, stderr, f.taskID+"  An open task\n")
	assert.NotContains(t, stderr, later)
	final, _ := f.loadFinalTask(later)
	assert.NotNil(t, final.Work.ActiveWorkflow().ResetRequestedAt)
	assert.Equal(t, head, checkout.head)
	assert.Equal(t, "unstaged changes\n", checkout.files["operator.txt"])
	assert.Equal(t, "keep this edit\n", checkout.index["operator.txt"])
	assert.Len(t, f.agent.launches, 2, "only the original implementation and the first task's resolver")
}

type unavailableSyncTasks struct{ *memoryTaskBackend }

func TestIntegrationWorkflowTaskSyncContinuesAfterGitAndConflictAgentFailures(t *testing.T) {
	for _, failure := range []string{"Git update", "conflict agent"} {
		t.Run(failure, func(t *testing.T) {
			f := newDeliveredSyncFixture(t)
			cause := errors.New("repair unavailable")
			if failure == "Git update" {
				f.syncGit.behind = true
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

			stdout, stderr, err := f.runError("", "task", "sync")

			require.ErrorContains(t, err, "task sync failed for 1 item", "stdout: %s; stderr: %s", stdout, stderr)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "EXTERNAL REVIEW")
			assert.Contains(t, stderr, "Error: "+f.taskID+" (alpha): sync:")
			assert.Contains(t, stderr, "repair unavailable")
			assert.Contains(t, stderr, current+"  Task "+current+"\n\n◆ EXTERNAL REVIEW · resumed\n  PR: https://github.test/org/alpha/pull/99\n")
			assert.Contains(t, stderr, "  PR still open\n")
			assert.Equal(t, head, f.checkout.head)
			assert.Equal(t, remote, f.remoteHead())
			state, item := f.loadFinalTask(f.taskID)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			assert.Nil(t, state.ActiveSyncConflict)
			require.Len(t, f.syncGit.calls, 1)
			assert.Equal(t, branchsync.TaskBranchUpdateConflictsOnly, f.syncGit.calls[0].UpdatePolicy)
			native := state.Work.Workflows[0].Phases[4].(*work.ExternalReviewPhase).BranchSyncs
			require.Len(t, native, 1)
			require.NotNil(t, native[0].Rollback, "a failed native begin or resolver can settle only by independently verified restoration")
			assert.Contains(t, native[0].Rollback.Reason, cause.Error())
			if failure == "conflict agent" {
				assert.Contains(t, stderr, strings.Join([]string{
					"  ✓ Restored branch checkpoint " + head[:7],
					"    Retry with: orpheus task run " + f.taskID,
				}, "\n")+"\n")
				assert.Equal(t, 1, f.syncGit.rollbacks)
				assert.False(t, f.syncGit.mergeActive)
				events := resolverEvents(state.Events)
				require.Len(t, events, 2)
				assert.Equal(t, taskstate.EventSyncConflictFailed, events[1].Type)
				assert.Equal(t, taskstate.RunStatusFailed, events[1].Execution.Status)
			} else {
				assert.Contains(t, stderr, strings.Join([]string{
					"  ✓ Verified branch checkpoint " + head[:7] + " unchanged",
					"    Retry with: orpheus task run " + f.taskID,
				}, "\n")+"\n")
				assert.Empty(t, resolverEvents(state.Events))
				assert.Len(t, f.agent.launches, 1)
			}
		})
	}
}

func (*unavailableSyncTasks) List(context.Context) ([]taskmodel.Task, error) {
	return nil, errors.New("task source unavailable")
}

func TestIntegrationWorkflowTaskSyncStreamsCrossRepoResultsAndReturnsNonZeroAfterFailures(t *testing.T) {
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
			pr.statuses = map[string]pullrequest.State{fixturePRURL: pullrequest.StateOpen, mergedURL: pullrequest.StateMerged, closedURL: pullrequest.StateClosed}
			f.backend.tasks[openID] = syncTask(openID, fixturePRURL)
			reads := pr.statusReads
			f.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				switch source.Repository.ID {
				case "alpha":
					return readOnlyTaskBackend{ReadBackend: f.backend}, nil
				case "beta":
					return closeOnlyTaskBackend{
						readOnlyTaskBackend: readOnlyTaskBackend{ReadBackend: betaTasks},
						CloseMutator:        betaTasks,
					}, nil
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

			stdout, stderr, err := f.runError("", "task", "sync")

			require.ErrorContains(t, err, "task sync failed for 2 item")
			if !factoryFailure {
				openBanner := openID + "  Task " + openID
				closedBanner := "beta-closed  Task beta-closed"
				mergedBanner := "beta-merged  Task beta-merged"
				assert.Equal(t, 1, strings.Count(stderr, openBanner))
				assert.Equal(t, 1, strings.Count(stderr, closedBanner))
				assert.Equal(t, 1, strings.Count(stderr, mergedBanner))
				assert.NotContains(t, stderr, unpublished, "skipped batch candidate must get no banner")
				assert.Equal(t, []string{
					"◆ EXTERNAL REVIEW · resumed",
					"◆ EXTERNAL REVIEW · resumed",
					"◆ EXTERNAL REVIEW · resumed",
					"◆ FINALIZATION",
				}, extractPhaseHeadings(stderr))
				openIdx := strings.Index(stderr, openBanner+"\n\n◆ EXTERNAL REVIEW · resumed\n")
				closedIdx := strings.Index(stderr, "\n\n"+closedBanner+"\n\n◆ EXTERNAL REVIEW · resumed\n")
				mergedIdx := strings.Index(stderr, "\n\n"+mergedBanner+"\n\n◆ EXTERNAL REVIEW · resumed\n")
				finalizationIdx := strings.Index(stderr, "◆ FINALIZATION\n")
				require.NotEqual(t, -1, openIdx)
				require.NotEqual(t, -1, closedIdx, "shared batch reporter must separate admitted task banners")
				require.NotEqual(t, -1, mergedIdx, "shared batch reporter must separate admitted task banners")
				require.NotEqual(t, -1, finalizationIdx)
				assert.Less(t, openIdx, closedIdx)
				assert.Less(t, closedIdx, mergedIdx)
				assert.Less(t, mergedIdx, finalizationIdx)
				assert.Contains(t, stderr, strings.Join([]string{
					"  PR: " + fixturePRURL,
					"  Branch: orpheus/" + openID + " → main",
					"",
					"  PR still open",
				}, "\n")+"\n")
				assert.Contains(t, stderr, strings.Join([]string{
					"  PR: " + closedURL,
					"  Branch: orpheus/beta-closed → main",
					"",
					"  ! PR closed without merging",
					"    Task remains open",
					"    Cancel with: orpheus task cancel beta-closed",
				}, "\n")+"\n")
				assert.Contains(t, stderr, strings.Join([]string{
					"  PR: " + mergedURL,
					"  Branch: orpheus/beta-merged → main",
					"",
					"  ✓ PR merged",
				}, "\n")+"\n")
				finalizationSection := stderr[finalizationIdx:]
				assert.NotContains(t, finalizationSection, "Merged PR:", "live handoff from External Review must not repeat PR delivery details")
				assert.NotContains(t, finalizationSection, "Task already closed")
				assert.Contains(t, finalizationSection, "  ✓ Closed task\n")
				assert.NotContains(t, finalizationSection, "Confirmed task closed")
				assert.NotContains(t, finalizationSection, "Removed worktree", "repo-root execution must stop at closure")
				assert.NotContains(t, finalizationSection, "Confirmed worktree absent", "repo-root execution must stop at closure")
				assert.NotContains(t, finalizationSection, "Retained worktree", "repo-root execution must stop at closure")
			}
			assert.Empty(t, stdout)
			assert.NotContains(t, stderr, unpublished)
			assert.Contains(t, stderr, "Error: repo gamma:")
			assert.Contains(t, stderr, "task source unavailable")
			assert.Contains(t, stderr, "Error: beta-closed (beta): sync:")
			assert.Contains(t, stderr, "closed without merge")
			if factoryFailure {
				assert.Contains(t, stderr, "create_scan_backend:")
			} else {
				assert.Contains(t, stderr, "scan_tasks:")
			}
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
