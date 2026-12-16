//go:build integration

package cli_test

import (
	"context"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"
	"github.com/stretchr/testify/require"
)

// seedUnresolvedImplementation represents a checkpoint after source activation,
// child PID recording, and optionally the handoff. Orpheus stopped before it
// persisted an exit result, so the checkout may contain edits but no captured output.
func (f *taskWorkflowFixture) seedUnresolvedImplementation(taskID string, repo *memoryWorktreeRepo, repoRoot bool, handoff *agent.CompleteOptions) *memoryWorktree {
	f.t.Helper()
	ctx := context.Background()
	branch, dir := f.expectedTarget(taskID)
	git := repo
	opts := tasktarget.TaskWorktreeOptions{RepoID: "alpha", RepoPath: repo.root, DefaultBranch: "main", TaskID: taskID, Branch: branch, Paths: f.paths}
	if repoRoot {
		dir = repo.root
		_, err := preparation.SetupRepoRootTaskBranch(ctx, preparation.SetupOptions{TaskWorktreeOptions: opts}, git)
		require.NoError(f.t, err, "prepare the registered checkout")
	} else {
		_, err := preparation.SetupTaskWorktree(ctx, preparation.SetupOptions{TaskWorktreeOptions: opts}, git)
		require.NoError(f.t, err, "prepare the dedicated worktree")
	}
	baseline, err := preparation.PrepareBaseline(ctx, git, dir, branch, "refs/orpheus/fixture-baseline", nil)
	require.NoError(f.t, err)
	require.NoError(f.t, f.backend.MarkInProgress(ctx, taskID, branch, dir))
	f.configureImplementer("recorder", agent.Profile{Command: "unused-agent"})

	run, err := f.taskStore.SeedImplementation("alpha", taskID, implementation.Reservation{
		Context: &work.WorkContext{Directory: dir, TaskBranch: branch, CheckpointRef: baseline.RetainedRef,
			Baseline: work.CodeIdentity{Commit: baseline.Commit, Tree: baseline.Tree}},
		Agent: "recorder", Profile: "recorder", Interactive: true, SupervisorPID: 100,
	})
	require.NoError(f.t, err)
	_, err = seedFixtureChildPID(f.taskStore, "alpha", taskID, run.Attempt, 101)
	require.NoError(f.t, err)
	if handoff != nil {
		_, err = seedFixtureHandoff(f.taskStore, "alpha", taskID, run.Attempt, taskstate.CompleteRunOptions{
			CommitSubject: handoff.CommitSubject, CommitBody: handoff.CommitBody,
			PRDescription: handoff.PRDescription, TechnicalExplanation: handoff.TechnicalExplanation,
		})
		require.NoError(f.t, err)
	}
	checkout, err := repo.checkout(dir)
	require.NoError(f.t, err)
	return checkout
}
