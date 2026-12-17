//go:build integration

package cli_test

import (
	"encoding/json"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskOwnershipBeforeWorkflowCreation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCommandWorkflow(t)
		first := anOpenTask("op-first")
		other := ownershipAuthoringTask("op-other", "Other", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
		backend := newOwnershipAuthoringBackend(first, other)
		setupOwnershipAuthoringWorkflow(t, f, ownershipAuthoringRepo(), backend)
		session, err := workstate.NewStore(f.paths).Acquire(t.Context(), "alpha", first.ID, "competing task edit")
		require.NoError(t, err)

		for _, args := range [][]string{
			{"edit", first.ID, "--title", "conflicting edit"}, {"cancel", first.ID},
			{"start", first.ID}, {"close", first.ID}, {"run", first.ID}, {"config", first.ID, "--agent", "a"},
			{"reset", first.ID}, {"block", first.ID}, {"unblock", first.ID},
		} {
			_, _, err := f.execute(append([]string{"task"}, args...)...)
			var busy *state.LockAcquisitionError
			require.ErrorAs(t, err, &busy, "%v", args)
			assert.Contains(t, busy.Operation, "task "+args[0])
			assert.Equal(t, f.dataRoot+"/locks/tasks/alpha/op-first.lock", busy.Path)
		}
		assert.Empty(t, backend.getCalls, "contenders must not inspect mutable task state")
		assert.Equal(t, first, backend.tasks[first.ID])
		f.mustExecute("task", "edit", other.ID, "--title", "independent")
		assert.Equal(t, "independent", backend.tasks[other.ID].Title)
		shown, _ := f.mustExecute("task", "show", first.ID)
		assert.Contains(t, shown, first.Title)
		closed := make(chan error, 1)
		time.AfterFunc(2*time.Second, func() { closed <- session.Close() })
		f.mustExecute("task", "cancel", first.ID)
		require.NoError(t, <-closed)
		assert.Equal(t, taskmodel.StatusCancelled, backend.tasks[first.ID].Status)
	})
}

