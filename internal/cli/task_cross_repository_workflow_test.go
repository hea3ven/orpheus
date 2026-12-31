//go:build workflow

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/hea3ven/orpheus/internal/registry"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readOnlyTaskBackend exposes only read-side task-source capabilities so
// cross-repository inspection and batch discovery fail if they demand mutators.
type readOnlyTaskBackend struct {
	read     taskmodel.ReadBackend
	getError error
}

func (b readOnlyTaskBackend) Get(ctx context.Context, id string) (taskmodel.Task, error) {
	if b.getError != nil {
		return taskmodel.Task{}, b.getError
	}
	return b.read.Get(ctx, id)
}

func (b readOnlyTaskBackend) List(ctx context.Context) ([]taskmodel.Task, error) {
	return b.read.List(ctx)
}

func (b readOnlyTaskBackend) ListFiltered(ctx context.Context, filter taskmodel.ListFilter) ([]taskmodel.Task, error) {
	items, err := b.List(ctx)
	if err != nil {
		return nil, err
	}
	var result []taskmodel.Task
	for _, item := range items {
		if filter.Matches(item) {
			result = append(result, item)
		}
	}
	return result, nil
}

// dispatchOnlyTaskBackend exposes read capabilities plus initial dispatch
// activation, omitting unrelated task creation, publication, and closure mutators.
type dispatchOnlyTaskBackend struct {
	readOnlyTaskBackend
	dispatch taskmodel.DispatchMutator
}

func (b dispatchOnlyTaskBackend) MarkInProgress(ctx context.Context, taskID, branch, worktree string) error {
	return b.dispatch.MarkInProgress(ctx, taskID, branch, worktree)
}

// closeOnlyTaskBackend exposes read capabilities plus closure for finalization,
// omitting unrelated creation, dispatch, and publication mutators.
type closeOnlyTaskBackend struct {
	readOnlyTaskBackend
	closer taskmodel.CloseMutator
}

func (b closeOnlyTaskBackend) Close(ctx context.Context, taskID string) error {
	return b.closer.Close(ctx, taskID)
}

// progressionOnlyTaskBackend exposes workflow progression capabilities without
// task creation or unrelated authoring/lifecycle mutators.
type progressionOnlyTaskBackend struct {
	backend *memoryTaskBackend
}

func (b progressionOnlyTaskBackend) Get(ctx context.Context, id string) (taskmodel.Task, error) {
	return b.backend.Get(ctx, id)
}

func (b progressionOnlyTaskBackend) List(ctx context.Context) ([]taskmodel.Task, error) {
	return b.backend.List(ctx)
}

func (b progressionOnlyTaskBackend) MarkInProgress(ctx context.Context, taskID, branch, worktree string) error {
	return b.backend.MarkInProgress(ctx, taskID, branch, worktree)
}

func (b progressionOnlyTaskBackend) SetPRURL(ctx context.Context, taskID, prURL string) error {
	return b.backend.SetPRURL(ctx, taskID, prURL)
}

type crossRepositoryReadBackend struct {
	*memoryTaskBackend
}

func (b crossRepositoryReadBackend) ListFiltered(ctx context.Context, filter taskmodel.ListFilter) ([]taskmodel.Task, error) {
	items, err := b.List(ctx)
	if err != nil {
		return nil, err
	}
	var result []taskmodel.Task
	for _, item := range items {
		if filter.Matches(item) {
			result = append(result, item)
		}
	}
	return result, nil
}

func crossRepositoryOwner() registry.Repo {
	repo := aRegisteredRepo("beta")
	repo.BeadsPrefix = "be"
	return repo
}

func crossRepositoryTransitiveOwner() registry.Repo {
	repo := aRegisteredRepo("gamma")
	repo.BeadsPrefix = "ga"
	return repo
}

