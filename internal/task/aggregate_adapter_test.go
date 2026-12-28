//go:build adapter

package task_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestIntegrationAdapterContractAggregatorSerializesSymlinkedWorkspaces(t *testing.T) {
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)

	workspace := testutil.CanonicalTempDir(t)
	alias := filepath.Join(testutil.CanonicalTempDir(t), "workspace-alias")
	require.NoError(t, os.Symlink(workspace, alias))

	repos := []task.RepositorySource{
		{Repository: task.Repository{ID: "alpha"}, BackendDir: workspace},
		{Repository: task.Repository{ID: "beta"}, BackendDir: alias},
		{Repository: task.Repository{ID: "independent"}, BackendDir: testutil.CanonicalTempDir(t)},
	}
	tracker := &adapterBoundedReadTracker{started: make(chan struct{}, 2), release: make(chan struct{})}
	independent := make(chan struct{}, 1)
	var release sync.Once
	unblock := func() { release.Do(func() { close(tracker.release) }) }
	t.Cleanup(unblock)

	aggregator, err := task.NewAggregatorWithLogger(repos, func(source task.RepositorySource) (task.ReadBackend, error) {
		if source.Repository.ID == "independent" {
			return adapterTrackedReadBackend{id: source.Repository.ID, tracker: &adapterConcurrentReadTracker{}, started: independent}, nil
		}
		return adapterTrackedReadBackend{id: source.Repository.ID, tracker: &tracker.adapterConcurrentReadTracker, started: tracker.started, release: tracker.release}, nil
	}, nil, paths)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan task.SnapshotResult, 1)
	go func() { result <- aggregator.Snapshot(ctx) }()

	for _, signal := range []<-chan struct{}{tracker.started, independent} {
		select {
		case <-signal:
		case <-ctx.Done():
			t.Fatal("readers did not start before deadline")
		}
	}
	select {
	case <-tracker.started:
		t.Error("both symlink aliases entered the same workspace concurrently")
	case <-time.After(100 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal("workspace serialization deadline exceeded")
	}
	unblock()
	select {
	case got := <-result:
		if got.HasFailures() || len(got.Repositories) != 3 {
			t.Fatalf("snapshot = %#v", got)
		}
	case <-ctx.Done():
		t.Fatal("serialized readers did not finish")
	}
	if maximum := tracker.max.Load(); maximum != 1 {
		t.Fatalf("maximum simultaneous alias reads = %d, want 1", maximum)
	}
}

type adapterConcurrentReadTracker struct {
	active atomic.Int32
	max    atomic.Int32
}

type adapterBoundedReadTracker struct {
	adapterConcurrentReadTracker
	started chan struct{}
	release chan struct{}
}

type adapterTrackedReadBackend struct {
	id      string
	tracker *adapterConcurrentReadTracker
	started chan<- struct{}
	release <-chan struct{}
}

func (b adapterTrackedReadBackend) Get(context.Context, string) (task.Task, error) {
	return task.Task{}, task.ErrNotFound
}

func (b adapterTrackedReadBackend) List(ctx context.Context) ([]task.Task, error) {
	active := b.tracker.active.Add(1)
	defer b.tracker.active.Add(-1)
	for {
		maximum := b.tracker.max.Load()
		if active <= maximum || b.tracker.max.CompareAndSwap(maximum, active) {
			break
		}
	}
	if b.started != nil {
		b.started <- struct{}{}
	}
	if b.release != nil {
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []task.Task{{ID: b.id + "-1", IssueType: task.IssueTypeTask}}, nil
}
