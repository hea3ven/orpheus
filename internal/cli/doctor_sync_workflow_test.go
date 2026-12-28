//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/externalreview"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowDoctorRecoversSyncConflictState(t *testing.T) {
	t.Run("completes pushed state", testDoctorCompletesPushedSyncConflict)
	t.Run("rolls back local conflict state", testDoctorRollsBackSyncConflict)
}

func testDoctorCompletesPushedSyncConflict(t *testing.T) {
	t.Helper()
	fixture := newDeliveredSyncFixture(t)
	id, branch := fixture.taskID, fixture.checkout.branch
	// The local result and remote push exist, but the supervisor stopped
	// before persisting the observed push receipt.
	previous := fixture.checkout.head
	fixture.checkout.write("default.txt", "merged default changes\n")
	completedHead := fixture.commitOperatorChanges(fixture.checkout, "Sync default branch")
	fixture.pr.repo.originHeads[branch] = completedHead
	fixture.options.Dependencies.DoctorEffects.SyncGit = fixture.syncGit
	store := taskstate.NewStore(fixture.paths)
	runner := phaseexec.Runner{Store: workstate.NewStore(fixture.paths), Paths: fixture.paths, RepositoryID: "alpha", TaskID: id}
	_, err := runner.Commit(context.Background(), externalreview.CheckpointChange(branchsync.TaskBranchConflictCheckpoint{LocalHead: previous, RemoteHead: previous, MergeSource: fixture.checkout.initial}))
	require.NoError(t, err)
	view, err := store.Load("alpha", id)
	require.NoError(t, err)
	_, err = runner.Commit(context.Background(), externalreview.LocalCommitChange(view.ActiveSyncConflict.Address, completedHead))
	require.NoError(t, err)

	result, stderr := fixture.mustExecute("doctor")
	assert.Empty(t, stderr)
	assertDoctorSyncOutcome(t, result, id, "pushed")
	loaded, err := store.Load("alpha", id)
	if err != nil {
		t.Fatalf("load dry-run state: %v", err)
	}
	if loaded.ActiveSyncConflict == nil || loaded.ActiveSyncConflict.LocalHead != completedHead || loaded.ActiveSyncConflict.ObservedRemoteHead != "" {
		t.Fatalf("dry-run operation = %#v, want unchanged local completion", loaded.ActiveSyncConflict)
	}

	holdMutationLock(t, fixture.paths)
	result, stderr = fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assertDoctorSyncOutcome(t, result, id, "pushed")
	loaded, err = store.Load("alpha", id)
	if err != nil {
		t.Fatalf("load fixed state: %v", err)
	}
	if loaded.ActiveSyncConflict != nil {
		t.Fatalf("active operation = %#v, want nil", loaded.ActiveSyncConflict)
	}
	raw, err := workstate.NewStore(fixture.paths).Load("alpha", id)
	require.NoError(t, err)
	syncs := raw.Workflows[0].LastPhase().(*workmodel.ExternalReviewPhase).BranchSyncs
	require.Len(t, syncs, 1)
	synced := syncs[0]
	require.NotNil(t, synced.Push)
	assert.Equal(t, completedHead, synced.LocalCommit.Head)
	assert.Nil(t, synced.ConflictResolution, "an ordinary synchronization cannot invent a resolver execution")
	for _, event := range loaded.Events {
		assert.NotEqual(t, taskstate.EventSyncConflictFinished, event.Type)
	}
}

