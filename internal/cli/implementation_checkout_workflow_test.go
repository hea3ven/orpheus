//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/workflow"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunPreservesRecordedCheckoutAndBaselineAcrossRetries(t *testing.T) {
	for _, mode := range []string{"worktree", "repo-root"} {
		t.Run(mode, func(t *testing.T) {
			const file = "filters.conf"
			fixture := newCommandWorkflow(t).withTaskRunner()
			fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
			const title = "Search filters"
			taskID := fixture.createOpenTask(title, "--external-ref", "PROJ 7")
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{file: "all\n"})
			_, dir := fixture.expectedTarget(taskID)
			const branch = "feature/PROJ-7/Search-filters"
			fixture.mustExecute("repo", "config", "set", "alpha", "branch-template", "feature/{{external_ref}}/{{task_title}}")
			baseline := repo.advanceOriginMain("Advance before task preparation")
			if mode == "repo-root" {
				dir = taskWorkflowRepoRoot
				fixture.mustExecute("task", "start", "--repo-root", taskID)
			}
			fixture.withAgentExitingWithoutCompletion(2)
			fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "default-impl"}, map[string]agent.Profile{
				"default-impl":  {Command: "default-agent", Args: []string{"default", "{{prompt}}"}},
				"recovery-impl": {Command: "recovery-agent", Args: []string{"recovery", "{{prompt}}"}},
			})

			// Interrupt preparation after task-source activation and before persisting WorkContext.
			persistErr := errors.New("simulated context persistence failure")
			failNextEstablish := true
			require.NoError(t, state.SetMemoryDataWriteError(fixture.paths, func(_ string, data []byte) error {
				if failNextEstablish && bytes.Contains(data, []byte("kind: preparation")) {
					failNextEstablish = false
					return persistErr
				}
				return nil
			}))

			_, stderr1, err := fixture.execute("task", "run", taskID)
			require.ErrorIs(t, err, persistErr)
			require.False(t, failNextEstablish, "injected failure must trigger on preparation context persistence")
			if mode == "repo-root" {
				assert.Contains(t, stderr1, "  ✓ Created branch "+branch+" in "+dir+"\n  ✓ Marked task in progress\n")
				assert.NotContains(t, stderr1, "Created worktree")
			} else {
				assert.Contains(t, stderr1, "  ✓ Created branch "+branch+"\n  ✓ Created worktree "+dir+"\n  ✓ Marked task in progress\n")
			}
			assert.NotContains(t, stderr1, "Established baseline", "baseline must not be reported when context persistence fails")
			interrupted, interruptedItem := fixture.loadFinalTask(taskID)
			require.NotNil(t, interrupted.Work)
			require.NotNil(t, interrupted.Work.ActiveWorkflow())
			assert.Nil(t, interrupted.Work.ActiveWorkflow().Context(), "context persistence failed before establishing Context")
			assert.Equal(t, taskmodel.StatusInProgress, interruptedItem.Status)
			assert.Equal(t, branch, interruptedItem.OrpheusMetadata().Branch)
			assert.Equal(t, dir, interruptedItem.OrpheusMetadata().Worktree)
			assert.Empty(t, fixture.agent.launches)

			toggleFlag := "--repo-root"
			if mode == "repo-root" {
				toggleFlag = "--repo-root=false"
			}
			_, _, err = fixture.execute("task", "config", taskID, toggleFlag)
			require.ErrorContains(t, err, "--repo-root cannot be changed once preparation has recorded a checkout in the task source")
			unchangedAfterReject, unchangedItemAfterReject := fixture.loadFinalTask(taskID)
			assert.Equal(t, interrupted, unchangedAfterReject)
			assert.Equal(t, interruptedItem, unchangedItemAfterReject)

			fixture.mustExecute("task", "config", taskID, "--agent", "recovery-impl")
			_, stderr2 := fixture.mustExecute("task", "run", taskID)
			if mode == "repo-root" {
				assert.Contains(t, stderr2, "◆ PREPARATION\n  ✓ Using "+branch+" in "+dir+"\n  ✓ Established baseline "+baseline[:7]+"\n")
				assert.NotContains(t, stderr2, "worktree")
			} else {
				assert.Contains(t, stderr2, "◆ PREPARATION\n  ✓ Reused worktree "+dir+" on "+branch+"\n  ✓ Established baseline "+baseline[:7]+"\n")
			}
			assert.NotContains(t, stderr2, "Created branch")
			assert.NotContains(t, stderr2, "Marked task in progress", "retry on an already in-progress task must not report activation")

			checkout, err := repo.checkout(dir)
			require.NoError(t, err)
			before, item := fixture.loadFinalTask(taskID)
			assertPersistedTaskTarget(t, before, item, branch, dir)
			require.Len(t, before.Runs, 1)
			assert.Equal(t, "recovery-impl", before.Runs[0].Execution.Profile)
			assert.Equal(t, taskstate.RunStatusSucceeded, before.Runs[0].Status)
			assertEventTypes(t, before.Events, taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventRunFinished)
			assert.Equal(t, baseline, before.BaselineCommit)
			assert.Equal(t, baseline, checkout.head, "initial setup uses the refreshed default branch")
			if mode == "repo-root" {
				assert.Len(t, repo.worktrees, 1, "repo-root mode does not create a dedicated checkout")
			}
			launch := fixture.onlyAgentLaunch()
			assert.Equal(t, dir, launch.dir)
			assert.Equal(t, branch, launch.environment["ORPHEUS_BRANCH"])
			assert.Equal(t, dir, launch.environment["ORPHEUS_WORKTREE"])
			assert.Equal(t, "alpha", launch.environment["ORPHEUS_REPO_ID"])
			assert.Equal(t, taskID, launch.environment["ORPHEUS_TASK_ID"])
			assertBootstrapPromptOmitsTaskDetails(t, launch.environment["ORPHEUS_AGENT_PROMPT"], title)
			inspection, _ := fixture.mustExecute("task", "show", taskID)
			assert.Contains(t, inspection, baseline)
			assert.Contains(t, inspection, branch)

			_, _, err = fixture.execute("task", "config", "--repo-root", taskID)
			require.ErrorContains(t, err, "--repo-root cannot be changed once preparation has established a checkout")
			unchanged, unchangedItem := fixture.loadFinalTask(taskID)
			assert.Equal(t, before, unchanged)
			assert.Equal(t, item, unchangedItem)

			checkout.write(file, "operator revision\n")
			checkout.stageWorkingFiles()
			require.NoError(t, checkout.commitIndex("operator revision", "commit"))
			laterHead := checkout.head
			require.NotEqual(t, baseline, laterHead)
			checkout.write("draft.txt", "staged operator draft")
			checkout.stageWorkingFiles()
			checkout.write("draft.txt", "unstaged operator draft")
			checkout.write("untracked.txt", "keep untracked work")
			files, index := maps.Clone(checkout.files), maps.Clone(checkout.index)
			// Owned continuation needs local Git metadata, not a working remote.
			repo.remotes["origin"] = "/fixture/offline-origin.git"
			delete(repo.originHeads, "main")
			fixture.mustExecute("repo", "config", "set", "alpha", "branch-template", "changed/{{task_title}}")

			_, stderr3 := fixture.mustExecute("task", "run", taskID)
			assert.Contains(t, stderr3, "◆ PREPARATION\n  Baseline: "+baseline[:7]+"\n\n")
			assert.NotContains(t, stderr3, "Baseline: "+laterHead[:7], "existing baseline context must not report later HEAD")
			if mode == "repo-root" {
				assert.Contains(t, stderr3, "  ✓ Using "+branch+" in "+dir+"\n")
			} else {
				assert.Contains(t, stderr3, "  ✓ Reused worktree "+dir+" on "+branch+"\n")
			}
			assert.NotContains(t, stderr3, "Marked task in progress")
			assert.NotContains(t, stderr3, "Established baseline")

			retried, retriedTask := fixture.loadFinalTask(taskID)
			assertPersistedTaskTarget(t, retried, retriedTask, branch, dir)
			require.Len(t, retried.Runs, 2)
			assert.Equal(t, before.Runs[0], retried.Runs[0])
			assert.Equal(t, baseline, retried.BaselineCommit, "a later HEAD must not replace the task baseline")
			assert.Equal(t, laterHead, checkout.head)
			assert.Equal(t, "operator revision\n", checkout.files[file])
			assert.Equal(t, files, checkout.files, "continuation preserves unstaged and untracked work")
			assert.Equal(t, index, checkout.index, "continuation preserves the staged version")
			require.Len(t, fixture.agent.launches, 2)
			assert.Equal(t, dir, fixture.agent.launches[1].dir)

			baselineRef := retried.Work.ActiveWorkflow().Context().CheckpointRef
			delete(repo.refs, baselineRef)
			_, stderr4, err := fixture.execute("task", "run", taskID)

			require.ErrorContains(t, err, "revision retention ref no longer identifies the recorded commit")
			assert.Contains(t, stderr4, "  Baseline: "+baseline[:7]+"\n")
			if mode == "repo-root" {
				assert.Contains(t, stderr4, "  ✓ Using "+branch+" in "+dir+"\n")
			} else {
				assert.Contains(t, stderr4, "  ✓ Reused worktree "+dir+" on "+branch+"\n")
			}
			assert.NotContains(t, stderr4, "Established baseline")
			preserved, preservedTask := fixture.loadFinalTask(taskID)
			assert.Equal(t, retried, preserved, "refusal must not invent a baseline or append run history")
			assert.Equal(t, retriedTask, preservedTask)
			assert.NotContains(t, repo.refs, baselineRef)
			assert.Len(t, fixture.agent.launches, 2)
		})
	}
}