func TestIntegrationWorkflowCrossRepositoryAuthoringAndEpicActivation(t *testing.T) {
	fixture := newCommandWorkflow(t)
	consumer := newOwnershipAuthoringBackend()
	prerequisite := ownershipAuthoringTask("be-1", "Prerequisite", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)
	owner := newOwnershipAuthoringBackend(prerequisite, ownershipAuthoringEpic("be-2", taskmodel.StatusClosed))
	fixture.withRegisteredRepos(ownershipAuthoringRepo(), crossRepositoryOwner())
	fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		if source.Repository.ID == "alpha" {
			return consumer, nil
		}
		return readOnlyTaskBackend{read: owner}, nil
	}

	fixture.mustExecute("task", "create", "--repo", "alpha", "--type", "epic", "--title", "Consumer", "--description", "Plan", "--acceptance", "Done", "--blocked-by", "be-1", "--blocked-by", "be-1", "--blocked-by", "be-2")
	require.Len(t, consumer.creates, 1)
	assert.Equal(t, []string{"be-1", "be-2"}, consumer.creates[0].CrossRepositoryBlockingIDs)
	assert.Equal(t, []string{"be-1", "be-2"}, consumer.task("op-9").Relations.DependencyIDs)
	fixture.mustExecute("task", "edit", "op-9", "--remove-block", "be-2")
	fixture.mustExecute("task", "edit", "op-9", "--add-block", "be-1")
	assert.Equal(t, []string{"be-1"}, consumer.task("op-9").Relations.DependencyIDs)
	fixture.mustExecute("task", "edit", "op-9", "--add-block", "be-2")
	assert.Equal(t, []string{"be-2"}, consumer.updates[len(consumer.updates)-1].CrossRepositoryBlockingIDs)
	_, _, err := fixture.execute("task", "start", "op-9")
	require.ErrorContains(t, err, "blocking dependencies are not closed")
	assert.Empty(t, consumer.started)

	prerequisite.Status = taskmodel.StatusClosed
	owner.tasks[prerequisite.ID] = prerequisite
	fixture.mustExecute("task", "start", "op-9")
	assert.Equal(t, taskmodel.StatusInProgress, consumer.task("op-9").Status)
	assert.Zero(t, owner.mutationCount(), "activation and authoring only mutate the consumer")

	fixture.withRegisteredRepos(ownershipAuthoringRepo())
	fixture.mustExecute("task", "edit", "op-9", "--add-block", "be-1")
	assert.Equal(t, []string{"be-1", "be-2"}, consumer.task("op-9").Relations.DependencyIDs, "repeating a known reference needs no remote owner")
	fixture.mustExecute("task", "edit", "op-9", "--remove-block", "be-1", "--remove-block", "be-2", "--remove-block", "be-absent")
	require.NotEmpty(t, consumer.updates)
	assert.Equal(t, []string{"be-1", "be-2"}, consumer.updates[len(consumer.updates)-1].RemoveBlockingIDs, "do not ask the backend to remove a nonexistent relation")
	fixture.mustExecute("task", "edit", "op-9", "--remove-block", "be-1", "--remove-block", "be-2")
	assert.Empty(t, consumer.task("op-9").Relations.DependencyIDs)
}