func testDoctorRollsBackSyncConflict(t *testing.T) {
	t.Helper()
	fixture := newDeliveredSyncFixture(t)
	id := fixture.taskID
	taskHead := fixture.checkout.head
	// The checkpoint and native conflicted merge exist, with no durable
	// resolver start or local result. Doctor may roll back the native merge.
	fixture.syncGit.mergeActive = true
	fixture.syncGit.mergeSource = fixture.checkout.initial
	fixture.options.Dependencies.DoctorEffects.SyncGit = fixture.syncGit
	store := taskstate.NewStore(fixture.paths)
	runner := phaseexec.Runner{Store: workstate.NewStore(fixture.paths), Paths: fixture.paths, RepositoryID: "alpha", TaskID: id}
	_, err := runner.Commit(context.Background(), externalreview.CheckpointChange(branchsync.TaskBranchConflictCheckpoint{LocalHead: taskHead, RemoteHead: taskHead, MergeSource: fixture.checkout.initial}))
	require.NoError(t, err)

	before, err := store.Load("alpha", id)
	require.NoError(t, err)
	fixture.syncGit.remoteError = errors.New("remote inspection unavailable")
	for _, args := range [][]string{{"doctor"}, {"doctor", "--fix"}} {
		result, _ := fixture.mustExecute(args...)
		assertDoctorSyncOutcome(t, result, id, "unverifiable")
		assert.Contains(t, result, "remote inspection unavailable")
		after, err := store.Load("alpha", id)
		require.NoError(t, err)
		assert.Equal(t, before, after)
		assert.True(t, fixture.syncGit.mergeActive)
	}
	fixture.syncGit.remoteError = nil
	fixture.syncGit.mergeSource = "other-merge-source"
	for _, args := range [][]string{{"doctor"}, {"doctor", "--fix"}} {
		result, _ := fixture.mustExecute(args...)
		assertDoctorSyncOutcome(t, result, id, "locally_incompatible")
		assert.Contains(t, result, "merge source")
		assert.True(t, fixture.syncGit.mergeActive)
		assert.Zero(t, fixture.syncGit.rollbacks)
	}
	fixture.syncGit.mergeSource = fixture.checkout.initial

	result, stderr := fixture.mustExecute("doctor")
	assert.Empty(t, stderr)
	assertDoctorSyncOutcome(t, result, id, "rollbackable")
	assert.True(t, fixture.syncGit.mergeActive, "dry run leaves the conflict intact")

	loaded, err := store.Load("alpha", id)
	if err != nil {
		t.Fatalf("load dry-run state: %v", err)
	}
	if loaded.ActiveSyncConflict == nil {
		t.Fatal("dry run cleared active sync conflict")
	}

	result, stderr = fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assertDoctorSyncOutcome(t, result, id, "rolled_back")
	assert.Equal(t, taskHead, fixture.checkout.head)
	assert.False(t, fixture.syncGit.mergeActive)

	loaded, err = store.Load("alpha", id)
	if err != nil {
		t.Fatalf("load fixed state: %v", err)
	}
	if loaded.ActiveSyncConflict != nil {
		t.Fatalf("active operation = %#v, want nil", loaded.ActiveSyncConflict)
	}
	assertDoctorSyncEvent(t, loaded.Events, taskstate.EventBranchSyncRolledBack, taskHead)

	// A locally completed merge with mismatched HEAD or uncommitted changes must refuse rollback.
	fixture2 := newDeliveredSyncFixture(t)
	id2 := fixture2.taskID
	prev2 := fixture2.checkout.head
	fixture2.checkout.write("default.txt", "merged\n")
	localHead2 := fixture2.commitOperatorChanges(fixture2.checkout, "Local merge")
	fixture2.options.Dependencies.DoctorEffects.SyncGit = fixture2.syncGit
	runner2 := phaseexec.Runner{Store: workstate.NewStore(fixture2.paths), Paths: fixture2.paths, RepositoryID: "alpha", TaskID: id2}
	_, err = runner2.Commit(context.Background(), externalreview.CheckpointChange(branchsync.TaskBranchConflictCheckpoint{LocalHead: prev2, RemoteHead: prev2, MergeSource: fixture2.checkout.initial}))
	require.NoError(t, err)
	view2, err := taskstate.NewStore(fixture2.paths).Load("alpha", id2)
	require.NoError(t, err)
	_, err = runner2.Commit(context.Background(), externalreview.LocalCommitChange(view2.ActiveSyncConflict.Address, localHead2))
	require.NoError(t, err)
	before2, err := taskstate.NewStore(fixture2.paths).Load("alpha", id2)
	require.NoError(t, err)
	require.NotNil(t, before2.ActiveSyncConflict)

	fixture2.checkout.write("dirty.txt", "uncommitted\n")
	out2, _ := fixture2.mustExecute("doctor", "--fix")
	assert.Contains(t, out2, "locally_incompatible")
	assert.Contains(t, out2, "uncommitted changes")
	assert.Zero(t, fixture2.syncGit.rollbacks)
	assert.Equal(t, "uncommitted\n", fixture2.checkout.files["dirty.txt"])
	assert.Equal(t, localHead2, fixture2.checkout.head)
	afterDirty2, err := taskstate.NewStore(fixture2.paths).Load("alpha", id2)
	require.NoError(t, err)
	assert.Equal(t, before2.ActiveSyncConflict, afterDirty2.ActiveSyncConflict)

	fixture2.checkout.remove("dirty.txt")
	fixture2.checkout.head = "other-head"
	out2, _ = fixture2.mustExecute("doctor", "--fix")
	assertDoctorSyncOutcome(t, out2, id2, "locally_incompatible")
	assert.Contains(t, out2, "local completed head")
	assert.Zero(t, fixture2.syncGit.rollbacks)
	assert.Equal(t, "other-head", fixture2.checkout.head)
	assert.Equal(t, "merged\n", fixture2.checkout.files["default.txt"])
	afterMismatch2, err := taskstate.NewStore(fixture2.paths).Load("alpha", id2)
	require.NoError(t, err)
	assert.Equal(t, before2.ActiveSyncConflict, afterMismatch2.ActiveSyncConflict)
}

func assertDoctorSyncOutcome(t *testing.T, output, taskID, want string) {
	t.Helper()
	require.Contains(t, output, "Sync conflict recovery")
	assert.Contains(t, output, want)
	recovery := strings.Split(strings.Split(output, "Sync conflict recovery")[1], "\n\n")[0]
	assert.Equal(t, 1, strings.Count(recovery, taskID), "one actual recovery operation must be reported")
}

func assertDoctorSyncEvent(t *testing.T, events []taskstate.Event, eventType taskstate.EventType, commit string) {
	t.Helper()
	for _, event := range events {
		if event.Type == eventType && event.Commit == commit {
			return
		}
	}
	t.Fatalf("events = %#v, want %s with commit %q", events, eventType, commit)
}