func TestIntegrationWorkflowTaskRunBackendOwnedTargetWithoutLocalHistory(t *testing.T) {
	for _, mode := range []string{"worktree", "repo-root"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			branch, dir := fixture.expectedTarget(taskID)
			require.NoError(t, repo.CreateBranch(t.Context(), taskWorkflowRepoRoot, branch, "refs/heads/main"))
			if mode == "repo-root" {
				dir = taskWorkflowRepoRoot
				require.NoError(t, repo.CheckoutBranch(t.Context(), dir, branch))
			} else {
				require.NoError(t, repo.AddWorktree(t.Context(), repo.root, dir, branch))
			}
			owned := repo.worktrees[dir]
			owned.write("owned.txt", "prior task output\n")
			tip := fixture.commitOperatorChanges(owned, "Prior task work")
			if mode == "worktree" {
				delete(repo.worktrees, dir)
			}
			delete(repo.originHeads, "main")
			// A recorded target wins even if today's template would select another branch.
			fixture.mustExecute("repo", "config", "set", "alpha", "branch-template", "changed/{{task_title}}")
			require.NoError(t, fixture.backend.MarkInProgress(t.Context(), taskID, branch, dir))
			before, taskBefore := fixture.loadFinalTask(taskID)
			require.Empty(t, before.Runs)
			fixture.withAgentExitingWithoutCompletion(1)

			_, stderr := fixture.mustExecute("task", "run", taskID)
			if mode == "repo-root" {
				assert.Contains(t, stderr, "◆ PREPARATION\n  ✓ Using "+branch+" in "+dir+"\n  ✓ Established baseline "+tip[:7]+"\n")
				assert.NotContains(t, stderr, "worktree")
			} else {
				assert.Contains(t, stderr, "◆ PREPARATION\n  ✓ Recreated worktree "+dir+" on "+branch+"\n  ✓ Established baseline "+tip[:7]+"\n")
			}
			assert.NotContains(t, stderr, "Created branch")
			assert.NotContains(t, stderr, "Marked task in progress", "ownership metadata reconciliation alone must not report activation")

			final, finalTask := fixture.loadFinalTask(taskID)
			require.Len(t, final.Runs, 1)
			assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status)
			assert.Equal(t, taskBefore, finalTask)
			assertPersistedTaskTarget(t, final, finalTask, branch, dir)
			checkout, err := repo.checkout(dir)
			require.NoError(t, err)
			assert.Equal(t, branch, checkout.branch)
			assert.Equal(t, tip, checkout.head)
			assert.Equal(t, "prior task output\n", checkout.files["owned.txt"])
		})
	}
}

