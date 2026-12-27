//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskSyncUpdatesBranchAndRetriesPushWithoutAnotherMerge(t *testing.T) {
	base := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := base.withCapturedPRInput()
	const destination = "release/next"
	registry := base.loadFinalRegistry()
	registry.Repos[0].DefaultBranch = destination
	require.NoError(t, base.registryStore.Save(registry))
	pr.repo.originHeads[destination] = checkout.initial
	base.run("a\n", "task", "run", id)
	require.NotNil(t, pr.request)
	require.Equal(t, destination, pr.request.BaseBranch)
	// Later configuration cannot retarget synchronization of the existing PR.
	registry.Repos[0].DefaultBranch = "main"
	require.NoError(t, base.registryStore.Save(registry))
	pr.repo.advanceOriginMain("unrelated default branch update")
	f := base.withSyncGit(id, checkout, pr)
	f.syncGit.behind = true
	f.syncGit.pushError = errors.New("origin unavailable")
	originalLocal, originalRemote := f.checkout.head, f.remoteHead()

	stdout, stderr, err := f.runError("", "task", "run", f.taskID)

	require.ErrorIs(t, err, f.syncGit.pushError)
	assert.Empty(t, stdout)
	head := f.checkout.head
	assert.Contains(t, stderr, strings.Join([]string{
		"◆ EXTERNAL REVIEW · resumed",
		"  PR: " + fixturePRURL,
		"  Branch: " + f.checkout.branch + " → " + destination,
		"",
		"  PR still open",
	}, "\n")+"\n")
	mergedIdx := strings.Index(stderr, "  ✓ Merged "+destination+" into local "+f.checkout.branch+" ("+head[:7]+")\n")
	unconfirmedIdx := strings.Index(stderr, strings.Join([]string{
		"  ! Local " + f.checkout.branch + " at " + head[:7] + " · remote push not confirmed",
		"    Retry with: orpheus task run " + f.taskID,
	}, "\n")+"\n")
	require.NotEqual(t, -1, mergedIdx, "local merge success must stay visible when push fails")
	require.NotEqual(t, -1, unconfirmedIdx)
	assert.Less(t, mergedIdx, unconfirmedIdx)
	assert.NotContains(t, stderr, "  ✓ Pushed "+f.checkout.branch)
	assert.NotEqual(t, head, f.remoteHead())
	assert.Equal(t, 1, f.syncGit.commits)

	_, failedRetryStderr, err := f.runError("", "task", "run", f.taskID)
	require.ErrorIs(t, err, f.syncGit.pushError)
	assert.Contains(t, failedRetryStderr, strings.Join([]string{
		"  ! Local " + f.checkout.branch + " at " + head[:7] + " · remote push not confirmed",
		"    Retry with: orpheus task run " + f.taskID,
	}, "\n")+"\n")
	assert.NotContains(t, failedRetryStderr, "updated at", "resumed push retry must not claim a fresh local update")
	assert.NotContains(t, failedRetryStderr, "Merged ", "resumed push retry must not replay the earlier local merge")
	assert.Equal(t, 1, f.syncGit.commits)

	f.syncGit.pushError = nil
	release := holdMutationLock(t, f.paths)
	_, _, err = f.executeContended("task", "run", id)
	var busy *state.LockAcquisitionError
	require.ErrorAs(t, err, &busy)
	assert.Equal(t, originalRemote, f.remoteHead(), "retrying a push requires shared protection")
	release()

	lost := errors.New("lost clean push receipt")
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
		snapshot, err := workstate.Decode(data)
		if err != nil {
			return err
		}
		if snapshot.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase).BranchSyncs[0].Push != nil {
			return lost
		}
		return nil
	}))
	_, retryPushStderr, err := f.runError("", "task", "run", id)
	require.ErrorIs(t, err, lost)
	assert.Contains(t, retryPushStderr, strings.Join([]string{
		"  ! Pushed " + f.checkout.branch + " (" + head[:7] + ") · remote confirmation not saved",
		"    Retry with: orpheus task run " + id,
	}, "\n")+"\n")
	assert.NotContains(t, retryPushStderr, "  ✓ Pushed "+f.checkout.branch)
	require.Equal(t, head, f.remoteHead())
	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

	release = holdMutationLock(t, f.paths)
	_, recoveryConfirmStderr, err := f.executeContended("task", "run", id)
	require.ErrorAs(t, err, &busy, "starting the next branch sync needs shared protection")
	assert.Contains(t, recoveryConfirmStderr, "  ✓ Confirmed PR branch "+f.checkout.branch+" at "+head[:7]+"\n")
	assert.NotContains(t, recoveryConfirmStderr, "  ✓ Pushed "+f.checkout.branch, "confirmation during recovery must not claim a fresh push")
	confirmed, _ := f.loadFinalTask(id)
	syncs := confirmed.Work.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase).BranchSyncs
	require.Len(t, syncs, 1)
	require.NotNil(t, syncs[0].Push, "remote confirmation alone must settle a clean merge")
	assert.Equal(t, head, syncs[0].LocalCommit.Head)
	release()

	stdout, stderr = f.run("", "task", "run", f.taskID)
	assert.Contains(t, stderr, "  PR still open\n")
	assert.Contains(t, stderr, "  ✓ Branch up to date\n")
	assert.NotContains(t, stderr, "  ✓ Pushed "+f.checkout.branch)
	assert.Contains(t, stdout, "already includes "+destination)
	assert.Equal(t, head, f.remoteHead())
	branch, worktree := f.expectedTarget(f.taskID)
	out, _ := f.run("", "task", "show", f.taskID, "--json", "--history")
	var detail struct {
		History []struct {
			Kind, Branch, Commit string
			BranchSync           *struct {
				SyncIndex   int    `json:"sync_index"`
				LocalHead   string `json:"local_head"`
				RemoteHead  string `json:"remote_head"`
				MergeSource string `json:"merge_source"`
			} `json:"branch_sync"`
		}
	}
	require.NoError(t, json.Unmarshal([]byte(out), &detail))
	var started, pushed bool
	for _, event := range detail.History {
		if event.BranchSync == nil {
			continue
		}
		if event.Kind == "branch_sync_started" && event.BranchSync.SyncIndex == 0 {
			started = true
			assert.Equal(t, originalLocal, event.BranchSync.LocalHead)
			assert.Equal(t, originalRemote, event.BranchSync.RemoteHead)
			assert.Equal(t, pr.repo.originHeads[destination], event.BranchSync.MergeSource)
		}
		if event.Kind == "branch_sync_pushed" && event.Commit == head {
			pushed = true
			assert.Equal(t, branch, event.Branch)
		}
	}
	assert.True(t, started, "history includes the original sync checkpoint")
	assert.True(t, pushed, "history includes the observed push and its commit")

	currentOut, currentErr := f.run("", "task", "run", f.taskID)
	assert.Contains(t, currentErr, "EXTERNAL REVIEW")
	assert.Contains(t, currentOut, "already includes "+destination)
	assert.Equal(t, 1, f.syncGit.commits)
	assert.Len(t, f.agent.launches, 1)
	for _, call := range f.syncGit.calls {
		assert.Equal(t, taskWorkflowRepoRoot, call.RepoPath)
		assert.Equal(t, destination, call.DefaultBranch)
		assert.Equal(t, branch, call.Branch)
		assert.Equal(t, worktree, call.Worktree)
		assert.Equal(t, branchsync.TaskBranchUpdateAlways, call.UpdatePolicy)
	}
}

