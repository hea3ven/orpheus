//go:build integration

package cli_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowCrossRepositoryNestedEpicsPreserveOwnershipAndLifecycle(t *testing.T) {
	fixture := newCommandWorkflow(t)
	alpha := newOwnershipAuthoringBackend(ownershipAuthoringEpic("op-root", taskmodel.StatusOpen), ownershipAuthoringEpic("op-other", taskmodel.StatusOpen))
	beta := newOwnershipAuthoringBackend()
	beta.createdID = "be-nested"
	betaRepo := crossRepositoryOwner()
	betaRepo.TaskSource, betaRepo.TaskMode, betaRepo.TaskPrefix = "gig", "managed", "be"
	betaRepo.BeadsMode, betaRepo.BeadsPrefix = "", ""
	fixture.withRegisteredRepos(ownershipAuthoringRepo(), betaRepo)
	fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		if source.Repository.ID == "alpha" {
			return alpha, nil
		}
		return beta, nil
	}

	fixture.mustExecute("task", "create", "--repo", "beta", "--type", "epic", "--title", "Nested", "--description", "Plan", "--acceptance", "Done", "--parent", "op-root")
	fixture.mustExecute("task", "create", "--repo", "alpha", "--title", "Child", "--description", "Plan", "--acceptance", "Done", "--parent", "be-nested")
	assert.Equal(t, "op-root", beta.task("be-nested").Relations.ParentID)
	assert.Equal(t, "be-nested", alpha.task("op-9").Relations.ParentID)
	require.Len(t, alpha.creates, 1, "creating a remote child never creates a second task at its parent")
	require.Len(t, beta.creates, 1)
	assert.True(t, beta.creates[0].CrossRepositoryParent)
	assert.True(t, alpha.creates[0].CrossRepositoryParent)
	_, _, err := fixture.execute("task", "start", "be-nested")
	require.ErrorContains(t, err, "parent epic op-root must be in progress")
	fixture.mustExecute("task", "start", "op-root")
	fixture.mustExecute("task", "start", "be-nested")

	for _, args := range [][]string{{"status"}, {"task", "list"}} {
		text, stderr := fixture.mustExecute(append(args, "--sort", "status")...)
		assert.Empty(t, stderr)
		assertStatusGroupOrder(t, text, []string{"op-root", "└─ be-nested", "  └─ op-9", "op-other"})
		for _, id := range []string{"op-root", "be-nested", "op-9", "op-other"} {
			rowCount := 0
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(line, id) {
					rowCount++
				}
			}
			assert.Equal(t, 1, rowCount, "%v: %s must appear once", args, id)
		}
		assert.Contains(t, tableRowForTask(text, "be-nested"), betaRepo.Name)
		assert.Contains(t, tableRowForTask(text, "be-nested"), "Working")
		assert.Contains(t, tableRowForTask(text, "be-nested"), "0/1 done")
		assert.Contains(t, tableRowForTask(text, "op-9"), "Alpha Repo")
		assert.Contains(t, tableRowForTask(text, "op-9"), "Ready")
		assert.Contains(t, tableRowForTask(text, "op-other"), "no child tasks")

		jsonOut, stderr := fixture.mustExecute(append(args, "--sort", "status", "--json")...)
		assert.Empty(t, stderr)
		var entries []taskViewJSONTaskEntry
		require.NoError(t, json.Unmarshal([]byte(jsonOut), &entries))
		require.Len(t, entries, 4)
		assert.Equal(t, []string{"op-root", "be-nested", "op-9", "op-other"}, []string{entries[0].ID, entries[1].ID, entries[2].ID, entries[3].ID})
		assert.Equal(t, betaRepo.Name, entries[1].RepositoryName)
		require.NotNil(t, entries[1].Relationships.Parent)
		assert.Equal(t, "op-root", *entries[1].Relationships.Parent)
		assert.Equal(t, "idle", entries[1].Status)
		assert.Equal(t, "no_run", entries[1].Detail.Kind)
		assert.Equal(t, "epic", entries[1].IssueType)
		assert.Equal(t, &taskViewJSONEpicProgress{Completed: 0, Total: 1}, entries[1].EpicProgress)
		assert.Equal(t, "Alpha Repo", entries[2].RepositoryName)
		assert.Equal(t, "ready", entries[2].Status)
		assert.Equal(t, "none", entries[2].Detail.Kind)
		assert.Equal(t, &taskViewJSONEpicProgress{}, entries[3].EpicProgress)
	}

	for _, filter := range [][]string{{"--repo", "alpha", "--query", "OP-9", "--status", "ready"}, {"--type", "task"}} {
		args := append([]string{"task", "list"}, filter...)
		text, stderr := fixture.mustExecute(args...)
		assert.Empty(t, stderr)
		assert.Contains(t, text, "op-9")
		assert.NotContains(t, text, "op-root")
		assert.NotContains(t, text, "be-nested")
		assert.NotContains(t, text, "└─")
		jsonOut, _ := fixture.mustExecute(append(args, "--json")...)
		var entries []taskViewJSONTaskEntry
		require.NoError(t, json.Unmarshal([]byte(jsonOut), &entries))
		require.Len(t, entries, 1)
		assert.Equal(t, "op-9", entries[0].ID)
		assert.Equal(t, "ready", entries[0].Status)
		require.NotNil(t, entries[0].Relationships.Parent)
		assert.Equal(t, "be-nested", *entries[0].Relationships.Parent)
	}

	listed, _ := fixture.mustExecute("task", "list", "--repo", "alpha", "--query", "op-root", "--json")
	var rows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(listed), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, map[string]any{"completed": float64(0), "total": float64(1)}, rows[0]["epic_progress"])
	shown, _ := fixture.mustExecute("task", "show", "op-root", "--json")
	var detail map[string]any
	require.NoError(t, json.Unmarshal([]byte(shown), &detail))
	assert.Equal(t, []any{"be-nested"}, detail["relationships"].(map[string]any)["children"])
	text, _ := fixture.mustExecute("task", "show", "op-root")
	assert.Contains(t, text, "be-nested")
	_, _, err = fixture.execute("task", "close", "op-root")
	require.ErrorContains(t, err, "be-nested")
	_, _, err = fixture.execute("task", "close", "be-nested")
	require.ErrorContains(t, err, "op-9")

	fixture.mustExecute("task", "edit", "be-nested", "--parent", "op-other")
	assert.Equal(t, "op-other", beta.task("be-nested").Relations.ParentID)
	assert.Empty(t, alpha.task("be-nested").ID, "reparenting does not transfer ownership")
	fixture.mustExecute("task", "edit", "be-nested", "--parent", "op-root")
	fixture.mustExecute("task", "cancel", "op-9")
	assert.Equal(t, taskmodel.StatusCancelled, alpha.task("op-9").Status)
	assert.Equal(t, "be-nested", alpha.task("op-9").Relations.ParentID, "cancellation does not remove the child from its epic")
	shown, _ = fixture.mustExecute("task", "show", "be-nested", "--json")
	var retiredProgress struct {
		EpicProgress taskViewJSONEpicProgress `json:"epic_progress"`
	}
	require.NoError(t, json.Unmarshal([]byte(shown), &retiredProgress))
	assert.Equal(t, taskViewJSONEpicProgress{Completed: 0, Cancelled: 1, Total: 1}, retiredProgress.EpicProgress)
	// Closure writes only the epic. It must take that owner before shared
	// protection, release it on contention, and not lock read-only children.
	store := workstate.NewStore(fixture.paths)
	epic, err := store.Acquire(t.Context(), "beta", "be-nested", "edit epic")
	require.NoError(t, err)
	release := holdMutationLock(t, fixture.paths)
	_, _, err = fixture.executeContended("task", "close", "be-nested")
	var busy *state.LockAcquisitionError
	require.ErrorAs(t, err, &busy)
	assert.Equal(t, fixture.dataRoot+"/locks/tasks/beta/be-nested.lock", busy.Path)
	require.NoError(t, epic.Close())
	_, _, err = fixture.executeContended("task", "close", "be-nested")
	require.ErrorAs(t, err, &busy)
	assert.Equal(t, fixture.dataRoot+"/locks/mutation.lock", busy.Path)
	assert.Equal(t, taskmodel.StatusInProgress, beta.task("be-nested").Status)
	release()
	child, err := store.Acquire(t.Context(), "alpha", "op-9", "inspect child")
	require.NoError(t, err)
	fixture.mustExecute("task", "close", "be-nested")
	require.NoError(t, child.Close())
	fixture.mustExecute("task", "close", "op-root")
	assert.Equal(t, taskmodel.StatusClosed, alpha.task("op-root").Status)
	assert.Equal(t, taskmodel.StatusClosed, beta.task("be-nested").Status)
}