func TestIntegrationWorkflowEpicStartRejectsUnavailableCrossRepositoryDependencies(t *testing.T) {
	errSourceUnavailable := errors.New("source unavailable")
	for _, tc := range []struct {
		name       string
		wantErr    string
		wantIs     error
		wantCauses []string
	}{
		{name: "active despite stale local row", wantErr: "blocking dependencies are not closed: be-1"},
		{name: "unsupported", wantErr: "blocking dependency be-1 must be a task or epic"},
		{name: "missing", wantErr: "cannot inspect blocking dependency", wantCauses: []string{"be-1", "beta", "was not found"}},
		{name: "unreadable", wantErr: "cannot inspect blocking dependency", wantIs: errSourceUnavailable},
		{name: "unknown", wantErr: "cannot inspect blocking dependency", wantIs: taskmodel.ErrUnknownTaskPrefix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			dependencyID := "be-1"
			epic := ownershipAuthoringEpic("op-epic", taskmodel.StatusOpen)
			epic.Relations.DependencyIDs = []string{dependencyID}
			// Consumer-supplied related rows must never be trusted for foreign references.
			epic.RelatedItems = []taskmodel.Task{ownershipAuthoringTask(dependencyID, "Stale closed", taskmodel.StatusClosed, taskmodel.IssueTypeTask)}
			consumer := newOwnershipAuthoringBackend(epic)
			owner := newOwnershipAuthoringBackend()
			switch tc.name {
			case "active despite stale local row":
				owner.tasks[dependencyID] = ownershipAuthoringTask(dependencyID, "Still running", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)
			case "unsupported":
				owner.tasks[dependencyID] = ownershipAuthoringTask(dependencyID, "Bug", taskmodel.StatusClosed, taskmodel.IssueTypeBug)
			}
			repos := []registry.Repo{ownershipAuthoringRepo(), crossRepositoryOwner()}
			if tc.name == "unknown" {
				repos = repos[:1]
			}
			fixture.withRegisteredRepos(repos...)
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				if source.Repository.ID == "alpha" {
					return consumer, nil
				}
				if tc.name == "unreadable" {
					return nil, errSourceUnavailable
				}
				return owner, nil
			}

			_, _, err := fixture.execute("task", "start", epic.ID)

			require.ErrorContains(t, err, tc.wantErr)
			if tc.wantIs != nil {
				assert.ErrorIs(t, err, tc.wantIs)
			}
			if len(tc.wantCauses) > 0 {
				causes := errorChainMessages(err)
				for _, want := range tc.wantCauses {
					assert.Contains(t, causes, want)
				}
			}
			assert.Zero(t, consumer.mutationCount())
			assert.Equal(t, taskmodel.StatusOpen, consumer.task(epic.ID).Status)
		})
	}
}

func TestIntegrationWorkflowTaskEditValidatesCrossRepositoryDependencyGraphBeforeMutation(t *testing.T) {
	errSourceUnavailable := errors.New("source unavailable")
	for _, tc := range []struct {
		name     string
		wantErrs []string
		wantIs   error
	}{
		{name: "valid"},
		{name: "cycle", wantErrs: []string{"dependency cycle"}},
		{name: "missing", wantErrs: []string{"ga-1", "gamma", "was not found"}},
		{name: "unreadable", wantErrs: []string{"ga-1", "gamma"}, wantIs: errSourceUnavailable},
		{name: "unknown", wantErrs: []string{"ga-1", "not registered"}, wantIs: taskmodel.ErrUnknownTaskPrefix},
		{name: "unsupported", wantErrs: []string{"be-1", "must be a task or epic"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			current := ownershipAuthoringTask("op-current", "Current plan", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
			consumer := newOwnershipAuthoringBackend(current)
			dep := ownershipAuthoringEpic("be-1", taskmodel.StatusOpen)
			dep.Relations.DependencyIDs = []string{"ga-1"}
			owner := newOwnershipAuthoringBackend(dep)
			transitive := newOwnershipAuthoringBackend(ownershipAuthoringTask("ga-1", "Transitive", taskmodel.StatusClosed, taskmodel.IssueTypeTask))
			repos := []registry.Repo{ownershipAuthoringRepo(), crossRepositoryOwner(), crossRepositoryTransitiveOwner()}
			switch tc.name {
			case "cycle":
				item := transitive.tasks["ga-1"]
				item.Relations.DependencyIDs = []string{"op-current"}
				transitive.tasks["ga-1"] = item
			case "missing":
				delete(transitive.tasks, "ga-1")
			case "unreadable":
				// Use a task prerequisite so the wait graph reads ga-1 directly rather than failing during epic child inventory.
				dep.IssueType = taskmodel.IssueTypeTask
				owner.tasks["be-1"] = dep
			case "unknown":
				repos = repos[:2]
			case "unsupported":
				owner.tasks["be-1"] = ownershipAuthoringTask("be-1", "Bug", taskmodel.StatusOpen, taskmodel.IssueTypeBug)
			}
			fixture.withRegisteredRepos(repos...)
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				switch source.Repository.ID {
				case "alpha":
					return consumer, nil
				case "beta":
					return owner, nil
				default:
					if tc.name == "unreadable" {
						return nil, errSourceUnavailable
					}
					return transitive, nil
				}
			}

			_, _, err := fixture.execute("task", "edit", "op-current", "--title", "Changed", "--add-block", "be-1")

			if tc.name == "valid" {
				require.NoError(t, err)
				require.Len(t, consumer.updates, 1)
				assert.Equal(t, []string{"be-1"}, consumer.updates[0].CrossRepositoryBlockingIDs)
				assert.Equal(t, "Changed", consumer.task("op-current").Title)
			} else {
				require.Error(t, err)
				if tc.wantIs != nil {
					assert.ErrorIs(t, err, tc.wantIs)
				}
				for _, want := range tc.wantErrs {
					assert.ErrorContains(t, err, want)
				}
				assert.Zero(t, consumer.mutationCount())
				assert.Equal(t, current, consumer.task("op-current"))
			}
			assert.Zero(t, owner.mutationCount())
			assert.Zero(t, transitive.mutationCount())
		})
	}
}