func TestIntegrationWorkflowTaskSyncRetriesCleanMergePushAndPersistsReceipt(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	f.syncGit.behind = true
	f.syncGit.pushError = errors.New("origin unavailable")
	originalRemote := f.remoteHead()

	_, _, err := f.runError("", "task", "run", f.taskID)
	require.ErrorIs(t, err, f.syncGit.pushError)
	head := f.checkout.head
	require.NotEqual(t, originalRemote, head)
	require.Equal(t, originalRemote, f.remoteHead())
	assert.Equal(t, 1, f.syncGit.commits)

	f.syncGit.pushError = nil
	_, retryStderr := f.run("", "task", "run", f.taskID)

	assert.Contains(t, retryStderr, strings.Join([]string{
		"◆ EXTERNAL REVIEW · resumed",
		"  PR: " + fixturePRURL,
		"  Branch: " + f.checkout.branch + " → main",
		"",
		"  ✓ Pushed " + f.checkout.branch + " (" + head[:7] + ")",
		"  PR still open",
	}, "\n")+"\n")
	assert.Contains(t, retryStderr, "  ✓ Branch up to date\n")
	assert.NotContains(t, retryStderr, "Confirmed PR branch", "a fresh verified push during recovery must not report remote confirmation")
	assert.NotContains(t, retryStderr, "Merged ", "push retry must not replay the earlier local merge")
	assert.Equal(t, head, f.remoteHead())
	assert.Equal(t, 1, f.syncGit.commits, "push retry must not create another merge commit")
	settled, _ := f.loadFinalTask(f.taskID)
	assert.Nil(t, settled.ActiveSyncConflict)
	syncs := settled.Work.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase).BranchSyncs
	require.GreaterOrEqual(t, len(syncs), 1)
	require.NotNil(t, syncs[0].LocalCommit)
	assert.Equal(t, head, syncs[0].LocalCommit.Head)
	require.NotNil(t, syncs[0].Push)
}

func TestIntegrationWorkflowTaskSyncCleanMergeLocalSaveFailureAdvisesCheckoutInspection(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	f.syncGit.behind = true
	before := f.checkout.head
	remoteBefore := f.remoteHead()
	saveErr := errors.New("clean merge local receipt write failed")
	f.rejectWorkWrite(f.taskID, saveErr, func(w *work.Workflow) bool {
		external, ok := w.LastPhase().(*work.ExternalReviewPhase)
		if !ok || len(external.BranchSyncs) == 0 {
			return false
		}
		last := external.BranchSyncs[len(external.BranchSyncs)-1]
		return last.LocalCommit != nil && last.Push == nil
	})

	_, firstStderr, err := f.runError("", "task", "run", f.taskID)
	require.ErrorIs(t, err, saveErr)
	mergedHead := f.checkout.head
	assert.NotEqual(t, before, mergedHead, "clean merge must have committed locally before receipt save failed")
	assert.Equal(t, remoteBefore, f.remoteHead(), "failed local receipt save must not push to origin")
	assert.Contains(t, firstStderr, strings.Join([]string{
		"  ! Merged main into local " + f.checkout.branch + " (" + mergedHead[:7] + ") · local result not saved",
		"    Next: inspect checkout, then retry with orpheus task run " + f.taskID,
	}, "\n")+"\n")
	assert.NotContains(t, firstStderr, "  ✓ Merged main into local ")
	pending, pendingItem := f.loadFinalTask(f.taskID)
	require.NotNil(t, pending.ActiveSyncConflict)
	syncs := pending.Work.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase).BranchSyncs
	require.Len(t, syncs, 1)
	assert.Nil(t, syncs[0].LocalCommit)
	assert.Nil(t, syncs[0].Push)
	assert.Nil(t, syncs[0].Rollback)

	require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
	_, retryStderr, retryErr := f.runError("", "task", "run", f.taskID)
	require.ErrorContains(t, retryErr, "local recovery state is incompatible")
	assert.Contains(t, retryStderr, strings.Join([]string{
		"  ! Branch sync still unresolved: local recovery state is incompatible",
		"    Next: inspect checkout, then retry with orpheus task run " + f.taskID,
	}, "\n")+"\n")
	assert.Equal(t, mergedHead, f.checkout.head)
	assert.Equal(t, remoteBefore, f.remoteHead())
	after, afterItem := f.loadFinalTask(f.taskID)
	assert.Equal(t, pending, after)
	assert.Equal(t, pendingItem, afterItem)
}