func TestIntegrationWorkflowTaskRunRefusesRenderedDefaultBranchBeforeSetup(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	taskID := fixture.createOpenTask("main")
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.mustExecute("repo", "config", "set", "alpha", "branch-template", "{{task_title}}")
	_, item := fixture.loadFinalTask(taskID)
	for _, repoRoot := range []bool{false, true} {
		if repoRoot {
			fixture.mustExecute("task", "config", "--repo-root", taskID)
		}
		_, _, err := fixture.execute("task", "run", taskID)
		require.ErrorContains(t, err, "matches registered default branch")
		final, finalTask := fixture.loadFinalTask(taskID)
		assert.Empty(t, final.Runs)
		assert.Empty(t, final.Events)
		require.NotNil(t, final.Work.ActiveWorkflow())
		assert.Nil(t, final.Work.ActiveWorkflow().Context())
		assert.Equal(t, item, finalTask)
		assertInitialCheckoutUntouched(t, fixture, repo)
	}
}

func TestIntegrationWorkflowTaskRunBackendRepoRootMetadataRequiresExplicitMode(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	require.NoError(t, fixture.backend.MarkInProgress(t.Context(), taskID, "main", taskWorkflowRepoRoot))
	before, item := fixture.loadFinalTask(taskID)

	stdout, stderr, err := fixture.execute("task", "run", taskID)

	require.ErrorContains(t, err, "recorded repository-root context is on the default branch")
	assert.Empty(t, stdout)
	assert.Empty(t, stderr)
	assertPreparationRefused(t, fixture, repo, taskID, before, item)
}

