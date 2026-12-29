//go:build workflow

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/preparation"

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
			// Continuation reuses the established context directly without repeating Preparation.
			delete(repo.remotes, "origin")
			delete(repo.originHeads, "main")
			baselineRef := before.Work.ActiveWorkflow().Context().CheckpointRef
			delete(repo.refs, baselineRef)
			fixture.mustExecute("repo", "config", "set", "alpha", "branch-template", "changed/{{task_title}}")
			minimalGit := &minimalCheckoutOnlyGit{checkout: fixture.options.Dependencies.DispatchGit, err: errors.New("continuation repeated preparation")}
			fixture.options.Dependencies.DispatchGit = minimalGit
			listCallsBefore := fixture.backend.listCalls
			markCallsBefore := len(fixture.backend.markCalls)

			_, stderr3 := fixture.mustExecute("task", "run", taskID)
			assert.Equal(t, []string{"◆ IMPLEMENTATION · resumed", "◆ IMPLEMENTATION"}, extractPhaseHeadings(stderr3))
			assert.Contains(t, stderr3, "◆ IMPLEMENTATION · resumed\n  Attempt: 1\n  Status: previous attempt exited without completion\n\n◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: recovery-impl\n")
			assert.Equal(t, 1, minimalGit.pathModeCalls)
			assert.Equal(t, 1, minimalGit.worktreeRootCalls)
			assert.Equal(t, 1, minimalGit.branchCalls)
			assert.Equal(t, []string{dir, dir, dir}, minimalGit.inspectedDirs, "minimal verification inspects only the recorded checkout directory")
			assert.Equal(t, listCallsBefore, fixture.backend.listCalls, "continuation must not query other tasks for ownership")
			assert.Len(t, fixture.backend.markCalls, markCallsBefore, "continuation must not reactivate the task")

			retried, retriedTask := fixture.loadFinalTask(taskID)
			assertPersistedTaskTarget(t, retried, retriedTask, branch, dir)
			require.Len(t, retried.Runs, 2)
			assert.Equal(t, before.Runs[0], retried.Runs[0])
			assert.Equal(t, baseline, retried.BaselineCommit, "a later HEAD must not replace the task baseline")
			assert.Equal(t, baselineRef, retried.Work.ActiveWorkflow().Context().CheckpointRef)
			assert.Equal(t, laterHead, checkout.head)
			assert.Equal(t, "operator revision\n", checkout.files[file])
			assert.Equal(t, files, checkout.files, "continuation preserves unstaged and untracked work")
			assert.Equal(t, index, checkout.index, "continuation preserves the staged version")
			require.Len(t, fixture.agent.launches, 2)
			assert.Equal(t, dir, fixture.agent.launches[1].dir)
			assert.Equal(t, branch, fixture.agent.launches[1].environment["ORPHEUS_BRANCH"])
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