func TestIntegrationWorkflowTaskSyncLeavesConflictFreeBranchUnchanged(t *testing.T) {
	f := newDeliveredSyncFixture(t)
	f.syncGit.behind = true
	// A conflict-free batch must retain an incoming task fast-forward
	// without merging the default branch or pushing anything.
	head := memoryObjectID("incoming task commit")
	files := f.checkout.filesAt(f.checkout.head)
	files["remote.txt"] = "remote update"
	f.checkout.commits[head] = memoryCommit{parent: f.checkout.head, files: files}
	f.pr.repo.originHeads[f.checkout.branch] = head

	stdout, stderr := f.run("", "task", "sync")

	assert.Contains(t, stderr, strings.Join([]string{
		"◆ EXTERNAL REVIEW · resumed",
		"  PR: " + fixturePRURL,
		"  Branch: " + f.checkout.branch + " → main",
		"",
		"  PR still open",
	}, "\n")+"\n")
	assert.Contains(t, stderr, "  ✓ No merge conflicts with main; batch sync left "+f.checkout.branch+" unchanged\n")
	assert.NotContains(t, stderr, "Branch up to date", "conflict-free batch check must not imply the branch is current")
	assert.NotContains(t, stderr, "Pushed "+f.checkout.branch)
	assert.Contains(t, stdout, "conflict-only batch sync left it unchanged")
	assert.Equal(t, "remote update", f.checkout.files["remote.txt"])
	assert.Equal(t, head, f.checkout.head)
	assert.Equal(t, head, f.remoteHead())
	assert.Zero(t, f.syncGit.commits)
	require.Len(t, f.syncGit.calls, 1)
	assert.Equal(t, branchsync.TaskBranchUpdateConflictsOnly, f.syncGit.calls[0].UpdatePolicy)
	_, runStderr := f.run("", "task", "run", f.taskID)
	assert.NotEqual(t, head, f.checkout.head)
	assert.Equal(t, f.checkout.head, f.remoteHead())
	assert.Contains(t, runStderr, "  ✓ Merged main into local "+f.checkout.branch+" ("+f.checkout.head[:7]+")\n")
	assert.Contains(t, runStderr, "  ✓ Pushed "+f.checkout.branch+" ("+f.checkout.head[:7]+")\n")
	assert.Equal(t, 1, f.syncGit.commits)
}