func TestIntegrationWorkflowTaskRunOtherOwnerRefusesConflictingBranch(t *testing.T) {
	for _, mode := range []string{"repo-root", "worktree"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
			// Distinct imported IDs collide after normalization.
			const owner, taskID = "alpha-1-2", "alpha-1.2"
			for _, id := range []string{owner, taskID} {
				item := anOpenTask(id)
				item.Description, item.AcceptanceCriteria = "Use the shared branch.", "The change is ready for review."
				fixture.backend.tasks[id] = item
			}
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			if mode == "repo-root" {
				fixture.mustExecute("repo", "config", "set", "alpha", "branch-template", "feature/shared")
				fixture.mustExecute("task", "start", "--repo-root", taskID)
			}
			fixture.withAgentExitingWithoutCompletion(1)
			fixture.mustExecute("task", "run", owner)
			_, item := fixture.loadFinalTask(taskID)

			_, _, err := fixture.execute("task", "run", taskID)

			require.ErrorContains(t, err, "already recorded for task "+owner)
			final, finalTask := fixture.loadFinalTask(taskID)
			assert.Empty(t, final.Runs)
			assert.Empty(t, final.Events)
			require.NotNil(t, final.Work.ActiveWorkflow())
			assert.Nil(t, final.Work.ActiveWorkflow().Context())
			assert.Equal(t, item, finalTask)
			assert.Len(t, fixture.agent.launches, 1)
			assert.Len(t, repo.worktrees, 2, "only the repository root and owner's checkout exist")
		})
	}
}

func TestIntegrationWorkflowTaskRunOtherRepoRootOwnerDoesNotBlockWorktreeDispatch(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	owner := fixture.withOpenTask()
	taskID := fixture.createOpenTask("Run in a worktree")
	next := fixture.createOpenTask("Take over the repository root")
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.withAgentExitingWithoutCompletion(1)
	fixture.mustExecute("task", "start", "--repo-root", owner)
	fixture.mustExecute("task", "run", owner)
	fixture.mustExecute("task", "start", "--repo-root", taskID)
	before, item := fixture.loadFinalTask(taskID)

	stdout, stderr, err := fixture.execute("task", "run", taskID)

	require.ErrorContains(t, err, "already has non-closed task "+owner+" owning repo-root metadata")
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "◆ PREPARATION")
	refused, refusedItem := fixture.loadFinalTask(taskID)
	assert.Equal(t, before, refused)
	assert.Equal(t, item, refusedItem)
	assert.Len(t, fixture.agent.launches, 1)
	assert.Len(t, repo.worktrees, 1)

	fixture.mustExecute("task", "config", "--repo-root=false", taskID)
	fixture.withAgentExitingWithoutCompletion(1)
	fixture.mustExecute("task", "run", taskID)
	final, _ := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 1)
	assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status)
	fixture.requireTaskWorktree(repo, taskID)

	_, ownerTask := fixture.loadFinalTask(owner)
	stdout, stderr = fixture.mustExecute("task", "cancel", owner)
	assert.Contains(t, stdout, "cancelled")
	assert.Empty(t, stderr, "repo-root cleanup stays manual")
	_, retired := fixture.loadFinalTask(owner)
	assert.Equal(t, taskmodel.StatusCancelled, retired.Status)
	assert.Equal(t, ownerTask.Metadata, retired.Metadata)
	// The operator returns the clean root to main before selecting another task.
	require.NoError(t, repo.CheckoutBranch(t.Context(), taskWorkflowRepoRoot, "main"))
	fixture.withAgentExitingWithoutCompletion(1)
	fixture.mustExecute("task", "start", "--repo-root", next)
	fixture.mustExecute("task", "run", next)
	assert.Equal(t, "orpheus/"+next, repo.worktrees[taskWorkflowRepoRoot].branch)
}