func TestIntegrationWorkflowEpicReparentRejectsCircularWaitThroughExistingDescendants(t *testing.T) {
	for _, nested := range []bool{false, true} {
		name := "direct child"
		if nested {
			name = "nested descendant"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			alpha := newOwnershipAuthoringBackend(ownershipAuthoringEpic("op-root", taskmodel.StatusOpen))
			beta := newOwnershipAuthoringBackend(ownershipAuthoringEpic("be-parent", taskmodel.StatusOpen))
			alpha.createdID = "op-child"
			beta.createdID = "be-nested"
			fixture.withRegisteredRepos(ownershipAuthoringRepo(), crossRepositoryOwner())
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				if source.Repository.ID == "alpha" {
					return alpha, nil
				}
				return beta, nil
			}
			childParent := "op-root"
			if nested {
				fixture.mustExecute("task", "create", "--repo", "beta", "--type", "epic", "--title", "Nested", "--description", "Plan", "--acceptance", "Done", "--parent", "op-root")
				childParent = "be-nested"
			}
			fixture.mustExecute("task", "create", "--repo", "alpha", "--title", "Child", "--description", "Plan", "--acceptance", "Done", "--parent", childParent, "--blocked-by", "be-parent")
			beforeRoot := alpha.task("op-root")
			beforeChild := alpha.task("op-child")
			beforeParent := beta.task("be-parent")

			_, _, err := fixture.execute("task", "edit", "op-root", "--parent", "be-parent")

			require.ErrorContains(t, err, "circular")
			assert.Empty(t, alpha.updates)
			assert.Empty(t, beta.updates)
			assert.Equal(t, beforeRoot, alpha.task("op-root"))
			assert.Equal(t, beforeChild, alpha.task("op-child"))
			assert.Equal(t, beforeParent, beta.task("be-parent"))

			fixture.mustExecute("task", "edit", "op-child", "--remove-block", "be-parent")
			fixture.mustExecute("task", "edit", "op-root", "--parent", "be-parent")
			assert.Equal(t, "be-parent", alpha.task("op-root").Relations.ParentID)
			assert.Empty(t, alpha.task("op-child").Relations.DependencyIDs)
			assert.Equal(t, childParent, alpha.task("op-child").Relations.ParentID)
		})
	}
}