func TestIntegrationWorkflowTaskSyncConflictFailureRollsBackAndRetries(t *testing.T) {
	for _, failure := range []string{"resolver", "cancellation", "start failure", "unresolved files", "push"} {
		t.Run(failure, func(t *testing.T) {
			f := newDeliveredSyncFixture(t)
			cause := errors.New("repair unavailable")
			if failure == "resolver" || failure == "cancellation" || failure == "start failure" {
				if failure == "cancellation" {
					cause = context.Canceled
				}
				f.resolvingAgent(cause)
				if failure == "start failure" {
					f.agent.outcomes[len(f.agent.outcomes)-1].err = nil
					f.agent.outcomes[len(f.agent.outcomes)-1].startFailure = &agentexec.StartError{Err: cause}
				}
			} else if failure == "unresolved files" {
				f.resolvingAgent(nil)
				f.agent.outcomes[len(f.agent.outcomes)-1].mutateCandidate = func() {}
			} else {
				f.resolvingAgent(nil)
				f.syncGit.pushError = cause
			}
			captured := false
			f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				captured = true
				assert.Equal(t, "sync-conflict-"+f.taskID, opts.SessionName)
				return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "failed execution has no usage record"}}
			}
			head := f.checkout.head

			stdout, stderr, err := f.runError("", "task", "run", f.taskID)

			if failure == "unresolved files" {
				require.ErrorContains(t, err, "unresolved merge conflicts remain: conflict.txt")
			} else {
				require.ErrorIs(t, err, cause)
			}
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "  ! Merge conflicts in conflict.txt\n")
			assert.Contains(t, stderr, strings.Join([]string{
				"  ✓ Restored branch checkpoint " + head[:7],
				"    Retry with: orpheus task run " + f.taskID,
			}, "\n")+"\n")
			if failure == "push" {
				assert.Contains(t, stderr, "  ✓ Resolved conflicts locally at ", "local resolution success must remain visible when push fails")
				assert.Contains(t, stderr, "  ✗ Could not push "+f.checkout.branch+"\n")
				assert.Less(t, strings.Index(stderr, "  ✓ Resolved conflicts locally at "), strings.Index(stderr, "  ✓ Restored branch checkpoint "+head[:7]))
			} else {
				assert.NotContains(t, stderr, "Resolved conflicts locally", "resolver exit alone must not claim a local commit")
				if failure == "unresolved files" {
					assert.Contains(t, stderr, "  ✗ Unresolved merge conflicts remain in conflict.txt\n")
				}
			}
			assert.Equal(t, head, f.checkout.head)
			assert.Equal(t, head, f.remoteHead())
			assert.False(t, f.syncGit.mergeActive)
			assert.Equal(t, 1, f.syncGit.rollbacks)
			state, item := f.loadFinalTask(f.taskID)
			assert.Nil(t, state.ActiveSyncConflict)
			assert.Equal(t, taskmodel.StatusInProgress, item.Status)
			events := resolverEvents(state.Events)
			require.Len(t, events, 2)
			assert.Equal(t, taskstate.EventSyncConflictStarted, events[0].Type)
			finished := events[1]
			require.NotNil(t, finished.Execution)
			native := state.Work.Workflows[0].Phases[4].(*work.ExternalReviewPhase).BranchSyncs[0]
			require.NotNil(t, native.Rollback)
			if failure == "unresolved files" {
				assert.Contains(t, native.Rollback.Reason, "unresolved merge conflicts remain: conflict.txt")
			} else {
				assert.Contains(t, native.Rollback.Reason, cause.Error())
			}
			assert.Equal(t, failure != "start failure", captured)
			if failure == "unresolved files" || failure == "push" {
				assert.Equal(t, taskstate.RunStatusSucceeded, finished.Execution.Status, "a successful native resolver exit does not establish successful merge/push")
				exit := native.ConflictResolution.Execution.Process.(*work.ExitedProcess)
				assert.Equal(t, 0, *exit.Code)
			} else {
				assert.Equal(t, taskstate.RunStatusFailed, finished.Execution.Status)
			}
			assert.Nil(t, finished.Execution.Usage)
			assert.Equal(t, taskstate.UsageCaptureUnknown, finished.Execution.UsageCapture.Status)
			if failure == "start failure" {
				assert.IsType(t, &work.StartFailedProcess{}, native.ConflictResolution.Execution.Process)
				assert.Equal(t, "agent process failed before usage capture", finished.Execution.UsageCapture.Reason)
			} else {
				assert.Equal(t, "failed execution has no usage record", finished.Execution.UsageCapture.Reason)
			}

			f.syncGit.pushError = nil
			f.resolvingAgent(nil)

			stdout, stderr = f.run("", "task", "run", f.taskID)

			assert.Contains(t, stderr, "EXTERNAL REVIEW")
			assert.Contains(t, stdout, "resolved merge conflicts with the configured agent")
			assert.NotEqual(t, head, f.checkout.head)
			assert.Equal(t, f.checkout.head, f.remoteHead())
			state, _ = f.loadFinalTask(f.taskID)
			assert.Nil(t, state.ActiveSyncConflict)
			events = resolverEvents(state.Events)
			assert.Equal(t, taskstate.EventSyncConflictFinished, events[len(events)-1].Type)
			f.run("", "task", "run", f.taskID)
			assert.Len(t, f.agent.launches, 3)
		})
	}
}