func TestIntegrationWorkflowTaskRunDirtyRepoRootDoesNotBlockWorktreeDispatch(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	root := repo.worktrees[taskWorkflowRepoRoot]
	root.write("draft.txt", "operator draft")
	fixture.withAgentExitingWithoutCompletion(2)
	fixture.mustExecute("task", "start", "--repo-root", taskID)
	before, item := fixture.loadFinalTask(taskID)

	stdout, stderr, err := fixture.execute("task", "run", taskID)

	require.ErrorContains(t, err, "uncommitted changes")
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "◆ PREPARATION")
	assertPreparationRefused(t, fixture, repo, taskID, before, item)

	withTarget := fixture.createOpenTask("Resume a task without local history")
	branch, _ := fixture.expectedTarget(withTarget)
	// Backend metadata alone does not authorize starting in a dirty root.
	require.NoError(t, repo.CreateBranch(t.Context(), taskWorkflowRepoRoot, branch, "refs/heads/main"))
	root.remove("draft.txt")
	require.NoError(t, repo.CheckoutBranch(t.Context(), taskWorkflowRepoRoot, branch))
	root.write("draft.txt", "operator draft")
	require.NoError(t, fixture.backend.MarkInProgress(t.Context(), withTarget, branch, taskWorkflowRepoRoot))
	_, item = fixture.loadFinalTask(withTarget)
	_, _, err = fixture.execute("task", "run", withTarget)
	require.ErrorContains(t, err, "uncommitted changes")
	refusedTarget, refusedTargetTask := fixture.loadFinalTask(withTarget)
	assert.Empty(t, refusedTarget.Runs)
	assert.Empty(t, refusedTarget.Events)
	require.NotNil(t, refusedTarget.Work.ActiveWorkflow())
	assert.Nil(t, refusedTarget.Work.ActiveWorkflow().Context())
	assert.Equal(t, item, refusedTargetTask)
	assertInitialCheckoutUntouched(t, fixture, repo)

	fixture.mustExecute("task", "config", "--repo-root=false", taskID)
	fixture.mustExecute("task", "run", taskID)

	final, _ := fixture.loadFinalTask(taskID)
	require.Len(t, final.Runs, 1)
	assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status)
	checkout := fixture.requireTaskWorktree(repo, taskID)
	assert.NotContains(t, checkout.files, "draft.txt")
	assert.Equal(t, "operator draft", root.files["draft.txt"])
	assert.Equal(t, branch, root.branch)

	root.remove("draft.txt")
	fixture.mustExecute("task", "run", withTarget)
	assert.Equal(t, branch, root.branch)
}

