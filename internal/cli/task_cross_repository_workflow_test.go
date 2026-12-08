//go:build integration

package cli_test

import (
	"context"
	"errors"
	"testing"

	"github.com/hea3ven/orpheus/internal/registry"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type crossRepositoryReadBackend struct {
	*memoryTaskBackend
	getError error
}

func (b crossRepositoryReadBackend) Get(ctx context.Context, id string) (taskmodel.Task, error) {
	if b.getError != nil {
		return taskmodel.Task{}, b.getError
	}
	return b.memoryTaskBackend.Get(ctx, id)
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
		return owner, nil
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
	for _, scenario := range []string{"missing", "unreadable", "unknown", "ambiguous"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			dependencyID := "be-1"
			if scenario == "ambiguous" {
				dependencyID = "be-long-1"
			}
			epic := ownershipAuthoringEpic("op-epic", taskmodel.StatusOpen)
			epic.Relations.DependencyIDs = []string{dependencyID}
			consumer := newOwnershipAuthoringBackend(epic)
			owner := newOwnershipAuthoringBackend()
			repos := []registry.Repo{ownershipAuthoringRepo(), crossRepositoryOwner()}
			if scenario == "unknown" {
				repos = repos[:1]
			}
			if scenario == "ambiguous" {
				other := aRegisteredRepo("gamma")
				other.BeadsPrefix = "be-long"
				repos = append(repos, other)
			}
			fixture.withRegisteredRepos(repos...)
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				if source.Repository.ID == "alpha" {
					return consumer, nil
				}
				if scenario == "unreadable" {
					return nil, errors.New("source unavailable")
				}
				return owner, nil
			}

			_, _, err := fixture.execute("task", "start", epic.ID)

			require.ErrorContains(t, err, "cannot inspect blocking dependency")
			assert.Zero(t, consumer.mutationCount())
			assert.Equal(t, taskmodel.StatusOpen, consumer.task(epic.ID).Status)
		})
	}
}
