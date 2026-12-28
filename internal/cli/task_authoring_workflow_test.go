//go:build workflow

package cli_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/registry"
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

	fixture.options.Environment["ORPHEUS_REPO_ID"] = "alpha"
	fixture.options.TaskWorkingDirectory = "/fixture/repos/beta/nested"
	stdout, _ = fixture.mustExecute("task", "create", "--title", "From active repo",
		"--description", "Active repo beats cwd.", "--acceptance", "Alpha owns the task.")
	assert.Contains(t, stdout, "Created task alpha-1.")
	assertTaskSourceContainsExactly(t, "alpha", backends["alpha"], "alpha-1")

	delete(fixture.options.Environment, "ORPHEUS_REPO_ID")
	fixture.options.TaskWorkingDirectory = "/fixture/repos/alpha/nested"
	stdout, _ = fixture.mustExecute("task", "create", "--title", "Follow-up",
		"--description", "Create from the selected checkout.", "--acceptance", "Alpha owns the task.")
	assert.Contains(t, stdout, "Created task alpha-2.")
	assertTaskSourceContainsExactly(t, "alpha", backends["alpha"], "alpha-1", "alpha-2")
	assertTaskSourceContainsExactly(t, "beta", backends["beta"], "beta-1")

	fixture.options.TaskWorkingDirectory = "/fixture/repos"
	_, _, err = fixture.execute("task", "create", "--title", "Outside", "--description", "Outside repo.", "--acceptance", "Rejected.")
	require.ErrorContains(t, err, "pass --repo")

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

