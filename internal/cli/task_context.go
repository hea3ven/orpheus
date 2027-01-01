package cli

import (
	"github.com/hea3ven/orpheus/internal/registry"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
)

// taskContext holds stable repository registration and source projections for
// one CLI operation. Inventory aggregators are constructed only when projecting
// task snapshots.
type taskContext struct {
	Registry registry.Registry
	Sources  []taskmodel.RepositorySource
}

func loadTaskContextFromInvocation(deps *invocationDependencies) (taskContext, error) {
	registryCtx, err := loadRegistryContextFromInvocation(deps)
	if err != nil {
		return taskContext{}, err
	}

	sources, err := registryCtx.Store.TaskRepositorySources(registryCtx.Registry)
	if err != nil {
		return taskContext{}, err
	}
	return taskContext{
		Registry: registryCtx.Registry,
		Sources:  sources,
	}, nil
}

func (c taskContext) aggregator(deps *invocationDependencies) (taskmodel.Aggregator, error) {
	return newTaskAggregator(deps, c.Sources)
}

func (c taskContext) resolveTarget(taskID string) (resolvedTaskRunContext, error) {
	resolved, err := taskmodel.ResolveTaskSource(c.Sources, taskID)
	if err != nil {
		return resolvedTaskRunContext{}, err
	}
	repo, err := registeredRepoForSource(c.Registry, resolved.Source.Repository.ID)
	if err != nil {
		return resolvedTaskRunContext{}, err
	}
	return resolvedTaskRunContext{
		TaskContext:    c,
		Resolved:       resolved,
		RegisteredRepo: repo,
	}, nil
}

// loadTaskListAggregatorFromInvocation resolves an optional repository filter
// before projecting task inventory, so excluded repositories never reach the
// inventory. Referenced repositories remain available for targeted reads.
func loadTaskListAggregatorFromInvocation(deps *invocationDependencies, repository string) (taskmodel.Aggregator, error) {
	registryCtx, err := loadRegistryContextFromInvocation(deps)
	if err != nil {
		return taskmodel.Aggregator{}, err
	}
	if repository == "" {
		sources, err := registryCtx.Store.TaskRepositorySources(registryCtx.Registry)
		if err != nil {
			return taskmodel.Aggregator{}, err
		}
		return newTaskAggregator(deps, sources)
	}

	repo, err := registryCtx.Registry.Resolve(repository)
	if err != nil {
		return taskmodel.Aggregator{}, err
	}
	allSources, err := registryCtx.Store.TaskRepositorySources(registryCtx.Registry)
	if err != nil {
		return taskmodel.Aggregator{}, err
	}
	selected := make([]taskmodel.RepositorySource, 0, 1)
	for _, source := range allSources {
		if source.Repository.ID == repo.ID {
			selected = append(selected, source)
			break
		}
	}
	aggregator, err := newTaskAggregator(deps, selected)
	if err != nil {
		return taskmodel.Aggregator{}, err
	}
	return aggregator.WithReferenceSources(allSources), nil
}

func newTaskAggregator(
	deps *invocationDependencies,
	sources []taskmodel.RepositorySource,
) (taskmodel.Aggregator, error) {
	return taskmodel.NewAggregatorWithLogger(sources, deps.adapters.TaskBackendFactory, deps.logger, deps.paths)
}
