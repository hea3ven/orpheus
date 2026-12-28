//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hea3ven/orpheus/internal/cli"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowDoctorReportsPendingThenAttemptsCleanupAndPreservesRefusedAndLockedWorktrees(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	opts := &fixture.options
	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha Repo", "op")
	paths := fixture.paths
	store := taskstate.NewStore(paths)
	git := &doctorWorktrees{states: map[string]tasktarget.ClosedTaskWorktreeInspection{}, failures: map[string]string{}}
	opts.Dependencies.CleanupGit = git
	opts.Dependencies.DoctorEffects.WorktreeExists = func(path string) bool {
		switch git.states[path].Outcome {
		case tasktarget.ClosedTaskWorktreeAbsent, tasktarget.ClosedTaskWorktreeFailed:
			return false
		default:
			return true
		}
	}
	var tasks []taskmodel.Task
	for _, id := range []string{"op-doctor-worktree", "op-doctor-locked"} {
		path, err := paths.DataPath("repos/alpha/worktrees/" + id)
		require.NoError(t, err)
		snapshot := readerDeliveredHistory(t, "alpha", id, path, "orpheus/"+id, workflowTime("2026-07-07T10:00:00Z"))
		at := workflowTime("2026-07-07T10:30:00Z")
		snapshot.Workflows[0].LastPhase().(*workmodel.ExternalReviewPhase).Outcome = &workmodel.PROutcome{State: workmodel.PRMerged, ObservedAt: at}
		snapshot.Workflows[0].Phases = append(snapshot.Workflows[0].Phases, &workmodel.FinalizationPhase{ClosureIntentAt: &at, Closure: &workmodel.TaskClosure{At: at, Reason: taskstate.CloseReasonPRMerged}})
		saveReaderHistory(t, fixture, snapshot)

		tasks = append(tasks, taskmodel.Task{ID: id, Title: id, Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask, Metadata: taskmodel.Metadata{taskmodel.MetadataBranch: "orpheus/" + id, taskmodel.MetadataWorktree: path}})
		git.states[path] = tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: path}
	}
	const historicalID = "op-doctor-before-cutover"
	historicalPath, err := paths.DataPath("repos/alpha/worktrees/" + historicalID)
	require.NoError(t, err)
	history := readerDeliveredHistory(t, "alpha", historicalID, historicalPath, "orpheus/"+historicalID, workflowTime("2026-07-07T10:00:00Z"))
	workflow := &history.Workflows[0]
	closedAt := workflowTime("2026-07-07T10:30:00Z")
	workflow.LastPhase().(*workmodel.ExternalReviewPhase).Outcome = &workmodel.PROutcome{State: workmodel.PRMerged, ObservedAt: closedAt}
	workflow.Phases = append(workflow.Phases, &workmodel.FinalizationPhase{ClosureIntentAt: &closedAt, Closure: &workmodel.TaskClosure{At: closedAt, Reason: taskstate.CloseReasonPRMerged}})
	seedPreThreadHistory(t, fixture, history)
	git.states[historicalPath] = tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: historicalPath}
	worktree := tasks[0].Metadata[taskmodel.MetadataWorktree]
	locked := tasks[1].Metadata[taskmodel.MetadataWorktree]
	git.states[locked] = tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeUnsafe, Worktree: locked, Reason: "locked by operator"}
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: tasks}})
	lockedBefore, err := store.Load("alpha", tasks[1].ID)
	require.NoError(t, err)

	git.failures[worktree] = "fatal: contains modified or untracked files"
	output, stderr := fixture.mustExecute("doctor")
	assert.Empty(t, stderr)
	for _, want := range []string{"Closed-task worktree cleanup", "cleanup_pending", "orpheus doctor --fix", worktree, "unsafe", locked, "locked"} {
		assert.Contains(t, output, want)
	}
	assert.NotContains(t, output, "modified or untracked")
	assert.Empty(t, git.attempted)
	lockedAfter, err := store.Load("alpha", tasks[1].ID)
	require.NoError(t, err)
	assert.Equal(t, lockedBefore, lockedAfter)
	before, err := store.Load("alpha", tasks[0].ID)
	require.NoError(t, err)

	synctest.Test(t, func(t *testing.T) {
		holdMutationLock(t, paths)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		command := cli.NewRootCommandWithOptions(*opts)
		command.SetContext(ctx)
		start := time.Now()
		time.AfterFunc(time.Millisecond, cancel)
		_, _, err := executeRootCommand(command, "doctor", "--fix")
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, time.Millisecond, time.Since(start), "cancellation must interrupt the cleanup lock wait")
		assert.Empty(t, git.attempted)
	})

	output, stderr = fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assert.Contains(t, output, "failed")
	assert.Contains(t, output, git.failures[worktree])
	assert.Equal(t, []string{worktree}, git.attempted)
	assert.Empty(t, git.removed)
	after, err := store.Load("alpha", tasks[0].ID)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	lockedAfter, err = store.Load("alpha", tasks[1].ID)
	require.NoError(t, err)
	assert.Equal(t, lockedBefore, lockedAfter)

	delete(git.failures, worktree)
	// The directory was removed manually, but Git still registers it.
	git.states[worktree] = tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeFailed, Worktree: worktree, Reason: "Git still registers the absent deterministic worktree"}
	output, _ = fixture.mustExecute("doctor")
	assert.Contains(t, output, "failed")
	assert.Contains(t, output, "Git still registers the absent deterministic worktree")
	assert.Contains(t, output, worktree)
	assert.Empty(t, git.removed)
	assert.Equal(t, []string{worktree}, git.attempted)

	git.states[worktree] = tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: worktree}
	output, stderr = fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assert.Contains(t, output, "removed")
	assert.Equal(t, []string{worktree, worktree}, git.attempted)
	assert.Equal(t, []string{worktree}, git.removed)
	assert.Equal(t, tasktarget.ClosedTaskWorktreeUnsafe, git.states[locked].Outcome)
	lockedAfter, err = store.Load("alpha", tasks[1].ID)
	require.NoError(t, err)
	assert.Equal(t, lockedBefore, lockedAfter)

	git.states[locked] = tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: locked}
	output, stderr = fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assert.Contains(t, output, "removed")
	assert.Equal(t, []string{worktree, locked}, git.removed)
	output, stderr = fixture.mustExecute("doctor")
	assert.Empty(t, stderr)
	assert.Contains(t, output, "No lingering closed-task worktrees found.")
	assert.NotContains(t, output, "already_absent")
	completedStates := make(map[string]taskstate.TaskState)
	for _, item := range tasks {
		loaded, err := store.Load("alpha", item.ID)
		require.NoError(t, err)
		assert.Equal(t, taskstate.EventWorktreeRemoved, loaded.Events[len(loaded.Events)-1].Type)
		completedStates[item.ID] = loaded
	}

	opts.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		return nil, errors.New("task source unavailable")
	}
	output, stderr = fixture.mustExecute("doctor", "--fix")
	assert.Empty(t, stderr)
	assert.Contains(t, output, "No lingering closed-task worktrees found.")
	assert.Equal(t, []string{worktree, worktree, locked}, git.attempted)
	assert.Equal(t, []string{worktree, locked}, git.removed)
	assert.NotContains(t, git.attempted, historicalPath)
	for _, item := range tasks {
		loaded, err := store.Load("alpha", item.ID)
		require.NoError(t, err)
		assert.Equal(t, completedStates[item.ID], loaded, "repeated cleanup must not append audit events")
	}
}

