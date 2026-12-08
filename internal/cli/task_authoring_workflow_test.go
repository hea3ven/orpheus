//go:build integration

package cli_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskAuthoringPrioritiesReadBackThroughExistingViews(t *testing.T) {
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	backend := newOwnershipAuthoringBackend()
	setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)

	stdout, stderr := fixture.mustExecute(
		"task", "create", "--repo", "alpha", "--type", "epic", "--title", "Plan work",
		"--description", "# Description\n\nLong form.", "--design", "# Design", "--acceptance", "- works",
		"--external-ref", "PLAN-3", "-p", "P1",
	)

	is.Empty(stderr)
	is.Equal("Created epic op-9.\n", stdout)
	require.Len(t, backend.creates, 1)
	is.Equal(taskmodel.CreateOptions{
		Title:              "Plan work",
		Description:        "# Description\n\nLong form.",
		Design:             "# Design",
		AcceptanceCriteria: "- works",
		ExternalRef:        "PLAN-3",
		IssueType:          taskmodel.IssueTypeEpic,
		Priority:           new(1),
	}, backend.creates[0])

	before := backend.task("op-9")
	fixture.mustExecute("task", "edit", "op-9", "--priority", "0")
	before.Priority = 0
	is.Equal(before, backend.task("op-9"), "priority-only edits preserve the rest of the plan")
	fixture.mustExecute("task", "edit", "op-9", "--design", "Updated design")
	is.Nil(backend.updates[1].Priority, "omitted edit priority must not become P2 or P0")
	is.Zero(backend.task("op-9").Priority)

	backend.createdID = "op-10"
	fixture.mustExecute("task", "create", "--repo", "alpha", "--title", "Implement work",
		"--description", "Description", "--acceptance", "Acceptance")
	require.Len(t, backend.creates, 2)
	is.Equal(new(2), backend.creates[1].Priority, "creation defaults to P2")
	is.Equal(2, backend.task("op-10").Priority)
	fixture.mustExecute("task", "edit", "op-10", "-p", "P4")

	show, _ := fixture.mustExecute("task", "show", "op-10")
	is.Contains(show, "Priority: 4")
	showJSON, _ := fixture.mustExecute("task", "show", "op-10", "--json")
	var detail struct {
		ID       string `json:"id"`
		Priority int    `json:"priority"`
	}
	require.NoError(t, json.Unmarshal([]byte(showJSON), &detail))
	is.Equal("op-10", detail.ID)
	is.Equal(4, detail.Priority)
	for _, args := range [][]string{{"task", "list", "--json"}, {"status", "--json"}} {
		output, _ := fixture.mustExecute(args...)
		var entries []taskViewJSONTaskEntry
		require.NoError(t, json.Unmarshal([]byte(output), &entries))
		priorities := make(map[string]int)
		for _, entry := range entries {
			priorities[entry.ID] = entry.Priority
		}
		is.Equal(map[string]int{"op-9": 0, "op-10": 4}, priorities)
	}
}

func TestIntegrationWorkflowTaskAuthoringRejectsInvalidPriorityAndClosedEditsWithoutMutation(t *testing.T) {
	fixture := newCommandWorkflow(t)
	backend := newOwnershipAuthoringBackend(
		ownershipAuthoringTask("op-1", "Original", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
		ownershipAuthoringEpic("op-closed", taskmodel.StatusClosed),
	)
	setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)
	before := backend.task("op-1")
	closed := backend.task("op-closed")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"task", "create", "--repo", "alpha", "--title", "Invalid", "--description", "Description", "--acceptance", "Acceptance", "--priority", "P5"}, "invalid --priority"},
		{[]string{"task", "edit", "op-1", "--title", "Must not change", "-p", "-1"}, "invalid --priority"},
		{[]string{"task", "edit", "op-1", "--priority="}, "invalid --priority"},
		{[]string{"task", "edit", "op-closed", "-p", "P0"}, "is closed"},
	} {
		stdout, _, err := fixture.execute(tc.args...)
		require.ErrorContains(t, err, tc.want)
		assert.Empty(t, stdout)
		assert.Zero(t, backend.mutationCount())
		assert.Equal(t, before, backend.task("op-1"))
		assert.Equal(t, closed, backend.task("op-closed"))
	}
}

