package task_test

import (
	"context"

	"github.com/hea3ven/orpheus/internal/task"
)

type fakeUpdateBackend struct {
	tasks     map[string]task.Task
	getErrors map[string]error
	updated   bool
	opts      task.UpdateOptions
	updateErr error
}

func (b *fakeUpdateBackend) Get(_ context.Context, id string) (task.Task, error) {
	if err := b.getErrors[id]; err != nil {
		return task.Task{}, err
	}
	item, ok := b.tasks[id]
	if !ok {
		return task.Task{}, task.ErrNotFound
	}
	return item, nil
}

func (b *fakeUpdateBackend) List(context.Context) ([]task.Task, error) {
	items := make([]task.Task, 0, len(b.tasks))
	for _, item := range b.tasks {
		items = append(items, item.Clone())
	}
	return items, nil
}

func (b *fakeUpdateBackend) Update(_ context.Context, opts task.UpdateOptions) (task.Task, error) {
	b.updated = true
	b.opts = opts
	return b.tasks[opts.ID], b.updateErr
}

type failingReadBackend struct {
	err error
}

func (b failingReadBackend) Get(context.Context, string) (task.Task, error) {
	return task.Task{}, b.err
}

func (b failingReadBackend) List(context.Context) ([]task.Task, error) {
	return nil, b.err
}

type memoryReadBackend struct {
	tasks []task.Task
}

func (b *memoryReadBackend) Get(_ context.Context, id string) (task.Task, error) {
	for _, candidate := range b.tasks {
		if candidate.ID == id {
			return candidate.Clone(), nil
		}
	}
	return task.Task{}, task.ErrNotFound
}

func (b *memoryReadBackend) List(context.Context) ([]task.Task, error) {
	clone := make([]task.Task, len(b.tasks))
	for i, item := range b.tasks {
		clone[i] = item.Clone()
	}
	return clone, nil
}

func createTestSource(id, prefix, path string) task.RepositorySource {
	return task.RepositorySource{Repository: task.Repository{ID: id, Name: id, TaskIDPrefix: prefix, Path: path}, BackendDir: path}
}

func updateService(source task.RepositorySource, backend *fakeUpdateBackend) task.UpdateService {
	return task.UpdateService{
		Sources:        []task.RepositorySource{source},
		BackendFactory: func(task.RepositorySource) (task.UpdateBackend, error) { return backend, nil },
	}
}

func updateBackendWithCurrent() *fakeUpdateBackend {
	return &fakeUpdateBackend{tasks: map[string]task.Task{
		"op-current": {
			ID: "op-current", Title: "Current plan", Description: "Current description", AcceptanceCriteria: "Current acceptance",
			IssueType: task.IssueTypeTask, Status: task.StatusOpen,
		},
	}}
}

func stringPtr(value string) *string { return &value }