func TestIntegrationWorkflowDoctorRefusesWorktreeCleanupWhenMetadataIsInvalidOrDisagreesWithState(t *testing.T) {
	const id = "op-mismatch"
	for _, tc := range []struct {
		name       string
		metadata   func(repo, worktree string) taskmodel.Metadata
		wantReason string
	}{
		{
			name: "metadata does not identify an Orpheus target",
			metadata: func(_, worktree string) taskmodel.Metadata {
				return taskmodel.Metadata{taskmodel.MetadataBranch: "foreign", taskmodel.MetadataWorktree: worktree}
			},
			wantReason: "task metadata does not identify an Orpheus target",
		},
		{
			name: "metadata target disagrees with task state",
			metadata: func(repo, _ string) taskmodel.Metadata {
				return taskmodel.Metadata{taskmodel.MetadataBranch: "orpheus/" + id, taskmodel.MetadataWorktree: repo}
			},
			wantReason: "task metadata and task state do not both identify the deterministic dedicated worktree",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha Repo", "op")
			paths := fixture.paths
			store := taskstate.NewStore(paths)
			git := &doctorWorktrees{states: map[string]tasktarget.ClosedTaskWorktreeInspection{}, failures: map[string]string{}}
			fixture.options.Dependencies.CleanupGit = git
			fixture.options.Dependencies.DoctorEffects.WorktreeExists = func(string) bool { return true }

			worktree, err := paths.DataPath("repos/alpha/worktrees/" + id)
			require.NoError(t, err)
			snapshot := readerDeliveredHistory(t, "alpha", id, worktree, "orpheus/"+id, workflowTime("2026-07-07T10:00:00Z"))
			at := workflowTime("2026-07-07T10:30:00Z")
			snapshot.Workflows[0].LastPhase().(*workmodel.ExternalReviewPhase).Outcome = &workmodel.PROutcome{State: workmodel.PRMerged, ObservedAt: at}
			snapshot.Workflows[0].Phases = append(snapshot.Workflows[0].Phases, &workmodel.FinalizationPhase{ClosureIntentAt: &at, Closure: &workmodel.TaskClosure{At: at, Reason: taskstate.CloseReasonPRMerged}})
			saveReaderHistory(t, fixture, snapshot)
			before, err := store.Load("alpha", id)
			require.NoError(t, err)

			git.states[worktree] = tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: worktree}
			mismatched := taskmodel.Task{
				ID: id, Title: id, Status: taskmodel.StatusClosed, IssueType: taskmodel.IssueTypeTask,
				Metadata: tc.metadata(repo, worktree),
			}
			withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{mismatched}}})

			output, stderr := fixture.mustExecute("doctor", "--fix")
			assert.Empty(t, stderr)
			assert.Contains(t, output, "unsafe")
			assert.Contains(t, output, tc.wantReason)
			assert.Zero(t, git.inspected, "refused cleanup must not inspect Git")
			assert.Empty(t, git.attempted, "refused cleanup must not attempt worktree removal")
			after, err := store.Load("alpha", id)
			require.NoError(t, err)
			assert.Equal(t, before, after, "refused cleanup must leave persisted state unchanged")
		})
	}
}