func TestIntegrationWorkflowTaskRunRepoRootContinuationRejectsConflictingTargets(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		change    func(*taskWorkflowFixture, *memoryWorktree, string)
		wantError string
	}{
		{"branch mismatch", func(f *taskWorkflowFixture, _ *memoryWorktree, id string) {
			f.withBackendTarget(id, "other", taskWorkflowRepoRoot)
		}, "not tied to"},
		{"directory mismatch", func(f *taskWorkflowFixture, _ *memoryWorktree, id string) {
			f.withBackendTarget(id, "orpheus/"+id, "/fixture/other")
		}, "not tied to"},
		{"missing metadata", func(f *taskWorkflowFixture, _ *memoryWorktree, id string) {
			item := f.backend.tasks[id]
			item.Metadata = nil
			f.backend.tasks[id] = item
		}, "not tied to"},
		{"operator switched branch", func(_ *taskWorkflowFixture, checkout *memoryWorktree, _ string) {
			checkout.branch = "operator/other"
			checkout.refs["refs/heads/"+checkout.branch] = checkout.head
		}, "repo root is on unrelated branch"},
		{"operator detached HEAD", func(_ *taskWorkflowFixture, checkout *memoryWorktree, _ string) {
			checkout.branch = ""
		}, "HEAD is detached"},
		{"another owner", func(f *taskWorkflowFixture, _ *memoryWorktree, _ string) {
			owner := f.createOpenTask("Other owner")
			require.NoError(f.t, f.backend.MarkInProgress(f.t.Context(), owner, "orpheus/"+owner, taskWorkflowRepoRoot))
		}, "already has non-closed task"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			agentFailed := errors.New("implementer stopped")
			fixture.withFailingAgent(agentFailed)
			fixture.mustExecute("task", "start", "--repo-root", taskID)
			_, _, err := fixture.execute("task", "run", taskID)
			require.ErrorIs(t, err, agentFailed)
			root := repo.worktrees[taskWorkflowRepoRoot]
			root.write("draft.txt", "operator draft")
			scenario.change(fixture, root, taskID)
			checkoutBefore := snapshotFixtureCheckout(root)
			before, item := fixture.loadFinalTask(taskID)

			_, _, err = fixture.execute("task", "run", taskID)

			require.ErrorContains(t, err, scenario.wantError)
			final, finalTask := fixture.loadFinalTask(taskID)
			assert.Equal(t, before, final)
			assert.Equal(t, item, finalTask)
			assert.Len(t, fixture.agent.launches, 1)
			assert.Len(t, repo.worktrees, 1)
			assert.Equal(t, checkoutBefore, snapshotFixtureCheckout(root))
		})
	}
}

func TestIntegrationWorkflowTaskRunMutationConflictPreventsAttemptAndLaunch(t *testing.T) {
	for _, mode := range []string{"worktree", "repo-root"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			branch, dir := fixture.expectedTarget(taskID)
			if mode == "repo-root" {
				dir = taskWorkflowRepoRoot
				fixture.mustExecute("task", "start", "--repo-root", taskID)
			}
			fixture.withAgentExitingWithoutCompletion(1)
			fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "recorder"}, map[string]agent.Profile{
				"recorder":      {Command: "unused-agent"},
				"recovery-impl": {Command: "recovery-agent"},
			})
			fixture.backend.markError = taskmodel.MutationConflictError{TaskID: taskID, Reason: "orpheus.branch is missing"}

			stdout, stderr, err := fixture.execute("task", "run", taskID)

			assert.ErrorIs(t, err, taskmodel.ErrMutationConflict)
			assert.ErrorContains(t, err, "mark task in progress")
			assert.ErrorContains(t, err, "orpheus.branch is missing")
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, "◆ PREPARATION")
			if mode == "repo-root" {
				assert.Contains(t, stderr, "  ✓ Created branch "+branch+" in "+dir+"\n")
				assert.NotContains(t, stderr, "Created worktree")
			} else {
				assert.Contains(t, stderr, "  ✓ Created branch "+branch+"\n  ✓ Created worktree "+dir+"\n")
			}
			assert.NotContains(t, stderr, "Marked task in progress", "failed activation must not report task activation")
			assert.NotContains(t, stderr, "Established baseline")
			checkout, checkoutErr := repo.checkout(dir)
			require.NoError(t, checkoutErr)
			assert.Equal(t, branch, checkout.branch)
			assert.Equal(t, repo.originHeads["main"], checkout.head)
			final, item := fixture.loadFinalTask(taskID)
			assert.Empty(t, final.Runs)
			assert.Empty(t, final.Events)
			require.NotNil(t, final.Work)
			require.NotNil(t, final.Work.ActiveWorkflow())
			assert.Nil(t, final.Work.ActiveWorkflow().Context(), "ordinary setup is not established before source activation succeeds")
			assert.Equal(t, taskmodel.StatusOpen, item.Status)
			assert.False(t, item.OrpheusMetadata().HasWorktree)
			assert.Empty(t, fixture.agent.launches)

			toggleFlag := "--repo-root"
			if mode == "repo-root" {
				toggleFlag = "--repo-root=false"
			}
			_, _, err = fixture.execute("task", "config", taskID, toggleFlag)
			require.ErrorContains(t, err, "--repo-root cannot be changed once preparation has prepared a checkout")
			unchanged, unchangedItem := fixture.loadFinalTask(taskID)
			assert.Equal(t, final, unchanged)
			assert.Equal(t, item, unchangedItem)

			fixture.mustExecute("task", "config", taskID, "--agent", "recovery-impl")
			fixture.backend.markError = nil
			_, retryStderr := fixture.mustExecute("task", "run", taskID)
			baseline := repo.originHeads["main"]
			if mode == "repo-root" {
				assert.Contains(t, retryStderr, "◆ PREPARATION\n  ✓ Using "+branch+" in "+dir+"\n  ✓ Marked task in progress\n  ✓ Established baseline "+baseline[:7]+"\n")
			} else {
				assert.Contains(t, retryStderr, "◆ PREPARATION\n  ✓ Reused worktree "+dir+" on "+branch+"\n  ✓ Marked task in progress\n  ✓ Established baseline "+baseline[:7]+"\n")
			}
			assert.NotContains(t, retryStderr, "Created branch")

			recovered, recoveredItem := fixture.loadFinalTask(taskID)
			assertPersistedTaskTarget(t, recovered, recoveredItem, branch, dir)
			require.Len(t, recovered.Runs, 1)
			assert.Equal(t, "recovery-impl", recovered.Runs[0].Execution.Profile)
			assert.Equal(t, taskstate.RunStatusSucceeded, recovered.Runs[0].Status)
			assert.Equal(t, dir, fixture.onlyAgentLaunch().dir)
		})
	}
}