func TestIntegrationWorkflowTaskSyncRecoversAmbiguousPushWithoutRepeatingRepair(t *testing.T) {
	for _, tc := range []struct {
		name   string
		moved  bool
		closed bool
	}{
		{name: "published head confirmed"},
		{name: "remote moved requires manual recovery", moved: true},
		{name: "closed task settles unsettled branch sync without polling", closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeliveredSyncFixture(t)
			f.resolvingAgent(nil)
			f.syncGit.remoteError = errors.New("remote inspection unavailable")

			_, firstStderr, err := f.runError("", "task", "run", f.taskID)

			require.ErrorContains(t, err, "remote inspection unavailable")
			assert.Contains(t, firstStderr, "  ✓ Resolved conflicts locally at "+f.checkout.head[:7]+"\n")
			assert.Contains(t, firstStderr, strings.Join([]string{
				"  ! Local " + f.checkout.branch + " at " + f.checkout.head[:7] + " · remote push not confirmed",
				"    Retry with: orpheus task run " + f.taskID,
			}, "\n")+"\n")
			assert.NotContains(t, firstStderr, "  ✓ Pushed "+f.checkout.branch)
			state, item := f.loadFinalTask(f.taskID)
			require.NotNil(t, state.ActiveSyncConflict)
			assert.Equal(t, taskstate.SyncConflictPhaseLocalCompleted, state.ActiveSyncConflict.Phase)
			assert.Equal(t, f.checkout.head, state.ActiveSyncConflict.LocalHead)
			assert.Equal(t, f.checkout.head, f.remoteHead())
			require.NotNil(t, state.ActiveSyncConflict.Execution)
			assert.Equal(t, taskstate.RunStatusSucceeded, state.ActiveSyncConflict.Execution.Status, "native exit is retained while remote inspection is unavailable")
			beforeRetry := state

			f.syncGit.remoteError = nil
			readsBefore := f.pr.statusReads
			if tc.moved {
				f.pr.repo.originHeads[f.checkout.branch] = "someone-elses-commit"
			}
			if tc.closed {
				item.Status = taskmodel.StatusClosed
				f.backend.tasks[f.taskID] = item
				f.pr.statusError = errors.New("provider must not be polled for closed task")
				holdMutationLock(t, f.paths)
			}

			stdout, stderr, err := f.runError("", "task", "run", f.taskID)

			assert.Contains(t, stderr, "◆ EXTERNAL REVIEW · resumed")
			state, _ = f.loadFinalTask(f.taskID)
			switch {
			case tc.moved:
				require.ErrorContains(t, err, "remote task branch changed from the recorded checkpoint")
				assert.Contains(t, stderr, strings.Join([]string{
					"  ! Branch sync still unresolved: remote task branch changed from the recorded checkpoint",
					"    Next: inspect checkout, then retry with orpheus task run " + f.taskID,
				}, "\n")+"\n")
				assert.Empty(t, stdout)
				require.NotNil(t, state.ActiveSyncConflict)
				assert.Equal(t, taskstate.SyncConflictPhaseLocalCompleted, state.ActiveSyncConflict.Phase)
				assert.Equal(t, "someone-elses-commit", f.remoteHead())
				assert.Equal(t, beforeRetry, state, "remote uncertainty cannot rewrite a native exit or add an unresolved-status journal")
				_, _, err = f.runError("", "task", "run", f.taskID)
				require.ErrorContains(t, err, "unresolved sync conflict recovery")
			case tc.closed:
				require.NoError(t, err)
				assert.Contains(t, stderr, strings.Join([]string{
					"◆ EXTERNAL REVIEW · resumed",
					"  PR: " + fixturePRURL,
					"  Branch: " + f.checkout.branch + " → main",
					"",
					"  ✓ Confirmed PR branch " + f.checkout.branch + " at " + f.checkout.head[:7],
				}, "\n")+"\n")
				assert.NotContains(t, stderr, "PR still open")
				assert.NotContains(t, stderr, "PR merged")
				assert.NotContains(t, stderr, "PR closed")
				assert.NotContains(t, stderr, "  ✓ Pushed "+f.checkout.branch)
				assert.Contains(t, stdout, "Reconciled "+f.taskID)
				assert.Equal(t, readsBefore, f.pr.statusReads, "closed task recovery must not poll the PR provider")
				assert.Nil(t, state.ActiveSyncConflict)
				first := state.Work.Workflows[0].Phases[4].(*work.ExternalReviewPhase).BranchSyncs[0]
				require.NotNil(t, first.Push)
				assert.Equal(t, f.checkout.head, first.LocalCommit.Head)
				_, _, retryErr := f.runError("", "task", "run", f.taskID)
				require.ErrorContains(t, retryErr, "task is closed")
			default:
				require.NoError(t, err)
				assert.Contains(t, stderr, strings.Join([]string{
					"◆ EXTERNAL REVIEW · resumed",
					"  PR: " + fixturePRURL,
					"  Branch: " + f.checkout.branch + " → main",
					"",
					"  ✓ Confirmed PR branch " + f.checkout.branch + " at " + f.checkout.head[:7],
					"  PR still open",
				}, "\n")+"\n")
				assert.Contains(t, stderr, "  ✓ Branch up to date\n")
				assert.NotContains(t, stderr, "  ✓ Pushed "+f.checkout.branch)
				assert.Contains(t, stdout, "is still open for review")
				assert.Nil(t, state.ActiveSyncConflict)
				events := resolverEvents(state.Events)
				require.Len(t, events, 2)
				assert.Equal(t, taskstate.EventSyncConflictFinished, events[1].Type)
				first := state.Work.Workflows[0].Phases[4].(*work.ExternalReviewPhase).BranchSyncs[0]
				require.NotNil(t, first.Push)
				assert.Equal(t, f.checkout.head, first.LocalCommit.Head)
			}
			assert.Len(t, f.agent.launches, 2)
			assert.Equal(t, 1, f.syncGit.commits)
			assert.Zero(t, f.syncGit.rollbacks)
		})
	}
}