func TestIntegrationWorkflowTaskRunContinuationRequiresValidExistingCheckout(t *testing.T) {
	notGitErr := errors.New("not a git repository")
	for _, mode := range []string{"worktree", "repo-root"} {
		t.Run(mode, func(t *testing.T) {
			for _, scenario := range []struct {
				name      string
				change    func(*taskWorkflowFixture, *memoryWorktreeRepo, *memoryWorktree, string)
				wantError []string
				wantCause error
			}{
				{
					name: "missing directory",
					change: func(f *taskWorkflowFixture, repo *memoryWorktreeRepo, checkout *memoryWorktree, _ string) {
						if mode == "worktree" {
							delete(repo.worktrees, checkout.dir)
							return
						}
						f.options.Dependencies.DispatchGit = missingCheckoutGit{Git: f.options.Dependencies.DispatchGit}
					},
					wantError: []string{"is missing", "restore the checkout before retrying"},
				},
				{
					name: "non-directory path",
					change: func(_ *taskWorkflowFixture, repo *memoryWorktreeRepo, checkout *memoryWorktree, _ string) {
						if repo.pathModes == nil {
							repo.pathModes = make(map[string]fs.FileMode)
						}
						repo.pathModes[checkout.dir] = 0o644
					},
					wantError: []string{"is not a directory", "repair the checkout before retrying"},
				},
				{
					name: "not a git checkout",
					change: func(f *taskWorkflowFixture, _ *memoryWorktreeRepo, _ *memoryWorktree, _ string) {
						f.options.Dependencies.DispatchGit = unavailablePreparation{Git: f.options.Dependencies.DispatchGit, err: notGitErr}
					},
					wantError: []string{"not a valid Git checkout", "repair the checkout before retrying"},
					wantCause: notGitErr,
				},
				{
					name: "mismatched git root",
					change: func(f *taskWorkflowFixture, _ *memoryWorktreeRepo, _ *memoryWorktree, _ string) {
						f.options.Dependencies.DispatchGit = mismatchedRootGit{Git: f.options.Dependencies.DispatchGit, root: "/fixture/other-root"}
					},
					wantError: []string{"resolves to Git root", "/fixture/other-root", "repair the checkout before retrying"},
				},
				{
					name: "operator switched branch",
					change: func(_ *taskWorkflowFixture, _ *memoryWorktreeRepo, checkout *memoryWorktree, _ string) {
						checkout.branch = "operator/other"
						checkout.refs["refs/heads/"+checkout.branch] = checkout.head
					},
					wantError: []string{`is on branch "operator/other"`, "expected task branch", "repair the checkout before retrying"},
				},
				{
					name: "operator detached HEAD",
					change: func(_ *taskWorkflowFixture, _ *memoryWorktreeRepo, checkout *memoryWorktree, _ string) {
						checkout.branch = ""
					},
					wantError: []string{"HEAD is detached", "repair the checkout before retrying"},
				},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					fixture := newCommandWorkflow(t).withTaskRunner()
					taskID := fixture.withOpenTask()
					repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
					agentFailed := errors.New("implementer stopped")
					fixture.withFailingAgent(agentFailed)
					branch, dir := fixture.expectedTarget(taskID)
					if mode == "repo-root" {
						dir = taskWorkflowRepoRoot
						fixture.mustExecute("task", "start", "--repo-root", taskID)
					}
					_, _, err := fixture.execute("task", "run", taskID)
					require.ErrorIs(t, err, agentFailed)
					checkout, err := repo.checkout(dir)
					require.NoError(t, err)
					checkout.write("draft.txt", "operator draft")
					worktreeCount := len(repo.worktrees)
					scenario.change(fixture, repo, checkout, taskID)
					checkoutBefore := snapshotFixtureCheckout(checkout)
					before, item := fixture.loadFinalTask(taskID)

					_, stderr, err := fixture.execute("task", "run", taskID)

					require.Error(t, err)
					if scenario.wantCause != nil {
						assert.ErrorIs(t, err, scenario.wantCause)
					}
					assert.ErrorContains(t, err, dir)
					assert.ErrorContains(t, err, branch)
					for _, want := range scenario.wantError {
						assert.ErrorContains(t, err, want)
					}
					assert.Equal(t, []string{"◆ IMPLEMENTATION · resumed"}, extractPhaseHeadings(stderr))
					final, finalTask := fixture.loadFinalTask(taskID)
					assert.Equal(t, before, final)
					assert.Equal(t, item, finalTask)
					assert.Len(t, fixture.agent.launches, 1)
					if scenario.name == "missing directory" && mode == "worktree" {
						assert.Nil(t, repo.worktrees[dir], "missing worktree must not be recreated automatically")
					} else {
						assert.Len(t, repo.worktrees, worktreeCount)
						assert.Equal(t, checkoutBefore, snapshotFixtureCheckout(checkout))
					}
				})
			}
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

	t.Run("missing established worktree requires operator restoration before retry", func(t *testing.T) {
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
		before, beforeTask := f.loadFinalTask(id)

		_, stderrMissing, err := f.runError("", "task", "run", id)
		require.ErrorContains(t, err, worktreeDir)
		assert.ErrorContains(t, err, branch)
		assert.ErrorContains(t, err, "is missing")
		assert.ErrorContains(t, err, "restore the checkout before retrying")
		assert.Equal(t, []string{"◆ IMPLEMENTATION · resumed"}, extractPhaseHeadings(stderrMissing))
		assert.Nil(t, repo.worktrees[worktreeDir], "missing established worktree must not be recreated automatically")
		assert.Len(t, f.agent.launches, 1)
		unchanged, unchangedTask := f.loadFinalTask(id)
		assert.Equal(t, before, unchanged)
		assert.Equal(t, beforeTask, unchangedTask)

		// Once the operator restores the worktree on the task branch, retry continues directly into Implementation.
		require.NoError(t, repo.AddWorktree(t.Context(), repo.root, worktreeDir, branch))
		_, stderr := f.run("", "task", "run", id)
		expected := strings.Join([]string{
			"◆ IMPLEMENTATION · resumed",
			"  Attempt: 1",
			"  Status: previous attempt exited without completion",
			"",
			"◆ IMPLEMENTATION",
			"  Attempt: 2",
		}, "\n")
		assert.Equal(t, []string{"◆ IMPLEMENTATION · resumed", "◆ IMPLEMENTATION"}, extractPhaseHeadings(stderr))
		assert.Contains(t, stderr, expected+"\n")
		final, _ := f.loadFinalTask(id)
		require.Len(t, final.Runs, 2)
		assert.Equal(t, baseline, final.BaselineCommit)
		restored, err := repo.checkout(worktreeDir)
		require.NoError(t, err)
		assert.Equal(t, laterHead, restored.head)
		assert.Equal(t, "progress\n", restored.files["work.txt"])
	})
}

type missingCheckoutGit struct {
	preparation.Git
}

func (missingCheckoutGit) PathMode(string) (fs.FileMode, error) {
	return 0, fs.ErrNotExist
}

type mismatchedRootGit struct {
	preparation.Git
	root string
}

func (g mismatchedRootGit) WorktreeRoot(context.Context, string) (string, error) {
	return g.root, nil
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