func TestIntegrationWorkflowTaskCreateRejectsInvalidRequestsAndReportsFailures(t *testing.T) {
	t.Run("missing planning fields and unsupported type", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			args []string
			want string
		}{
			{name: "missing title", args: []string{"task", "create", "--repo", "alpha", "--description", "desc", "--acceptance", "acc"}, want: "title"},
			{name: "missing description", args: []string{"task", "create", "--repo", "alpha", "--title", "title", "--acceptance", "acc"}, want: "description"},
			{name: "missing acceptance", args: []string{"task", "create", "--repo", "alpha", "--title", "title", "--description", "desc"}, want: "acceptance"},
			{name: "unsupported type", args: []string{"task", "create", "--repo", "alpha", "--type", "bug", "--title", "title", "--description", "desc", "--acceptance", "acc"}, want: "unsupported item type"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fixture := newCommandWorkflow(t)
				backend := newOwnershipAuthoringBackend()
				setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)
				stdout, _, err := fixture.execute(tc.args...)
				require.ErrorContains(t, err, tc.want)
				assert.Empty(t, stdout)
				assert.Zero(t, backend.mutationCount())
			})
		}
	})

	t.Run("invalid relations before mutation", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			tasks []taskmodel.Task
			args  []string
			want  string
		}{
			{
				name:  "child waits on own parent",
				tasks: []taskmodel.Task{ownershipAuthoringEpic("op-parent", taskmodel.StatusOpen)},
				args:  []string{"--parent", "op-parent", "--blocked-by", "op-parent"},
				want:  "circular",
			},
			{
				name:  "closed parent",
				tasks: []taskmodel.Task{ownershipAuthoringEpic("op-parent", taskmodel.StatusClosed)},
				args:  []string{"--parent", "op-parent"},
				want:  "is closed",
			},
			{
				name:  "non epic parent",
				tasks: []taskmodel.Task{ownershipAuthoringTask("op-parent", "Task", taskmodel.StatusOpen, taskmodel.IssueTypeTask)},
				args:  []string{"--parent", "op-parent"},
				want:  "must be an epic",
			},
			{
				name: "missing parent",
				args: []string{"--parent", "op-parent"},
				want: "was not found",
			},
			{
				name:  "unsupported dependency",
				tasks: []taskmodel.Task{{ID: "op-bug", Title: "Bug", IssueType: taskmodel.IssueTypeBug, Status: taskmodel.StatusOpen}},
				args:  []string{"--blocked-by", "op-bug"},
				want:  "must be a task or epic",
			},
			{
				name: "missing cross repository dependency",
				args: []string{"--blocked-by", "be-1"},
				want: "was not found in repository beta",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fixture := newCommandWorkflow(t)
				alpha := newOwnershipAuthoringBackend(tc.tasks...)
				beta := newOwnershipAuthoringBackend()
				fixture.withRegisteredRepos(ownershipAuthoringRepo(), crossRepositoryOwner())
				fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
					if source.Repository.ID == "alpha" {
						return alpha, nil
					}
					return beta, nil
				}
				args := append([]string{"task", "create", "--repo", "alpha", "--title", "title", "--description", "desc", "--acceptance", "acc"}, tc.args...)
				stdout, _, err := fixture.execute(args...)
				require.ErrorContains(t, err, tc.want)
				assert.Empty(t, stdout)
				assert.Zero(t, alpha.mutationCount())
			})
		}
	})

	t.Run("ambiguous relation prefix regardless of repository order", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			flag string
			task taskmodel.Task
		}{
			{name: "parent", flag: "--parent", task: ownershipAuthoringEpic("op-long-parent", taskmodel.StatusOpen)},
			{name: "blocking dependency", flag: "--blocked-by", task: ownershipAuthoringTask("op-long-dep", "Dep", taskmodel.StatusOpen, taskmodel.IssueTypeTask)},
		} {
			for _, reversed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/reversed=%t", tc.name, reversed), func(t *testing.T) {
					fixture := newCommandWorkflow(t)
					short := ownershipAuthoringRepo()
					short.ID, short.Name, short.BeadsPrefix = "short", "Short", "op"
					long := aRegisteredRepo("long")
					long.BeadsPrefix = "op-long"
					repos := []registry.Repo{short, long}
					if reversed {
						repos = []registry.Repo{long, short}
					}
					backend := newOwnershipAuthoringBackend(tc.task)
					fixture.withRegisteredRepos(repos...)
					fixture.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
						return backend, nil
					}

					_, _, err := fixture.execute("task", "create", "--repo", "long", "--title", "title", "--description", "desc", "--acceptance", "acc", tc.flag, tc.task.ID)
					require.ErrorIs(t, err, taskmodel.ErrAmbiguousTaskPrefix)
					assert.Zero(t, backend.mutationCount())
				})
			}
		}
	})

	t.Run("source-neutral backend error and partial creation recovery guidance", func(t *testing.T) {
		fixture := newCommandWorkflow(t)
		backendErr := errors.New("Beads backend unavailable")
		fixture.withRegisteredRepos(ownershipAuthoringRepo())
		fixture.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			return nil, backendErr
		}
		_, _, err := fixture.execute("task", "create", "--repo", "alpha", "--title", "title", "--description", "desc", "--acceptance", "acc")
		require.ErrorIs(t, err, backendErr)
		assert.NotContains(t, strings.ToLower(err.Error()), "beads", "command error must remain source-neutral")

		setupErr := errors.New("dependency write failed")
		backend := newOwnershipAuthoringBackend()
		backend.createErr = setupErr
		backend.createPartial = taskmodel.Task{ID: "op-created"}
		setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)
		stdout, _, err := fixture.execute("task", "create", "--repo", "alpha", "--title", "title", "--description", "desc", "--acceptance", "acc")
		require.ErrorIs(t, err, setupErr)
		assert.Empty(t, stdout)
		for _, want := range []string{"op-created", "was created", "task edit", "do not repeat task create"} {
			assert.ErrorContains(t, err, want)
		}
	})
}