func TestIntegrationWorkflowTaskSyncResumesFailedFinalization(t *testing.T) {
	for _, flow := range []publication.IntegrationFlow{publication.IntegrationFlowPullRequest, publication.IntegrationFlowDirectMerge} {
		for _, failure := range []string{"open finalization", "close rejected", "ambiguous close", "closure recording", "closure inspection", "closure intent", "stop after intent", "terminal observation"} {
			if flow == publication.IntegrationFlowDirectMerge && failure == "terminal observation" {
				continue
			}
			t.Run(string(flow)+"/"+failure, func(t *testing.T) {
				f := newCommandWorkflow(t).withTaskRunner()
				var id string
				var checkout *memoryWorktree
				var pr *memoryHostedPR
				var repo *memoryWorktreeRepo
				var direct *memoryDirectGit
				if flow == publication.IntegrationFlowPullRequest {
					id, checkout, pr = f.withDeliveredPR()
					pr.state = pullrequest.StateMerged
					repo = pr.repo
					f.withWorktreeCleanup(repo)
				} else {
					id, checkout, direct = f.withCapturedDirectInput()
					repo = direct.memoryWorktreeRepo
				}
				closes, pushes := 0, 0
				if direct != nil {
					direct.beforePush = func(string, string, string) {
						f.assertMutationLockHeld()
						pushes++
					}
				}
				backend := &publicationSourceFault{memoryTaskBackend: f.backend}
				injected := errors.New("injected finalization failure")
				failFinalizationBackend := false
				f.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
					if failFinalizationBackend {
						failFinalizationBackend = false
						return nil, injected
					}
					return backend, nil
				}
				backend.beforeClose = func() {
					f.assertMutationLockHeld()
					prev, err := backend.memoryTaskBackend.Get(t.Context(), id)
					require.NoError(t, err)
					assert.NotEqual(t, taskmodel.StatusClosed, prev.Status, "closure must reconcile prior source success")
					closes++
					view := inspectTaskRunWorkflow(t, f, id)
					require.NotNil(t, view.ClosureIntentAt, "closure intent must be durable before closing the source")
					assert.Nil(t, view.Closure)
					require.NotNil(t, view.Publication)
					if pr != nil {
						require.NotNil(t, view.Publication.PROutcome)
						assert.Equal(t, "merged", view.Publication.PROutcome.State)
					} else {
						assert.Equal(t, checkout.head, repo.originHeads["main"])
					}
				}
				switch failure {
				case "open finalization":
					require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
						proposed, err := workstate.Decode(data)
						if err != nil {
							return err
						}
						last := proposed.Workflows[0].LastPhase()
						if pub, ok := last.(*work.PublicationPhase); ok && pub.Delivery != nil {
							failFinalizationBackend = true
						}
						if ext, ok := last.(*work.ExternalReviewPhase); ok && ext.Outcome != nil && ext.Outcome.State == work.PRMerged {
							failFinalizationBackend = true
						}
						return nil
					}))
				case "close rejected":
					backend.closeError = injected
				case "ambiguous close":
					backend.afterCloseError = injected
				case "closure inspection":
					backend.closedReadError = injected
				case "closure recording", "closure intent", "terminal observation":
					require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(_ string, data []byte) error {
						proposed, err := workstate.Decode(data)
						if err != nil {
							return err
						}
						last := proposed.Workflows[0].LastPhase()
						final, isFinal := last.(*work.FinalizationPhase)
						external, isExternal := last.(*work.ExternalReviewPhase)
						match := (failure == "closure recording" && isFinal && final.Closure != nil) ||
							(failure == "closure intent" && isFinal && final.ClosureIntentAt != nil) ||
							(failure == "terminal observation" && isExternal && external.Outcome != nil)
						if match {
							return injected
						}
						return nil
					}))
				}

				before, _ := f.loadFinalTask(id)
				var firstStderr string
				var err error
				if failure == "stop after intent" {
					args := []string{"task", "run", id}
					input := ""
					if direct != nil {
						input = "a\n"
					}
					var stopped bytes.Buffer
					err = f.runWithWriters(input, io.Discard, &stopAtFinalization{err: injected, out: &stopped}, args...)
					firstStderr = stopped.String()
				} else if direct == nil {
					_, firstStderr, err = f.runError("", "task", "run", id)
				} else {
					var output string
					output, firstStderr, err = f.runError("a\n", "task", "run", id)
					assert.Contains(t, output, "Published "+id)
					assert.NotContains(t, output, "task was closed", "closure was not yet recorded")
					assert.ErrorContains(t, err, "task run "+id)
				}

				require.ErrorIs(t, err, injected)
				if direct != nil && failure == "open finalization" {
					assert.Contains(t, firstStderr, "◆ PUBLICATION")
					assert.NotContains(t, firstStderr, "◆ FINALIZATION", "dependency construction failure must not announce unentered phase")
				}
				if direct != nil && failure == "close rejected" {
					assert.Contains(t, firstStderr, "◆ FINALIZATION\n")
					assert.NotContains(t, firstStderr, "◆ FINALIZATION · resumed", "first Finalization entry after direct delivery is not a resumption")
				}
				if pr != nil && failure == "terminal observation" {
					assert.Contains(t, firstStderr, strings.Join([]string{
						"  ! PR merged · observation not saved",
						"    Retry with: orpheus task run " + id,
					}, "\n")+"\n")
					assert.NotContains(t, firstStderr, "  ✓ PR merged\n")
				}
				if pr != nil && failure == "open finalization" {
					assert.Contains(t, firstStderr, "  ✓ PR merged\n")
				}
				assert.NotContains(t, firstStderr, "  ✓ Closed task\n", "unrecorded or unverified closure must not report recorded closure")
				assert.NotContains(t, firstStderr, "  ✓ Confirmed task closed\n", "unrecorded or unverified closure must not report recorded closure")
				assert.NotContains(t, firstStderr, "Removed worktree")
				if failure == "closure recording" {
					assert.Contains(t, firstStderr, strings.Join([]string{
						"  ! Closed task · closure not saved",
						"    Retry with: orpheus task run " + id,
					}, "\n")+"\n")
				} else {
					assert.NotContains(t, firstStderr, "Closed task")
				}
				if failure != "terminal observation" {
					assert.ErrorContains(t, err, "resume finalization")
				}
				assert.Contains(t, repo.worktrees, checkout.dir, "cleanup must wait for durable source closure")
				if failure == "open finalization" || failure == "closure intent" || failure == "stop after intent" {
					assert.Zero(t, closes, "closure must not run before Finalization and its intent are durable")
				}
				pending, loadErr := f.taskStore.Load("alpha", id)
				require.NoError(t, loadErr)
				assert.Equal(t, before.Runs, pending.Runs)
				if direct == nil {
					assert.Equal(t, before.Reviews, pending.Reviews)
				} else {
					assert.Len(t, pending.Reviews, 1)
				}
				facts := taskstate.FinalizationFacts(pending)
				assert.Nil(t, facts.ClosedAt)
				if direct != nil {
					require.NotNil(t, facts.PushedAt, "delivery must already be durable")
					assert.Equal(t, facts.MergeCommit, repo.originHeads["main"])
				}
				if pr != nil && failure != "terminal observation" {
					// A terminal outcome, not another provider call, owns closure continuation.
					pr.statusError = errors.New("provider no longer reachable")
				}
				backend.closedReadError = nil
				inspection := inspectTaskRunWorkflow(t, f, id)
				if failure != "terminal observation" && failure != "open finalization" && failure != "closure intent" {
					assert.NotNil(t, inspection.ClosureIntentAt)
				} else {
					assert.Nil(t, inspection.ClosureIntentAt)
				}
				expectedSource := taskmodel.StatusInProgress
				if failure == "ambiguous close" || failure == "closure recording" || failure == "closure inspection" {
					expectedSource = taskmodel.StatusClosed
				}
				// Source lifecycle remains independent of the local closure receipt.
				_, sourceItem := f.loadFinalTask(id)
				assert.Equal(t, expectedSource, sourceItem.Status)
				assert.Nil(t, inspection.Closure)
				if flow == publication.IntegrationFlowPullRequest && failure != "terminal observation" {
					require.NotNil(t, inspection.Publication.PROutcome)
					assert.Equal(t, "merged", inspection.Publication.PROutcome.State)
				}
				if direct != nil && failure == "close rejected" {
					statusOutput, _ := f.run("", "status", "--no-truncate")
					assert.Contains(t, statusOutput, "delivery verified; run task run for closure")
					assert.Equal(t, "retry_finalization", inspection.Next.Action)
				}
				backend.closeError, backend.afterCloseError, backend.closedReadError = nil, nil, nil
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))

				if failure == "ambiguous close" {
					release := holdMutationLock(t, f.paths)
					_, contendedStderr, err := f.executeContended("task", "run", id)
					var busy *state.LockAcquisitionError
					require.ErrorAs(t, err, &busy)
					if pr != nil {
						assert.Contains(t, contendedStderr, strings.Join([]string{
							"◆ FINALIZATION · resumed",
							"  Merged PR: " + fixturePRURL,
						}, "\n")+"\n")
					} else {
						assert.Contains(t, contendedStderr, strings.Join([]string{
							"◆ FINALIZATION · resumed",
							"  Delivered: origin/main (" + facts.MergeCommit[:7] + ")",
						}, "\n")+"\n")
					}
					assert.Contains(t, contendedStderr, "  ✓ Confirmed task closed\n")
					assert.NotContains(t, contendedStderr, "  ✓ Closed task\n", "reconciling an earlier ambiguous close must not claim a new close")
					assert.NotContains(t, contendedStderr, "Removed worktree")
					assert.NotContains(t, contendedStderr, "Retained worktree")
					confirmed, _ := f.loadFinalTask(id)
					require.NotNil(t, taskstate.FinalizationFacts(confirmed).ClosedAt, "recover source closure before waiting for cleanup")
					assert.Contains(t, repo.worktrees, checkout.dir)
					assert.Equal(t, 1, closes)
					release()
				}

				_, retryStderr := f.run("", "task", "sync")
				if pr != nil {
					switch failure {
					case "terminal observation":
						assert.Contains(t, retryStderr, "  ✓ PR merged\n")
						assert.Less(t, strings.Index(retryStderr, "  ✓ PR merged\n"), strings.Index(retryStderr, "◆ FINALIZATION\n"))
					case "open finalization":
						assert.Contains(t, retryStderr, strings.Join([]string{
							"◆ EXTERNAL REVIEW · resumed",
							"  PR: " + fixturePRURL,
							"  Branch: " + checkout.branch + " → main",
							"  Status: PR merged",
						}, "\n")+"\n")
						assert.NotContains(t, retryStderr, "  ✓ PR merged\n", "saved terminal outcome is context, not a new observation")
						assert.Less(t, strings.Index(retryStderr, "  Status: PR merged\n"), strings.Index(retryStderr, "◆ FINALIZATION\n"))
					}
				}
				if direct != nil {
					switch failure {
					case "open finalization":
						assert.Equal(t, []string{"◆ FINALIZATION"}, extractPhaseHeadings(retryStderr), "first Finalization entry after open failure is not a resumption")
					case "close rejected":
						assert.Equal(t, []string{"◆ FINALIZATION · resumed"}, extractPhaseHeadings(retryStderr))
					}
				}
				finalIdx := strings.Index(retryStderr, "◆ FINALIZATION")
				require.NotEqual(t, -1, finalIdx)
				finalSection := retryStderr[finalIdx:]
				switch failure {
				case "ambiguous close":
					assert.Contains(t, finalSection, strings.Join([]string{
						"◆ FINALIZATION · resumed",
						"  Task already closed",
					}, "\n")+"\n")
					assert.NotContains(t, finalSection, "Merged PR:")
					assert.NotContains(t, finalSection, "Delivered:")
					assert.NotContains(t, finalSection, "Closed task")
					assert.NotContains(t, finalSection, "Confirmed task closed")
					assert.Contains(t, finalSection, "  ✓ Removed worktree "+checkout.dir+"\n")
				case "closure recording", "closure inspection":
					if pr != nil {
						assert.Contains(t, finalSection, strings.Join([]string{
							"◆ FINALIZATION · resumed",
							"  Merged PR: " + fixturePRURL,
						}, "\n")+"\n")
					} else {
						assert.Contains(t, finalSection, strings.Join([]string{
							"◆ FINALIZATION · resumed",
							"  Delivered: origin/main (" + facts.MergeCommit[:7] + ")",
						}, "\n")+"\n")
					}
					assert.Contains(t, finalSection, strings.Join([]string{
						"  ✓ Confirmed task closed",
						"  ✓ Removed worktree " + checkout.dir,
					}, "\n")+"\n")
					assert.NotContains(t, finalSection, "  ✓ Closed task\n")
				case "close rejected", "stop after intent":
					if pr != nil {
						assert.Contains(t, finalSection, strings.Join([]string{
							"◆ FINALIZATION · resumed",
							"  Merged PR: " + fixturePRURL,
						}, "\n")+"\n")
					} else {
						assert.Contains(t, finalSection, strings.Join([]string{
							"◆ FINALIZATION · resumed",
							"  Delivered: origin/main (" + facts.MergeCommit[:7] + ")",
						}, "\n")+"\n")
					}
					assert.Contains(t, finalSection, strings.Join([]string{
						"  ✓ Closed task",
						"  ✓ Removed worktree " + checkout.dir,
					}, "\n")+"\n")
					assert.NotContains(t, finalSection, "Confirmed task closed")
				case "open finalization", "closure intent":
					if pr != nil {
						assert.NotContains(t, finalSection, "Merged PR:", "live handoff from External Review must not repeat PR details")
					} else {
						assert.Contains(t, finalSection, strings.Join([]string{
							"◆ FINALIZATION",
							"  Delivered: origin/main (" + facts.MergeCommit[:7] + ")",
						}, "\n")+"\n")
					}
					assert.Contains(t, finalSection, strings.Join([]string{
						"  ✓ Closed task",
						"  ✓ Removed worktree " + checkout.dir,
					}, "\n")+"\n")
					assert.NotContains(t, finalSection, "Confirmed task closed")
				case "terminal observation":
					assert.NotContains(t, finalSection, "Merged PR:", "live handoff from External Review must not repeat PR details")
					assert.Contains(t, finalSection, strings.Join([]string{
						"  ✓ Closed task",
						"  ✓ Removed worktree " + checkout.dir,
					}, "\n")+"\n")
					assert.NotContains(t, finalSection, "Confirmed task closed")
				}

				if inspection.ClosureIntentAt != nil {
					assert.Equal(t, inspection.ClosureIntentAt, inspectTaskRunWorkflow(t, f, id).ClosureIntentAt, "retry reuses the saved intent")
				}
				settled, item := f.loadFinalTask(id)
				assert.Equal(t, taskmodel.StatusClosed, item.Status)
				assert.NotNil(t, taskstate.FinalizationFacts(settled).ClosedAt)
				assert.Equal(t, taskstate.EventWorktreeRemoved, settled.Events[len(settled.Events)-1].Type)
				settledFacts := taskstate.FinalizationFacts(settled)
				assert.Equal(t, facts.Commit, settledFacts.Commit)
				assert.Equal(t, facts.PushedAt, settledFacts.PushedAt, "sync must not replace the delivery receipt")
				assert.NotContains(t, repo.worktrees, checkout.dir)
				wantCloses := 1
				if failure == "close rejected" {
					wantCloses = 2
				}
				assert.Equal(t, wantCloses, closes)
				reads := 0
				if pr != nil {
					reads = pr.statusReads
				}
				emptyOut, _ := f.run("", "task", "sync")
				assert.Contains(t, emptyOut, "No published tasks awaiting sync across registered repositories.")
				_, _, closedErr := f.runError("", "task", "run", id)
				require.ErrorContains(t, closedErr, "task is closed")
				assert.Equal(t, wantCloses, closes)
				if pr != nil {
					assert.Equal(t, reads, pr.statusReads)
				} else {
					assert.Equal(t, 1, pushes, "sync must not push again after delivery")
				}
			})
		}
	}
}

