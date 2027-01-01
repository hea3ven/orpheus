//go:build adapter

package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/stretchr/testify/require"
)

type completionFakeGit struct {
	branch string
}

func (g completionFakeGit) CurrentBranch(context.Context, string) (string, error) {
	return g.branch, nil
}

type completionFakeBackend struct {
	task taskmodel.Task
}

func (b completionFakeBackend) Get(context.Context, string) (taskmodel.Task, error) {
	return b.task, nil
}

func (b completionFakeBackend) List(context.Context) ([]taskmodel.Task, error) {
	return []taskmodel.Task{b.task}, nil
}

func TestIntegrationAdapterContractChildPIDPersistenceAndImmediateCompletionPreserveBothFacts(t *testing.T) {
	must := require.New(t)
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(
		filepath.Join(root, "config", state.AppName),
		filepath.Join(root, "data", state.AppName),
	)
	must.NoError(err)
	repoPath := filepath.Join(root, "repo")
	must.NoError(os.MkdirAll(repoPath, 0o755))
	repo := registry.Repo{
		ID:            "alpha",
		Name:          "Alpha Repo",
		Path:          repoPath,
		DefaultBranch: "main",
		BeadsMode:     registry.BeadsModeLocal,
		BeadsPrefix:   "op",
	}
	source := taskmodel.RepositorySource{
		Repository: taskmodel.Repository{
			ID:            repo.ID,
			Name:          repo.Name,
			TaskIDPrefix:  repo.BeadsPrefix,
			Path:          repo.Path,
			DefaultBranch: repo.DefaultBranch,
		},
		BackendDir: repo.Path,
	}
	fixtureStore := workfixture.NewStore(paths)
	taskItem := taskmodel.Task{
		ID:     "op-main",
		Title:  "Main target",
		Status: taskmodel.StatusInProgress,
		Metadata: taskmodel.Metadata{
			taskmodel.MetadataBranch:   "main",
			taskmodel.MetadataWorktree: repoPath,
		},
	}
	run, err := fixtureStore.SeedImplementation("alpha", "op-main", implementation.Reservation{
		Context: &workmodel.WorkContext{
			Directory:     repoPath,
			TaskBranch:    "main",
			CheckpointRef: "refs/orpheus/fixture-baseline",
			Baseline:      workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"},
		},
		Agent: "recorder", Branch: "main", Worktree: repoPath, SupervisorPID: 123,
	})
	must.NoError(err)
	store := taskstate.NewStore(paths)
	parent, err := store.Workflows.Acquire(t.Context(), "alpha", "op-main", "task run")
	must.NoError(err)
	child := make(chan error, 1)
	go func() {
		child <- store.WithOwnership(t.Context(), "alpha", "op-main", "agent done", func(owned taskstate.Store) error {
			completion := agent.CompletionService{
				Resolver: agent.ActiveContextResolver{
					Paths:    paths,
					Registry: registry.Registry{Repos: []registry.Repo{repo}},
					Sources:  []taskmodel.RepositorySource{source},
					BackendFactory: func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
						return completionFakeBackend{task: taskItem}, nil
					},
					Store: owned,
					Env: map[string]string{
						"ORPHEUS_WORKFLOW": "0",
						"ORPHEUS_PHASE":    "1",
						"ORPHEUS_REPO_ID":  "alpha",
						"ORPHEUS_TASK_ID":  "op-main",
						"ORPHEUS_WORKTREE": repoPath,
						"ORPHEUS_BRANCH":   "main",
					},
					CWD: repoPath,
				},
				RunStore: implementation.CompletionRecorder{Paths: paths, Store: owned.Workflows},
				Git:      completionFakeGit{branch: "main"},
			}
			_, err := completion.Complete(t.Context(), agent.CompleteOptions{
				CommitSubject:        "Implemented main completion",
				CommitBody:           "Recorded local review completion data.",
				PRDescription:        "Detailed PR body.",
				TechnicalExplanation: "Technical explanation.",
			})
			return err
		})
	}()
	runner := phaseexec.Runner{Store: parent, Paths: paths, RepositoryID: "alpha", TaskID: "op-main"}
	pidErr := implementation.RecordChildPID(runner, run.Address, 456)
	must.NoError(parent.Close())
	must.NoError(pidErr)
	must.NoError(<-child)

	latest, ok, err := fixtureStore.LatestRun("alpha", "op-main")
	must.NoError(err)
	must.True(ok)
	must.Equal(456, latest.Execution.ChildPID)
	must.NotNil(latest.Completion)
}