func TestIntegrationWorkflowTaskRunHeldMutationLockPreventsSetup(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.configureImplementer("recorder", agent.Profile{Command: "unused-agent"})
	holdMutationLock(t, fixture.paths)
	fixture.mustExecute("task", "start", taskID)
	before, item := fixture.loadFinalTask(taskID)

	stdout, stderr, err := fixture.executeContended("task", "run", taskID)

	assert.ErrorIs(t, err, os.ErrExist)
	assert.ErrorContains(t, err, "failed to acquire lock")
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "◆ PREPARATION")
	assertPreparationRefused(t, fixture, repo, taskID, before, item)
	assert.Len(t, repo.refs, 1, "only the original default branch exists")
}

func assertPreparationRefused(t *testing.T, fixture *taskWorkflowFixture, repo *memoryWorktreeRepo, taskID string, before taskstate.TaskState, item taskmodel.Task) {
	t.Helper()
	final, finalTask := fixture.loadFinalTask(taskID)
	assert.Equal(t, before, final)
	assert.Equal(t, item, finalTask)
	assertInitialCheckoutUntouched(t, fixture, repo)
}

func assertInitialCheckoutUntouched(t *testing.T, fixture *taskWorkflowFixture, repo *memoryWorktreeRepo) {
	t.Helper()
	assert.Empty(t, fixture.agent.launches)
	assert.Len(t, repo.worktrees, 1, "no dedicated checkout was prepared")
}

func TestIntegrationWorkflowTaskRunStopsBeforePreparationOnBannerOrBackendFailure(t *testing.T) {
	t.Run("dependency construction failure before preparation does not announce preparation", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		f.mustExecute("task", "start", id)

		depErr := errors.New("preparation backend unavailable")
		failPreparationBackend := false
		baseFactory := f.options.Dependencies.TaskBackendFactory
		f.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			if failPreparationBackend {
				return nil, depErr
			}
			return baseFactory(source)
		}

		banner := id + "  An open task"
		var stderr bytes.Buffer
		err := f.runWithWriters("", io.Discard, &onMatchOutputWriter{
			target:  &stderr,
			trigger: banner,
			onMatch: func() { failPreparationBackend = true },
		}, "task", "run", id)
		require.ErrorIs(t, err, depErr)
		assert.Contains(t, stderr.String(), banner)
		assert.NotContains(t, stderr.String(), "◆ PREPARATION", "dependency construction failure must not announce unentered phase")
		assert.Len(t, repo.worktrees, 1, "dependency failure must not create a worktree")
		final, _ := f.loadFinalTask(id)
		assert.Empty(t, final.Runs)
		assert.Empty(t, final.Events)
		assert.Nil(t, final.Work.ActiveWorkflow().Context())
	})

	t.Run("failed task banner write stops before preparation starts", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)

		writeErr := errors.New("stderr closed before task banner")
		err := f.runWithWriters("", io.Discard, failingOutputWriter{trigger: id + "  An open task", err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, workflow.ErrProgressUnavailable)
		require.ErrorIs(t, err, writeErr)
		assertInitialCheckoutUntouched(t, f, repo)
		final, _ := f.loadFinalTask(id)
		assert.Empty(t, final.Runs)
		assert.Empty(t, final.Events)
	})
}