type stopAtFinalization struct {
	err error
	out *bytes.Buffer
}

func (w *stopAtFinalization) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("== FINALIZATION")) {
		return 0, w.err
	}
	if w.out != nil {
		return w.out.Write(p)
	}
	return len(p), nil
}

func TestIntegrationWorkflowPublicationRetriesPRLookupWithoutRepublishing(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout, pr := f.withCapturedPRInput()
	pr.findError = errors.New("PR lookup unavailable")

	_, _, err := f.runError("a\n", "task", "run", taskID)

	require.ErrorIs(t, err, pr.findError)
	assert.Nil(t, pr.request)
	pending, item := f.loadFinalTask(taskID)
	assert.Empty(t, item.OrpheusMetadata().PRURL)
	phase := pending.Work.ActiveWorkflow().LastPhase().(*work.PublicationPhase)
	require.NotNil(t, phase.Operation.Public)
	public := phase.Operation.Public.Commit
	assert.Equal(t, public, pr.repo.originHeads[checkout.branch])
	pr.findError = nil
	f.run("", "task", "run", taskID)
	final, item := f.loadFinalTask(taskID)
	assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
	assert.Equal(t, public, pr.repo.originHeads[checkout.branch])
	assert.Equal(t, public, taskstate.FinalizationFacts(final).Commit)
	assert.Equal(t, pending.Runs, final.Runs)
	assert.Equal(t, pending.Reviews, final.Reviews)
}