type doctorWorktrees struct {
	cleanupIdentity
	states    map[string]tasktarget.ClosedTaskWorktreeInspection
	removed   []string
	attempted []string
	inspected int
	failures  map[string]string
}

type cleanupIdentity struct{}

func (cleanupIdentity) WorktreeRoot(_ context.Context, dir string) (string, error) { return dir, nil }
func (cleanupIdentity) CommonDir(context.Context, string) (string, error) {
	return "/fixture/common", nil
}

func (cleanupIdentity) CurrentBranch(_ context.Context, dir string) (string, error) {
	return "orpheus/" + filepath.Base(dir), nil
}

func (g *doctorWorktrees) WorktreeRoot(ctx context.Context, dir string) (string, error) {
	g.inspected++
	return g.cleanupIdentity.WorktreeRoot(ctx, dir)
}

func (g *doctorWorktrees) CommonDir(ctx context.Context, dir string) (string, error) {
	g.inspected++
	return g.cleanupIdentity.CommonDir(ctx, dir)
}

func (g *doctorWorktrees) CurrentBranch(ctx context.Context, dir string) (string, error) {
	g.inspected++
	return g.cleanupIdentity.CurrentBranch(ctx, dir)
}

func (g *doctorWorktrees) PathMode(path string) (fs.FileMode, error) {
	g.inspected++
	if outcome := g.states[path].Outcome; outcome != tasktarget.ClosedTaskWorktreeEligible && outcome != tasktarget.ClosedTaskWorktreeUnsafe {
		return 0, fs.ErrNotExist
	}
	return fs.ModeDir, nil
}

func (g *doctorWorktrees) Worktrees(context.Context, string) ([]gitmeta.Worktree, error) {
	g.inspected++
	var result []gitmeta.Worktree
	for path, st := range g.states {
		if st.Outcome != tasktarget.ClosedTaskWorktreeAbsent {
			result = append(result, gitmeta.Worktree{Path: path, Locked: st.Outcome == tasktarget.ClosedTaskWorktreeUnsafe, LockReason: st.Reason})
		}
	}
	return result, nil
}

func (g *doctorWorktrees) RemoveWorktree(_ context.Context, _, path string) error {
	g.attempted = append(g.attempted, path)
	if reason := g.failures[path]; reason != "" {
		return errors.New(reason)
	}
	g.removed = append(g.removed, path)
	g.states[path] = tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeAbsent, Worktree: path}
	return nil
}