func TestIntegrationWorkflowTaskCancelUpdatesQueuesWithoutSatisfyingDependency(t *testing.T) {
	fixture := newCommandWorkflow(t)
	retired := anOpenTask("op-retired")
	dependent := ownershipAuthoringTask("op-dependent", "Dependent work", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
	dependent.Relations.DependencyIDs = []string{retired.ID}
	backend := newOwnershipAuthoringBackend(retired, dependent)
	setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	const reason = "Superseded by another plan"

	output, stderr := fixture.mustExecute("task", "cancel", retired.ID, "--reason", reason)
	assert.Contains(t, output, "Task op-retired cancelled")
	assert.Empty(t, stderr, "no dedicated worktree means no confirmation prompt")

	queue, _ := fixture.mustExecute("status", "--json")
	assert.JSONEq(t, "[]", queue, "neither the cancelled task nor its waiting dependent belongs in the queue")
	listed, _ := fixture.mustExecute("task", "list", "--json")
	var rows []taskViewJSONTaskEntry
	require.NoError(t, json.Unmarshal([]byte(listed), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, dependent.ID, rows[0].ID)
	assert.Equal(t, "blocked", rows[0].Status)
	filtered, _ := fixture.mustExecute("task", "list", "--status", "cancelled", "--json")
	require.NoError(t, json.Unmarshal([]byte(filtered), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, retired.ID, rows[0].ID)
	assert.Equal(t, "cancelled", rows[0].Status)
	text, _ := fixture.mustExecute("task", "show", retired.ID)
	assert.Contains(t, text, "cancelled")
	assert.Contains(t, text, reason)
	jsonOut, _ := fixture.mustExecute("task", "show", retired.ID, "--json")
	var shown map[string]any
	require.NoError(t, json.Unmarshal([]byte(jsonOut), &shown))
	assert.Equal(t, "cancelled", shown["status"])
	assert.Equal(t, reason, shown["cancel_reason"])

	assertCompletionChoices(t, fixture, []string{"task", "edit", dependent.ID, "--remove-block", "op-"}, []string{retired.ID})
	fixture.mustExecute("task", "edit", dependent.ID, "--remove-block", retired.ID)
	ready, _ := fixture.mustExecute("status", "--json")
	require.NoError(t, json.Unmarshal([]byte(ready), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, dependent.ID, rows[0].ID)
	assert.Equal(t, "ready", rows[0].Status)
}

func TestIntegrationWorkflowTaskCancelWithoutRecordedGitTargetRequiresManualCleanup(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	branch, worktree := fixture.expectedTarget(taskID)
	fixture.withBackendTarget(taskID, branch, worktree)

	out, warning, err := fixture.executeWithInput("y\n", "task", "cancel", taskID)

	require.NoError(t, err)
	assert.Contains(t, out, "cancelled")
	assert.Contains(t, warning, worktree)
	assert.Contains(t, warning, "remove it manually")
	assert.NotContains(t, warning, "doctor --fix")
	_, retired := fixture.loadFinalTask(taskID)
	assert.Equal(t, taskmodel.StatusCancelled, retired.Status)
}

func TestIntegrationWorkflowTaskCancelPreservesCheckoutWhileOrphanedChildIsLive(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	checkout := f.seedUnresolvedImplementation(id, repo, false, nil)
	checkout.write("draft.txt", "child's unfinished work")
	before, item := f.loadFinalTask(id)
	execution := before.Runs[0].Execution
	f.options.Dependencies.ProcessProbe = func(pid int) (agentexec.ProcessLiveness, error) {
		if pid == execution.ChildPID {
			return agentexec.ProcessLive, nil
		}
		require.Equal(t, execution.SupervisorPID, pid)
		return agentexec.ProcessAbsent, nil
	}

	_, _, err := f.runError("y\n", "task", "cancel", id)

	require.ErrorContains(t, err, "implementation execution is live")
	after, stillActive := f.loadFinalTask(id)
	assert.Equal(t, item, stillActive)
	assert.Equal(t, before, after)
	retained := f.requireTaskWorktree(repo, id)
	assert.Equal(t, "child's unfinished work", retained.files["draft.txt"])
}

func TestIntegrationWorkflowTaskCancelAfterManualPublicationRecovery(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id, checkout, pr := f.withCapturedPRInput()
	f.withWorktreeCleanup(pr.repo)
	git := f.options.Dependencies.FinalizationGit.(*worktreePublicationGit)
	interrupted := errors.New("packaging interrupted")
	git.hook = func(*memoryWorktree) error { return interrupted }
	_, _, err := f.runError("a\n", "task", "run", id)
	require.ErrorIs(t, err, interrupted)
	before, item := f.loadFinalTask(id)

	_, _, err = f.runError("y\n", "task", "cancel", id)
	require.ErrorContains(t, err, "unresolved publication")
	busy, stillActive := f.loadFinalTask(id)
	assert.Equal(t, item, stillActive)
	assert.Equal(t, before, busy)

	git.hook = nil
	checkout.write("filters.conf", "operator-repaired contents\n")
	repaired := f.commitOperatorChanges(checkout, "Operator repair")
	f.run("c\n", "task", "run", id)
	assert.Equal(t, checkout.filesAt(repaired), checkout.filesAt(pr.repo.originHeads[checkout.branch]))
	_, published := f.loadFinalTask(id)
	assert.Equal(t, fixturePRURL, published.OrpheusMetadata().PRURL)
	pr.state = pullrequest.StateClosed
	_, _, err = f.runError("", "task", "run", id)
	require.ErrorContains(t, err, "closed without merge")
	observed, _ := f.loadFinalTask(id)

	out, _ := f.run("y\n", "task", "cancel", id)
	assert.Contains(t, out, "cancelled")
	after, cancelled := f.loadFinalTask(id)
	assert.Equal(t, taskmodel.StatusCancelled, cancelled.Status)
	assert.Equal(t, observed, after, "recovery and cancellation must preserve the original operation")
	assert.NotContains(t, pr.repo.worktrees, checkout.dir)
}

func checkCancellationAfterClosedPR(t *testing.T, f *syncWorkflowFixture, observed taskstate.TaskState, item taskmodel.Task) {
	t.Helper()
	worktree := item.OrpheusMetadata().Worktree
	f.forceInteractiveReviewOutput(100)
	output, prompt := f.run("\n", "task", "cancel", item.ID)
	assert.Contains(t, output, "not cancelled")
	assert.Contains(t, prompt, worktree)
	assert.Contains(t, prompt, "[y/N]")
	afterDecline, unchanged := f.loadFinalTask(item.ID)
	assert.Equal(t, observed, afterDecline)
	assert.Equal(t, item, unchanged)
	assert.Contains(t, f.pr.repo.worktrees, worktree)

	f.checkout.write("untracked.txt", "operator content\n")
	output, warning := f.run("y\n", "task", "cancel", item.ID)
	assert.Contains(t, output, "cancelled")
	assert.Contains(t, warning, worktree)
	assert.Contains(t, warning, "worktree contains modified or untracked files")
	assert.Contains(t, warning, "orpheus doctor --fix")
	afterFailure, cancelled := f.loadFinalTask(item.ID)
	assert.Equal(t, taskmodel.StatusCancelled, cancelled.Status)
	assert.Contains(t, f.pr.repo.worktrees, worktree)
	assert.Equal(t, observed, afterFailure, "cancellation must not impersonate delivery finalization")
	inspection := readWorkflowInspection(t, f.workflowFixture, item.ID)
	assert.Equal(t, "external_review", inspection["phase"])
	assert.Equal(t, "completed", workflowJSONObject(t, inspection["next"])["action"])
	assert.Equal(t, float64(1), inspection["branch_sync"], "cancellation preserves the recorded sync occurrence")

	f.checkout.remove("untracked.txt")
	output, _ = f.run("", "doctor", "--fix")
	assert.Contains(t, output, "removed")
	assert.NotContains(t, f.pr.repo.worktrees, worktree)
	_, stillCancelled := f.loadFinalTask(item.ID)
	assert.Equal(t, taskmodel.StatusCancelled, stillCancelled.Status)
}