func TestIntegrationWorkflowEpicReparentRequiresCompleteInventoryButBrokenParentCanBeCleared(t *testing.T) {
	fixture := newCommandWorkflow(t)
	root := ownershipAuthoringEpic("op-root", taskmodel.StatusOpen)
	root.Relations.ParentID = "unregistered-parent"
	nested := ownershipAuthoringEpic("be-nested", taskmodel.StatusOpen)
	nested.Relations.ParentID = root.ID
	alpha := newOwnershipAuthoringBackend(root)
	beta := newOwnershipAuthoringBackend(ownershipAuthoringEpic("be-parent", taskmodel.StatusOpen), nested)
	beta.listError = errors.New("child inventory unavailable")
	fixture.withRegisteredRepos(ownershipAuthoringRepo(), crossRepositoryOwner())
	fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		if source.Repository.ID == "alpha" {
			return alpha, nil
		}
		return beta, nil
	}

	_, _, err := fixture.execute("task", "edit", root.ID, "--parent", "be-parent")

	require.ErrorContains(t, err, "direct children incomplete")
	assert.Empty(t, alpha.updates)
	assert.Empty(t, beta.updates)
	assert.Equal(t, root, alpha.task(root.ID))
	inventoryReads := beta.listCalls

	release := holdMutationLock(t, fixture.paths)
	_, _, err = fixture.executeContended("task", "edit", root.ID, "--parent", "")
	var busy *state.LockAcquisitionError
	require.ErrorAs(t, err, &busy)
	assert.Equal(t, fixture.dataRoot+"/locks/mutation.lock", busy.Path)
	assert.Equal(t, root, alpha.task(root.ID))
	release()
	fixture.mustExecute("task", "edit", root.ID, "--parent", "")

	assert.Empty(t, alpha.task(root.ID).Relations.ParentID)
	assert.Equal(t, inventoryReads, beta.listCalls, "detachment must not require child inventory")
	assert.Equal(t, nested, beta.task(nested.ID))
}

func TestIntegrationWorkflowEpicUnavailableMembershipIsIncompleteAndCannotClose(t *testing.T) {
	fixture := newCommandWorkflow(t)
	alpha := newOwnershipAuthoringBackend(ownershipAuthoringEpic("op-root", taskmodel.StatusInProgress))
	child := ownershipAuthoringTask("be-child", "Child", taskmodel.StatusClosed, taskmodel.IssueTypeTask)
	child.Relations.ParentID = "op-root"
	beta := newOwnershipAuthoringBackend(child)
	beta.listError = errors.New("child inventory unavailable")
	fixture.withRegisteredRepos(ownershipAuthoringRepo(), crossRepositoryOwner())
	fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		if source.Repository.ID == "alpha" {
			return alpha, nil
		}
		return beta, nil
	}

	for _, args := range [][]string{{"status", "--full", "--json"}, {"task", "list", "--repo", "alpha", "--query", "op-root", "--json"}} {
		stdout, stderr, err := fixture.execute(args...)
		require.Error(t, err)
		assert.Contains(t, stderr, "incomplete")
		assert.Contains(t, stderr, "child inventory unavailable")
		var rows []taskViewJSONTaskEntry
		require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
		require.Len(t, rows, 1)
		assert.Equal(t, "op-root", rows[0].ID)
		assert.Equal(t, "needs_attention", rows[0].Status)
		assert.Equal(t, "relationship_context_unavailable", rows[0].Detail.Kind)
		assert.Equal(t, &taskViewJSONEpicProgress{Incomplete: true}, rows[0].EpicProgress)
	}
	stdout, _, err := fixture.execute("task", "show", "op-root", "--json")
	require.Error(t, err)
	assert.Empty(t, stdout)
	_, _, err = fixture.execute("task", "close", "op-root")
	require.ErrorContains(t, err, "incomplete")
	assert.Empty(t, alpha.closed)

	beta.listError = nil
	fixture.mustExecute("task", "close", "op-root")
	assert.Equal(t, taskmodel.StatusClosed, alpha.task("op-root").Status)
}