func TestIntegrationWorkflowTaskCreateUsesExplicitRepositoryAndItsExternalReferenceGate(t *testing.T) {
	fixture := newCommandWorkflow(t)
	backends := fixture.withRegisteredGigRepos("/fixture/repos/alpha", "/fixture/repos/beta")
	fixture.mustExecute("repo", "config", "set", "beta", "title-template", "[{{external_ref}}] {{summary}}")
	fixture.options.Environment["ORPHEUS_REPO_ID"] = "alpha"
	args := []string{"task", "create", "--repo", "beta", "--title", "Add repository filters",
		"--description", "Filter results by repository.", "--acceptance", "Only matching results appear.", "--priority", "P0"}

	stdout, _, err := fixture.execute(append(args, "--external-ref", " \t\n ")...)

	require.ErrorContains(t, err, "--external-ref <reference>")
	assert.Empty(t, stdout)
	assertTaskSourceContainsExactly(t, "beta", backends["beta"])

	stdout, stderr := fixture.mustExecute(append(args, "--external-ref", "PLAN-7")...)
	shown, _ := fixture.mustExecute("task", "show", "beta-1")

	assert.Empty(t, stderr)
	assert.Contains(t, stdout, "Created task beta-1.")
	for _, field := range []string{
		"Title: Add repository filters", "External reference: PLAN-7", "Priority: 0", "Type: task",
		"Description: Filter results by repository.", "Acceptance criteria: Only matching results appear.",
	} {
		assert.Contains(t, shown, field)
	}
	assertTaskSourceContainsExactly(t, "beta", backends["beta"], "beta-1")
	assertTaskSourceContainsExactly(t, "alpha", backends["alpha"])

	delete(fixture.options.Environment, "ORPHEUS_REPO_ID")
	fixture.options.TaskWorkingDirectory = "/fixture/repos/alpha/nested"
	stdout, _ = fixture.mustExecute("task", "create", "--title", "Follow-up",
		"--description", "Create from the selected checkout.", "--acceptance", "Alpha owns the task.")
	assert.Contains(t, stdout, "Created task alpha-1.")
	assertTaskSourceContainsExactly(t, "alpha", backends["alpha"], "alpha-1")
	assertTaskSourceContainsExactly(t, "beta", backends["beta"], "beta-1")

	fixture.mustExecute(append(args, "--type", "epic")...)
	shown, _ = fixture.mustExecute("task", "show", "beta-2")
	assert.Contains(t, shown, "Type: epic")
	assert.Contains(t, shown, "Title: Add repository filters")
}

func assertTaskSourceContainsExactly(t *testing.T, repo string, backend taskmodel.ReadBackend, wantIDs ...string) {
	t.Helper()
	tasks, err := backend.List(t.Context())
	require.NoError(t, err, "list tasks in %s", repo)
	ids := make([]string, 0, len(tasks))
	for _, item := range tasks {
		ids = append(ids, item.ID)
	}
	assert.ElementsMatch(t, wantIDs, ids, "tasks in %s", repo)
}

func TestIntegrationWorkflowTaskEditReportsRecoveryGuidanceAfterPartialMutation(t *testing.T) {
	fixture := newCommandWorkflow(t)
	backend := newOwnershipAuthoringBackend(
		ownershipAuthoringTask("op-1", "Original", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
		ownershipAuthoringTask("op-blocker", "Blocker", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
	)
	storageErr := errors.New("internal dependency write failure")
	backend.dependencyUpdateErr = fmt.Errorf("source edit: %w", taskmodel.PartialUpdateError{Cause: storageErr})
	repo := ownershipAuthoringRepo()
	repo.TaskSource, repo.TaskMode, repo.TaskPrefix = "gig", "managed", "op"
	repo.BeadsMode, repo.BeadsPrefix = "", ""
	setupOwnershipAuthoringWorkflow(t, fixture, repo, backend)

	stdout, stderr, err := fixture.execute("task", "edit", "op-1", "--title", "Changed", "--add-block", "op-blocker")

	require.ErrorIs(t, err, storageErr)
	assert.Empty(t, stdout, "a partial edit must not print success")
	assert.Empty(t, stderr)
	// main prints the returned command error verbatim to the operator.
	assert.EqualError(t, err, `task edit op-1: cannot update task "op-1" in repository alpha; edit partially applied; inspect content and dependencies before retrying`)
	assert.Equal(t, "Changed", backend.task("op-1").Title)
	assert.Empty(t, backend.task("op-1").Relations.DependencyIDs)
}

func TestIntegrationWorkflowTaskEditRequiresExternalReferenceForGatedRepository(t *testing.T) {
	fixture := newCommandWorkflow(t)
	is := assert.New(t)
	backend := newOwnershipAuthoringBackend(
		ownershipAuthoringTask("op-1", "Existing task", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
		ownershipAuthoringEpic("op-epic", taskmodel.StatusOpen),
	)
	setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringGatedRepo(), backend)

	stdout, stderr, err := fixture.execute("task", "edit", "op-1", "--title", "Updated task")

	require.Error(t, err)
	is.Empty(stdout)
	is.Empty(stderr)
	is.Contains(err.Error(), "--external-ref <reference>")
	is.Empty(backend.updates)

	fixture.mustExecute("task", "edit", "op-1", "--external-ref", " PLAN-7 ")
	fixture.mustExecute("task", "edit", "op-1", "--title", "Updated task")
	repaired := backend.task("op-1")
	is.Equal("PLAN-7", repaired.ExternalRef)
	is.Equal("Updated task", repaired.Title)

	_, _, err = fixture.execute("task", "edit", "op-1", "--external-ref", " \t\n ")
	require.ErrorContains(t, err, "--external-ref <reference>")
	is.Equal(repaired, backend.task("op-1"))
	is.Len(backend.updates, 2)

	fixture.mustExecute("task", "edit", "op-epic", "--title", "Plan filters")
	is.Equal("Plan filters", backend.task("op-epic").Title)
	is.Empty(backend.task("op-epic").ExternalRef)
}