func TestIntegrationWorkflowTaskRunRecoversPartialAndMissingWorktreeSetup(t *testing.T) {
	t.Run("incomplete checkout failure after branch creation does not manufacture successes", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		addErr := errors.New("directory already exists")
		git := &failingAddWorktreeGit{memoryWorktreeRepo: repo, addErr: addErr}
		f.options.Dependencies.DispatchGit = git
		f.withAgentExitingWithoutCompletion(1)
		branch, worktreeDir := f.expectedTarget(id)
		baseline := repo.originHeads["main"]

		_, stderr1, err := f.runError("", "task", "run", id)
		require.ErrorIs(t, err, addErr)
		assert.Contains(t, stderr1, "◆ PREPARATION\n")
		assert.NotContains(t, stderr1, "Created branch", "incomplete checkout observation must not fabricate branch creation")
		assert.NotContains(t, stderr1, "Created worktree")
		assert.NotContains(t, stderr1, "Marked task in progress")
		assert.NotContains(t, stderr1, "Established baseline")
		assert.NotEmpty(t, repo.refs["refs/heads/"+branch], "branch already existed when AddWorktree failed")
		assert.Nil(t, repo.worktrees[worktreeDir])

		git.addErr = nil
		_, stderr2 := f.run("", "task", "run", id)
		expected := strings.Join([]string{
			"◆ PREPARATION",
			"  ✓ Recreated worktree " + worktreeDir + " on " + branch,
			"  ✓ Marked task in progress",
			"  ✓ Established baseline " + baseline[:7],
		}, "\n")
		assert.Contains(t, stderr2, expected+"\n\n◆ IMPLEMENTATION\n")
		assert.NotContains(t, stderr2, "Created branch")
	})

	t.Run("missing established worktree stops on context write failure then recreates with baseline context", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		id := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
		branch, worktreeDir := f.expectedTarget(id)
		baseline := repo.originHeads["main"]
		f.withAgentExitingWithoutCompletion(2)
		f.mustExecute("task", "run", id)

		checkout, err := repo.checkout(worktreeDir)
		require.NoError(t, err)
		checkout.write("work.txt", "progress\n")
		laterHead := f.commitOperatorChanges(checkout, "Later commit")
		require.NotEqual(t, baseline, laterHead)
		delete(repo.worktrees, worktreeDir)

		writeErr := errors.New("stderr closed before preparation baseline context")
		err = f.runWithWriters("", io.Discard, failingOutputWriter{trigger: "Baseline: " + baseline[:7], err: writeErr}, "task", "run", id)
		require.ErrorIs(t, err, writeErr)
		assert.Nil(t, repo.worktrees[worktreeDir], "failed baseline context write must stop before recreating worktree")
		assert.Len(t, f.agent.launches, 1)

		_, stderr := f.run("", "task", "run", id)
		expected := strings.Join([]string{
			"◆ PREPARATION",
			"  Baseline: " + baseline[:7],
			"",
			"  ✓ Recreated worktree " + worktreeDir + " on " + branch,
		}, "\n")
		assert.Contains(t, stderr, expected+"\n\n◆ IMPLEMENTATION\n")
		assert.Equal(t, 1, strings.Count(stderr, "Baseline: "), "baseline context is not repeated after reuse probe")
		assert.NotContains(t, stderr, "Baseline: "+laterHead[:7], "baseline context shows original baseline, not current HEAD")
		assert.NotContains(t, stderr, "Created branch")
		assert.NotContains(t, stderr, "Marked task in progress")
		assert.NotContains(t, stderr, "Established baseline")
	})
}

type failingAddWorktreeGit struct {
	*memoryWorktreeRepo
	addErr error
}

func (g *failingAddWorktreeGit) AddWorktree(ctx context.Context, repoRoot, worktreePath, branch string) error {
	if g.addErr != nil {
		return g.addErr
	}
	return g.memoryWorktreeRepo.AddWorktree(ctx, repoRoot, worktreePath, branch)
}

type onMatchOutputWriter struct {
	target  io.Writer
	trigger string
	onMatch func()
}

func (w *onMatchOutputWriter) Write(p []byte) (int, error) {
	if w.onMatch != nil && strings.Contains(string(p), w.trigger) {
		w.onMatch()
	}
	return w.target.Write(p)
}