func TestIntegrationWorkflowTaskEditValidatesContentCyclesAndRepairsUnsupportedDependencies(t *testing.T) {
	t.Run("invalid edits and parent cycles reject before mutation", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			tasks []taskmodel.Task
			args  []string
			want  string
		}{
			{
				name:  "missing foreign parent",
				tasks: []taskmodel.Task{ownershipAuthoringTask("op-1", "Original", taskmodel.StatusOpen, taskmodel.IssueTypeTask)},
				args:  []string{"task", "edit", "op-1", "--parent", "be-parent"},
				want:  "was not found in repository beta",
			},
			{
				name:  "unsupported target",
				tasks: []taskmodel.Task{{ID: "op-1", Title: "Bug", IssueType: taskmodel.IssueTypeBug, Status: taskmodel.StatusOpen}},
				args:  []string{"task", "edit", "op-1", "--title", "Changed"},
				want:  "unsupported item type",
			},
			{
				name:  "blank title",
				tasks: []taskmodel.Task{ownershipAuthoringTask("op-1", "Original", taskmodel.StatusOpen, taskmodel.IssueTypeTask)},
				args:  []string{"task", "edit", "op-1", "--title", ""},
				want:  "title is required",
			},
			{
				name:  "blank description",
				tasks: []taskmodel.Task{ownershipAuthoringTask("op-1", "Original", taskmodel.StatusOpen, taskmodel.IssueTypeTask)},
				args:  []string{"task", "edit", "op-1", "--description", " \n "},
				want:  "description is required",
			},
			{
				name:  "blank acceptance",
				tasks: []taskmodel.Task{ownershipAuthoringTask("op-1", "Original", taskmodel.StatusOpen, taskmodel.IssueTypeTask)},
				args:  []string{"task", "edit", "op-1", "--acceptance", ""},
				want:  "acceptance criteria is required",
			},
			{
				name: "direct parent-child cycle",
				tasks: []taskmodel.Task{
					ownershipAuthoringEpic("op-1", taskmodel.StatusOpen),
					func() taskmodel.Task {
						c := ownershipAuthoringEpic("op-child", taskmodel.StatusOpen)
						c.Relations.ParentID = "op-1"
						return c
					}(),
				},
				args: []string{"task", "edit", "op-1", "--parent", "op-child"},
				want: "parent-child cycle",
			},
			{
				name: "transitive parent-child cycle",
				tasks: []taskmodel.Task{
					ownershipAuthoringEpic("op-1", taskmodel.StatusOpen),
					func() taskmodel.Task {
						m := ownershipAuthoringEpic("op-middle", taskmodel.StatusOpen)
						m.Relations.ParentID = "op-1"
						return m
					}(),
					func() taskmodel.Task {
						c := ownershipAuthoringEpic("op-child", taskmodel.StatusOpen)
						c.Relations.ParentID = "op-middle"
						return c
					}(),
				},
				args: []string{"task", "edit", "op-1", "--parent", "op-child"},
				want: "parent-child cycle",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fixture := newCommandWorkflow(t)
				alpha := newOwnershipAuthoringBackend(tc.tasks...)
				beta := newOwnershipAuthoringBackend()
				fixture.withRegisteredRepos(ownershipAuthoringRepo(), crossRepositoryOwner())
				fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
					if source.Repository.ID == "alpha" {
						return alpha, nil
					}
					return beta, nil
				}
				stdout, _, err := fixture.execute(tc.args...)
				require.ErrorContains(t, err, tc.want)
				assert.Empty(t, stdout)
				assert.Zero(t, alpha.mutationCount())
				assert.Zero(t, beta.mutationCount())
			})
		}
	})

	t.Run("fails closed when transitive dependency graph is unreadable and hides backend storage details", func(t *testing.T) {
		fixture := newCommandWorkflow(t)
		dep := ownershipAuthoringTask("op-dep", "Dependency", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
		dep.Relations.DependencyIDs = []string{"op-unreadable"}
		backend := newOwnershipAuthoringBackend(ownershipAuthoringTask("op-1", "Original", taskmodel.StatusOpen, taskmodel.IssueTypeTask), dep)
		backend.getErrors = map[string]error{"op-unreadable": errors.New("backend unavailable")}
		setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)

		_, _, err := fixture.execute("task", "edit", "op-1", "--add-block", "op-dep")
		require.ErrorContains(t, err, "cannot inspect relationship")
		assert.Zero(t, backend.mutationCount())

		storageErr := errors.New("private storage details")
		backend.updateErr = storageErr
		_, _, err = fixture.execute("task", "edit", "op-1", "--title", "Changed")
		require.ErrorIs(t, err, storageErr)
		assert.EqualError(t, err, `task edit op-1: cannot update task "op-1" in repository alpha`)
	})

	t.Run("preserves long-form markdown content and allows removing unsupported blockers", func(t *testing.T) {
		fixture := newCommandWorkflow(t)
		current := ownershipAuthoringTask("op-1", "Original", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
		current.Relations.DependencyIDs = []string{"op-bug"}
		bug := taskmodel.Task{ID: "op-bug", Title: "Legacy bug", IssueType: taskmodel.IssueTypeBug, Status: taskmodel.StatusOpen}
		backend := newOwnershipAuthoringBackend(current, bug)
		setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)

		description := "  indented description\n"
		design := "\tcode block\n\n"
		acceptance := "  - indented acceptance\n"
		fixture.mustExecute("task", "edit", "op-1", "--description", description, "--design", design, "--acceptance", acceptance, "--remove-block", "op-bug")

		require.Len(t, backend.updates, 1)
		assert.Equal(t, &description, backend.updates[0].Description)
		assert.Equal(t, &design, backend.updates[0].Design)
		assert.Equal(t, &acceptance, backend.updates[0].AcceptanceCriteria)
		assert.Equal(t, []string{"op-bug"}, backend.updates[0].RemoveBlockingIDs)
	})
}
