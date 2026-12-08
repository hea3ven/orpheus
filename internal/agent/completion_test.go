package agent_test

import (
	"context"
	"errors"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"sync"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeGitState struct {
	branch string
	err    error
}

func (g fakeGitState) CurrentBranch(context.Context, string) (string, error) {
	return g.branch, g.err
}

func TestChildPIDPersistenceAndImmediateCompletionPreserveBothFacts(t *testing.T) {
	must := require.New(t)
	fixture := newActiveContextFixture(t, "op-main")
	taskItem := mainTask("op-main", fixture.repoPath)
	run, err := fixture.store.SeedImplementation("alpha", "op-main", implementation.Reservation{Context: &workmodel.WorkContext{Directory: fixture.repoPath, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Agent: "recorder", Branch: "main", Worktree: fixture.repoPath, SupervisorPID: 123,
	})
	must.NoError(err)
	completion := agent.CompletionService{
		Paths:    fixture.paths,
		Resolver: fixture.resolver(taskItem, mainEnv("op-main", fixture.repoPath), fixture.repoPath),
		RunStore: fixture.store,
		Git:      fakeGitState{branch: "main"},
	}
	runner := phaseexec.Runner{Store: workstate.NewStore(fixture.paths), Paths: fixture.paths, RepositoryID: "alpha", TaskID: "op-main"}

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		<-start
		errs <- implementation.RecordChildPID(runner, run.Address, 456)
	}()
	go func() {
		defer wait.Done()
		<-start
		_, completeErr := completion.Complete(context.Background(), agent.CompleteOptions{
			CommitSubject:        "Implemented main completion",
			CommitBody:           "Recorded local review completion data.",
			PRDescription:        "Detailed PR body.",
			TechnicalExplanation: "Technical explanation.",
		})
		errs <- completeErr
	}()
	close(start)
	wait.Wait()
	close(errs)
	for concurrentErr := range errs {
		must.NoError(concurrentErr)
	}

	latest, ok, err := fixture.store.LatestRun("alpha", "op-main")
	must.NoError(err)
	must.True(ok)
	must.Equal(456, latest.Execution.ChildPID)
	must.NotNil(latest.Completion)
}

func TestCompletionServiceCancelsWhileMutationLockIsHeld(t *testing.T) {
	fixture := newActiveContextFixture(t, "op-main")
	completion := agent.CompletionService{Paths: fixture.paths, RunStore: fixture.store, Resolver: agent.ActiveContextResolver{RunStore: fixture.store}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := state.WithGlobalMutationLock(fixture.paths, "hold completion lock", func() error {
		_, err := completion.Complete(ctx, agent.CompleteOptions{})
		return err
	})

	require.ErrorIs(t, err, context.Canceled)
}

func TestCompletionServiceGitInspectionFailureDoesNotWriteCompletion(t *testing.T) {
	cause := errors.New("Git inspection unavailable")
	fixture := newActiveContextFixture(t, "op-main")
	_, err := fixture.store.SeedImplementation("alpha", "op-main", implementation.Reservation{Context: &workmodel.WorkContext{Directory: fixture.repoPath, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Branch: "main", Worktree: fixture.repoPath})
	require.NoError(t, err)
	service := agent.CompletionService{
		Paths: fixture.paths, Resolver: fixture.resolver(mainTask("op-main", fixture.repoPath), mainEnv("op-main", fixture.repoPath), fixture.repoPath),
		RunStore: fixture.store, Git: fakeGitState{err: cause},
	}

	_, err = service.Complete(t.Context(), agent.CompleteOptions{CommitSubject: "Done", CommitBody: "Details", PRDescription: "PR body", TechnicalExplanation: "Rationale"})

	require.ErrorIs(t, err, cause)
	require.ErrorContains(t, err, "inspect current Git branch")
	latest, ok, err := fixture.store.LatestRun("alpha", "op-main")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Nil(t, latest.Completion)
	assert.Equal(t, taskstate.RunStatusRunning, latest.Status)
}

func mainTask(taskID string, repoPath string) taskmodel.Task {
	return taskmodel.Task{
		ID:     taskID,
		Title:  "Main target",
		Status: taskmodel.StatusInProgress,
		Metadata: taskmodel.Metadata{
			taskmodel.MetadataBranch:   "main",
			taskmodel.MetadataWorktree: repoPath,
		},
	}
}

func mainEnv(taskID string, repoPath string) map[string]string {
	return map[string]string{
		"ORPHEUS_REPO_ID":  "alpha",
		"ORPHEUS_TASK_ID":  taskID,
		"ORPHEUS_WORKTREE": repoPath,
		"ORPHEUS_BRANCH":   "main",
	}
}