func TestIntegrationWorkflowOverlappingPrefixesResolveCommandsAndRelationshipsRegardlessOfRegistrationOrder(t *testing.T) {
	makeRepo := func(id, name, prefix string) registry.Repo {
		repo := aRegisteredRepo(id)
		repo.Name = name
		repo.BeadsPrefix = prefix
		return repo
	}
	lumaRepo := makeRepo("luma", "Luma", "luma")
	lumaCoreRepo := makeRepo("luma-core", "Luma Core", "luma-core")
	lumaCoreAPIRepo := makeRepo("luma-core-api", "Luma Core API", "luma-core-api")

	orders := []struct {
		name  string
		repos []registry.Repo
	}{
		{name: "short-first", repos: []registry.Repo{lumaRepo, lumaCoreRepo, lumaCoreAPIRepo}},
		{name: "long-first", repos: []registry.Repo{lumaCoreAPIRepo, lumaCoreRepo, lumaRepo}},
	}

	for _, order := range orders {
		t.Run(order.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			lumaBackend := newOwnershipAuthoringBackend(
				ownershipAuthoringTask("luma-d4e5f6", "Luma task", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
				ownershipAuthoringEpic("luma-epic", taskmodel.StatusOpen),
			)
			lumaCoreBackend := newOwnershipAuthoringBackend(
				ownershipAuthoringTask("luma-core-a1b2c3", "Core task", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
				ownershipAuthoringEpic("luma-core-epic", taskmodel.StatusOpen),
			)
			lumaCoreAPIBackend := newOwnershipAuthoringBackend(
				ownershipAuthoringTask("luma-core-api-b7c8d9", "API task", taskmodel.StatusClosed, taskmodel.IssueTypeTask),
				ownershipAuthoringEpic("luma-core-api-epic", taskmodel.StatusOpen),
			)
			backends := map[string]*ownershipAuthoringBackend{
				"luma":          lumaBackend,
				"luma-core":     lumaCoreBackend,
				"luma-core-api": lumaCoreAPIBackend,
			}
			fixture.withRegisteredRepos(order.repos...)
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				backend, ok := backends[source.Repository.ID]
				if !ok {
					return nil, errors.New("unexpected repository " + source.Repository.ID)
				}
				return backend, nil
			}

			for _, check := range []struct {
				id       string
				wantRepo string
			}{
				{id: "luma-d4e5f6", wantRepo: "Luma"},
				{id: "luma-core-a1b2c3", wantRepo: "Luma Core"},
				{id: "luma-core-api-b7c8d9", wantRepo: "Luma Core API"},
			} {
				stdout, _ := fixture.mustExecute("task", "show", check.id, "--json")
				var shown map[string]any
				require.NoError(t, json.Unmarshal([]byte(stdout), &shown))
				assert.Equal(t, check.id, shown["id"])
				assert.Equal(t, check.wantRepo, shown["repository_name"])
			}

			// Edit tasks across overlapping prefixes with cross-repository parents and blockers.
			fixture.mustExecute("task", "edit", "luma-core-a1b2c3", "--parent", "luma-core-api-epic", "--add-block", "luma-d4e5f6")
			coreTask := lumaCoreBackend.task("luma-core-a1b2c3")
			assert.Equal(t, "luma-core-api-epic", coreTask.Relations.ParentID)
			assert.Equal(t, []string{"luma-d4e5f6"}, coreTask.Relations.DependencyIDs)

			// Start an epic in luma-core blocked by a closed luma-core-api task and an open luma task.
			fixture.mustExecute("task", "edit", "luma-core-epic", "--add-block", "luma-core-api-b7c8d9", "--add-block", "luma-d4e5f6")
			_, _, err := fixture.execute("task", "start", "luma-core-epic")
			require.ErrorContains(t, err, "blocking dependencies are not closed")
			assert.Empty(t, lumaCoreBackend.started)
			assert.Equal(t, taskmodel.StatusOpen, lumaCoreBackend.task("luma-core-epic").Status)

			closedLumaTask := lumaBackend.task("luma-d4e5f6")
			closedLumaTask.Status = taskmodel.StatusClosed
			lumaBackend.tasks[closedLumaTask.ID] = closedLumaTask
			fixture.mustExecute("task", "start", "luma-core-epic")
			assert.Equal(t, taskmodel.StatusInProgress, lumaCoreBackend.task("luma-core-epic").Status)

			// Creating a task in luma-core with local longer-prefix parent and blocker keeps both local.
			lumaCoreBackend.createdID = "luma-core-local-child"
			fixture.mustExecute("task", "create", "--repo", "luma-core", "--title", "Core local child", "--description", "Desc", "--acceptance", "Done", "--parent", "luma-core-epic", "--blocked-by", "luma-core-a1b2c3")
			require.Len(t, lumaCoreBackend.creates, 1)
			assert.Equal(t, "luma-core-epic", lumaCoreBackend.creates[0].ParentID)
			assert.Equal(t, []string{"luma-core-a1b2c3"}, lumaCoreBackend.creates[0].BlockingIDs)
			assert.False(t, lumaCoreBackend.creates[0].CrossRepositoryParent)
			assert.Empty(t, lumaCoreBackend.creates[0].CrossRepositoryBlockingIDs)

			// Creating a task in luma-core with shorter-prefix parent and blocker records them as cross-repository.
			lumaCoreBackend.createdID = "luma-core-remote-child"
			fixture.mustExecute("task", "create", "--repo", "luma-core", "--title", "Core remote child", "--description", "Desc", "--acceptance", "Done", "--parent", "luma-epic", "--blocked-by", "luma-d4e5f6")
			require.Len(t, lumaCoreBackend.creates, 2)
			assert.Equal(t, "luma-epic", lumaCoreBackend.creates[1].ParentID)
			assert.Equal(t, []string{"luma-d4e5f6"}, lumaCoreBackend.creates[1].BlockingIDs)
			assert.True(t, lumaCoreBackend.creates[1].CrossRepositoryParent)
			assert.Equal(t, []string{"luma-d4e5f6"}, lumaCoreBackend.creates[1].CrossRepositoryBlockingIDs)

			// Shorter prefix task creation and editing remain accessible with longer-prefix references.
			lumaBackend.createdID = "luma-child"
			fixture.mustExecute("task", "create", "--repo", "luma", "--title", "Luma child", "--description", "Desc", "--acceptance", "Done", "--parent", "luma-core-epic", "--blocked-by", "luma-core-api-b7c8d9")
			require.Len(t, lumaBackend.creates, 1)
			assert.Equal(t, "luma-core-epic", lumaBackend.creates[0].ParentID)
			assert.Equal(t, []string{"luma-core-api-b7c8d9"}, lumaBackend.creates[0].BlockingIDs)
			assert.True(t, lumaBackend.creates[0].CrossRepositoryParent)
			assert.Equal(t, []string{"luma-core-api-b7c8d9"}, lumaBackend.creates[0].CrossRepositoryBlockingIDs)

			// Malformed and unknown task IDs retain actionable errors.
			_, _, err = fixture.execute("task", "show", "luma-core-")
			require.ErrorContains(t, err, "missing the task suffix")
			_, _, err = fixture.execute("task", "show", "other-123")
			require.ErrorContains(t, err, "not registered")
		})
	}
}
