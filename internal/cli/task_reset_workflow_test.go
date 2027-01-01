//go:build workflow

package cli_test

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskResetSchedulesThenPreparationRetriesOneTargetAndConsumesAuthorization(t *testing.T) {
	for _, repoRoot := range []bool{false, true} {
		t.Run(fmt.Sprintf("repo_root_%t", repoRoot), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "baseline\n"})
			f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "original\n") })
			// A reset starts a new implementation, even when the previous agent left a usable session.
			profile := agent.Profile{Harness: "pi", Model: "gpt-5"}
			f.configureImplementer("recorder", profile)
			var session *taskstate.AgentSession
			f.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				captured := &taskstate.AgentSession{ID: "previous-effort", LogPath: opts.SessionPath}
				if session == nil {
					session = captured
				}
				return taskstate.RecordRunUsageOptions{Session: captured, Usage: &taskstate.AgentUsage{TotalTokens: 10}, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured}}
			}
			f.options.Dependencies.InspectResumeSession = func(string, *taskstate.AgentSession, string, map[string]string) (agent.ResumeSessionSnapshot, error) {
				t.Fatal("an ordinary implementation must not consult repair-session history")
				return agent.ResumeSessionSnapshot{}, nil
			}
			var options []string
			if repoRoot {
				options = []string{"--repo-root"}
			}
			checkout := f.captureImplementationBeforeReview(taskID, repo, options...)
			f.run("", "task", "run", taskID)
			git := &resetFixtureGit{memoryWorktreeRepo: repo}
			f.options.Dependencies.DispatchGit = git
			before, _ := f.loadFinalTask(taskID)
			require.NotEmpty(t, before.Reviews)
			old := before.Work.Workflows[0]
			require.Equal(t, session, before.Runs[0].Execution.Session)
			oldRef := before.Runs[0].Address
			dir := checkout.dir
			head := checkout.head
			checkout.write("reviewed.txt", "staged before reset\n")
			checkout.stageWorkingFiles()
			checkout.write("notes.txt", "untracked before reset\n")

			f.options.Environment["ORPHEUS_EXPERIMENT_AGENT_CONTEXT"] = "invalid"
			for _, answer := range []string{"n\n", "", "y"} {
				stdout, _, err := f.executeWithInput(answer, "task", "reset", taskID)
				require.NoError(t, err)
				assert.Contains(t, stdout, "not scheduled")
				assert.Equal(t, "untracked before reset\n", checkout.files["notes.txt"])
				unchanged, _ := f.loadFinalTask(taskID)
				assert.Equal(t, before.Work, unchanged.Work)
			}
			f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
			_, _, err := f.executeWithInput("y\n", "task", "reset", taskID)
			require.ErrorContains(t, err, "interactive terminal")
			f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
			stdout, warning, err := f.executeWithInput("y\n", "task", "reset", taskID)
			require.NoError(t, err)
			assert.Contains(t, stdout, "Restart scheduled")
			for _, fact := range []string{
				taskID, dir, checkout.branch, "A  reviewed.txt", "?? notes.txt",
				"including any edits made before that run", "Ignored files may be overwritten or",
				"removed when needed to restore the baseline", "Other ignored files and recorded",
				"No backup", "latest remote default branch", "Nothing in the checkout will change now",
			} {
				assert.Contains(t, warning, fact)
			}
			assert.Equal(t, head, checkout.head)
			assert.NotEqual(t, checkout.files, checkout.filesAt(checkout.head))
			assert.Empty(t, git.resolutions)
			assert.Empty(t, git.applies)
			assert.Len(t, f.agent.launches, 1)
			_, err = f.taskStore.CompleteImplementation(oldRef, implementation.CompleteOptions{CommitSubject: "stale child", CommitBody: "must not attach"})
			require.Error(t, err)
			inspect, _, err := f.execute("task", "show", "workflow", taskID)
			require.NoError(t, err)
			assert.Contains(t, inspect, "Restart pending")
			assert.Contains(t, inspect, "Experiment: review_scope=full")
			assert.Regexp(t, `WORKFLOW\s+2`, inspect)
			workflowJSON := readWorkflowInspection(t, f.workflowFixture, taskID)
			assert.Equal(t, true, workflowJSON["reset_pending"])
			assert.Equal(t, map[string]any{"review_scope": "full"}, workflowJSON["experiments"])
			assert.Equal(t, float64(2), workflowJSON["workflow"])
			assert.Equal(t, float64(2), workflowJSON["workflow_count"])
			assert.Equal(t, "preparation", workflowJSON["phase"])
			for _, key := range []string{"work", "phase_number", "phase_attempt", "step", "revision", "pending", "publication_content"} {
				assert.Contains(t, workflowJSON, key)
				assert.Nil(t, workflowJSON[key], "a pending restart does not take %s from the previous workflow", key)
			}

			fetchFailure := errors.New("fetch unavailable")
			git.fetchError = fetchFailure
			_, fetchStderr, err := f.execute("task", "run", taskID)
			require.ErrorIs(t, err, fetchFailure)
			assert.Contains(t, fetchStderr, "◆ PREPARATION\n")
			assert.NotContains(t, fetchStderr, "Reset checkout")
			assert.NotContains(t, fetchStderr, "Established baseline")
			assert.Equal(t, workflowJSON, readWorkflowInspection(t, f.workflowFixture, taskID), "failed fetch leaves the restart pending")
			assert.Equal(t, head, checkout.head)
			assert.NotEqual(t, checkout.files, checkout.filesAt(checkout.head))
			assert.Empty(t, git.applies)

			// Preparation, not the reset request, selects this later default-branch tip.
			git.fetchError = nil
			fault := errors.New("reset target write failed")
			// No destructive reset is allowed until the selected tip is durable.
			f.rejectWorkWrite(taskID, fault, func(w *work.Workflow) bool {
				p, ok := w.LastPhase().(*work.PreparationPhase)
				return ok && p.ResetTarget != nil
			})
			_, targetWriteStderr, err := f.execute("task", "run", taskID)
			require.ErrorIs(t, err, fault)
			assert.NotContains(t, targetWriteStderr, "Reset checkout", "reset intent resolution must not report a reset outcome")
			assert.NotContains(t, targetWriteStderr, "Established baseline")
			assert.Empty(t, git.applies)
			assert.Equal(t, head, checkout.head)
			assert.Equal(t, "staged before reset\n", checkout.index["reviewed.txt"])
			assert.Equal(t, "untracked before reset\n", checkout.files["notes.txt"])
			assert.Equal(t, workflowJSON, readWorkflowInspection(t, f.workflowFixture, taskID))
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			advanced := repo.advanceOriginMain("new default branch")
			partial := errors.New("cleanup interrupted")
			git.cleanError = partial
			_, cleanStderr, err := f.execute("task", "run", taskID)
			require.ErrorIs(t, err, partial)
			assert.NotContains(t, cleanStderr, "Reset checkout", "failed checkout cleanup must not report reset success")
			assert.NotContains(t, cleanStderr, "Established baseline")
			partialView := readWorkflowInspection(t, f.workflowFixture, taskID)
			assert.Nil(t, partialView["work"])
			assert.Equal(t, true, partialView["reset_pending"])
			assert.Equal(t, advanced, checkout.head)
			assert.Equal(t, map[string]string{"filters.conf": "baseline\n"}, checkout.index)
			assert.Equal(t, "untracked before reset\n", checkout.files["notes.txt"], "hard reset alone leaves untracked files")
			assert.Len(t, f.agent.launches, 1)

			repo.advanceOriginMain("even newer default branch")
			git.cleanError = nil
			// A reopened task may only be reactivated after establishment is durable.
			reopened := f.backend.tasks[taskID]
			reopened.Status = task.StatusOpen
			f.backend.tasks[taskID] = reopened
			fault = errors.New("establishment write failed")
			f.rejectWorkWrite(taskID, fault, func(w *work.Workflow) bool { return w.ResetRequestedAt == nil && w.Context() != nil })
			_, establishErrStderr, err := f.execute("task", "run", taskID)
			require.ErrorIs(t, err, fault)
			assert.NotContains(t, establishErrStderr, "Reset checkout", "failed establishment save must not report confirmed reset")
			assert.NotContains(t, establishErrStderr, "Marked task in progress")
			assert.NotContains(t, establishErrStderr, "Established baseline")
			assert.NotContains(t, checkout.files, "notes.txt", "retry must clean the checkout before recording establishment")
			assert.Equal(t, checkout.filesAt(advanced), checkout.files)
			assert.Equal(t, partialView, readWorkflowInspection(t, f.workflowFixture, taskID))
			assert.Len(t, f.agent.launches, 1)
			assert.Equal(t, task.StatusOpen, f.backend.tasks[taskID].Status)
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			f.backend.markError = errors.New("activation unavailable")
			_, activateErrStderr, err := f.execute("task", "run", taskID)
			require.ErrorIs(t, err, f.backend.markError)
			assert.Contains(t, activateErrStderr, "◆ PREPARATION · resumed\n  ✓ Reset checkout to "+advanced[:7]+" in "+dir+"\n", "confirmed reset target stays visible if activation fails")
			assert.NotContains(t, activateErrStderr, "Marked task in progress")
			assert.NotContains(t, activateErrStderr, "Created branch")
			saved, _ := f.loadFinalTask(taskID)
			assert.Nil(t, saved.Work.ActiveWorkflow().ResetRequestedAt)
			assert.Equal(t, advanced, saved.BaselineCommit)
			assert.Len(t, f.agent.launches, 1)
			f.backend.markError = nil
			f.withAgentExitingWithoutCompletion(1)
			f.configureImplementer("recorder", profile)
			f.agent.outcomes[0].captureContext = true
			_, stderr, err := f.execute("task", "run", taskID)
			require.NoError(t, err, stderr)
			assert.Contains(t, stderr, "◆ PREPARATION · resumed\n  Baseline: "+advanced[:7]+"\n\n")
			if repoRoot {
				assert.Contains(t, stderr, "  ✓ Using "+checkout.branch+" in "+dir+"\n  ✓ Marked task in progress\n")
			} else {
				assert.Contains(t, stderr, "  ✓ Reused worktree "+dir+" on "+checkout.branch+"\n  ✓ Marked task in progress\n")
			}
			assert.NotContains(t, stderr, "Reset checkout")
			assert.NotContains(t, stderr, "Established baseline")
			established, _ := f.loadFinalTask(taskID)
			current := readWorkflowInspection(t, f.workflowFixture, taskID)
			assert.Equal(t, false, current["reset_pending"])
			assert.Equal(t, advanced, established.BaselineCommit)
			assert.Equal(t, old, established.Work.Workflows[0])
			assert.Len(t, git.resolutions, 3, "failed fetch and target write then one durable selection; retries never fetch another tip")
			assert.Len(t, git.applies, 3)
			assert.Equal(t, checkout.filesAt(checkout.head), checkout.files)
			assert.Nil(t, current["publication"])
			assert.Empty(t, current["findings"])
			require.Len(t, f.agent.launches, 2)
			assert.Equal(t, dir, f.agent.launches[1].dir)
			resetSessionPath := piSessionArgValue(t, f.agent.launches[1].command.Args)
			expectedSessionDir, dirErr := f.paths.DataPath(filepath.Join("repos", "alpha", "sessions", taskID))
			require.NoError(t, dirErr)
			assert.Equal(t, expectedSessionDir, filepath.Dir(resetSessionPath))
			assert.NotEqual(t, session.LogPath, resetSessionPath, "a reset must allocate a fresh Pi session instead of resuming the prior workflow")
			assert.Nil(t, established.Runs[len(established.Runs)-1].Execution.Launch)
			require.Len(t, f.agent.contexts, 2)
			assert.Contains(t, f.agent.contexts[1], "- **Workflow:** 2")
			assert.Contains(t, f.agent.contexts[1], "- **Implementation attempt:** 1")

			// A normal continuation preserves later edits and transitions directly to Implementation.
			checkout.write("continue.txt", "operator edit after reset\n")
			f.withAgentExitingWithoutCompletion(1)
			_, stderr, err = f.execute("task", "run", taskID)
			require.NoError(t, err, stderr)
			assert.Equal(t, []string{"◆ IMPLEMENTATION · resumed", "◆ IMPLEMENTATION"}, extractPhaseHeadings(stderr))
			assert.Contains(t, stderr, "◆ IMPLEMENTATION · resumed\n  Attempt: 1\n  Status: previous attempt exited without completion\n\n◆ IMPLEMENTATION\n  Attempt: 2\n")
			continued, _ := f.loadFinalTask(taskID)
			assert.Equal(t, advanced, continued.BaselineCommit)
			assert.Equal(t, "operator edit after reset\n", checkout.files["continue.txt"])
			assert.Len(t, git.resolutions, 3)
			assert.Len(t, git.applies, 3)
		})
	}
}

func TestIntegrationWorkflowTaskResetRefusesLiveOrUnverifiableExecutionAndReconcilesAbsentChild(t *testing.T) {
	for _, liveness := range []agentexec.ProcessLiveness{agentexec.ProcessLive, agentexec.ProcessUnknown, agentexec.ProcessAbsent} {
		t.Run(string(liveness), func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID := f.withOpenTask()
			repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			checkout := f.seedUnresolvedImplementation(taskID, repo, false, nil)
			before := checkout.head
			f.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) { return liveness, nil }
			holdMutationLock(t, f.paths)
			stdout, _, err := f.executeWithInput("y\n", "task", "reset", taskID)
			final, _ := f.loadFinalTask(taskID)
			if liveness == agentexec.ProcessAbsent {
				require.NoError(t, err)
				assert.Contains(t, stdout, "Restart scheduled")
				assert.Len(t, final.Work.Workflows, 2)
				assert.Equal(t, taskstate.RunStatusInterrupted, final.Runs[0].Status)
			} else {
				require.ErrorContains(t, err, "cannot reset workflow")
				assert.Len(t, final.Work.Workflows, 1)
				assert.Equal(t, taskstate.RunStatusRunning, final.Runs[0].Status)
			}
			assert.Equal(t, before, checkout.head, "even a successful reset request must not move HEAD")
		})
	}
}

func TestIntegrationWorkflowTaskResetReconfiguresWorkflowAndPreservesOmittedFlags(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "default-impl"}, map[string]agent.Profile{
		"default-impl": {Command: "default-agent", Args: []string{"default", "{{prompt}}"}},
		"custom-impl":  {Command: "custom-agent", Args: []string{"custom", "{{prompt}}"}},
		"alt-impl":     {Command: "alt-agent", Args: []string{"alt", "{{prompt}}"}},
	})
	f.pipelines("default-pipe", map[string][]map[string]any{
		"default-pipe": {{"kind": "manual", "name": "default-approval"}},
		"standard":     {{"kind": "manual", "name": "standard-approval"}},
		"strict":       {{"kind": "manual", "name": "strict-approval"}},
		"quick":        {{"kind": "manual", "name": "quick-approval"}},
	})
	f.mustExecute("repo", "config", "set", "alpha", "review-pipeline", "standard")
	f.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.fast", "quick")

	f.mustExecute("task", "start", taskID, "--repo-root", "--interactive", "--agent", "custom-impl", "--pipeline", "strict", "--integration-flow=direct-merge", "--pr-draft=true")
	completion := aCompletion()
	f.agent.outcomes = []semanticAgentOutcome{{completion: &completion, editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) { w.write("filters.conf", "v1\n") })}}
	_, _ = f.run("p\n", "task", "run", taskID)

	before, _ := f.loadFinalTask(taskID)
	require.Len(t, before.Work.Workflows, 1)
	workflow0 := before.Work.Workflows[0]
	assert.Equal(t, work.WorkflowConfig{
		WorkDirectory:   work.WorkDirectoryRepoRoot,
		Implementer:     "custom-impl",
		Interactive:     true,
		ReviewPipeline:  "strict",
		IntegrationFlow: "direct-merge", PRDraft: new(true),
	}, workflow0.Config)

	// Invalid overrides are rejected up front before confirmation.
	_, _, err := f.executeWithInput("y\n", "task", "reset", taskID, "--agent", "missing")
	require.ErrorContains(t, err, `agent profile "missing" is not configured`)
	_, _, err = f.executeWithInput("y\n", "task", "reset", taskID, "--pipeline", "missing")
	require.ErrorContains(t, err, `review pipeline "missing" does not match a configured review pipeline`)
	unchanged, _ := f.loadFinalTask(taskID)
	assert.Len(t, unchanged.Work.Workflows, 1)

	// Plain task reset preserves every setting from workflow 0.
	stdout, stderr, err := f.executeWithInput("y\n", "task", "reset", taskID)
	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, "Restart scheduled")
	afterPlain, _ := f.loadFinalTask(taskID)
	require.Len(t, afterPlain.Work.Workflows, 2)
	assert.Equal(t, workflow0, afterPlain.Work.Workflows[0], "prior workflow history stays immutable")
	assert.Equal(t, workflow0.Config, afterPlain.Work.Workflows[1].Config)

	// Explicit false overrides interactivity while preserving directory and pipeline.
	stdout, stderr, err = f.executeWithInput("y\n", "task", "reset", taskID, "--agent", "alt-impl", "--interactive=false", "--integration-flow=pull-request", "--pr-draft=false")
	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, "Restart scheduled")
	assert.Contains(t, stderr, "implementer: alt-impl")
	assert.Contains(t, stderr, "interactive: false")
	assert.Contains(t, stderr, "PR draft: false")
	afterAgentOverride, _ := f.loadFinalTask(taskID)
	require.Len(t, afterAgentOverride.Work.Workflows, 3)
	assert.Equal(t, work.WorkflowConfig{
		WorkDirectory:   work.WorkDirectoryRepoRoot,
		Implementer:     "alt-impl",
		ReviewPipeline:  "strict",
		IntegrationFlow: "pull-request", PRDraft: new(false),
	}, afterAgentOverride.Work.Workflows[2].Config)

	// Empty strings clear --agent and --pipeline overrides back to defaults while preserving mode.
	stdout, stderr, err = f.executeWithInput("y\n", "task", "reset", taskID, "--agent", "", "--pipeline", "", "--interactive", "--integration-flow=", "--pr-draft=")
	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, "Restart scheduled")
	afterClear, _ := f.loadFinalTask(taskID)
	require.Len(t, afterClear.Work.Workflows, 4)
	assert.Equal(t, workflow0, afterClear.Work.Workflows[0], "prior workflow history remains immutable")
	assert.Equal(t, work.WorkflowConfig{
		WorkDirectory:  work.WorkDirectoryRepoRoot,
		Implementer:    "",
		Interactive:    true,
		ReviewPipeline: "",
	}, afterClear.Work.Workflows[3].Config)

	// Next task run executes with default implementer and repo default review pipeline.
	completion2 := aCompletion()
	f.agent.outcomes = []semanticAgentOutcome{{completion: &completion2, editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) { w.write("filters.conf", "v2\n") })}}
	_, _ = f.run("p\n", "task", "run", taskID)
	final, _ := f.loadFinalTask(taskID)
	require.Len(t, final.Runs, 2)
	assert.Equal(t, "default-impl", final.Runs[1].Execution.Profile)
	assert.True(t, final.Runs[1].Execution.Interactive)
	require.Len(t, final.Reviews, 2)
	assert.Equal(t, "standard", final.Reviews[1].Pipeline)
	require.Len(t, final.Reviews[1].Steps, 1)
	assert.Equal(t, "standard-approval", final.Reviews[1].Steps[0].Name)
}

func TestIntegrationWorkflowTaskResetCrossModeMigrationAndRetryRecovery(t *testing.T) {
	t.Run("repo_root_to_worktree", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
		git := &resetFixtureGit{memoryWorktreeRepo: repo}
		f.options.Dependencies.DispatchGit = git
		f.configureAgentProfiles(agent.AgentDefaults{Implementer: "default-impl"}, map[string]agent.Profile{
			"default-impl": {Command: "default-agent", Args: []string{"default", "{{prompt}}"}},
			"custom-impl":  {Command: "custom-agent", Args: []string{"custom", "{{prompt}}"}},
			"alt-impl":     {Command: "alt-agent", Args: []string{"alt", "{{prompt}}"}},
		})
		f.pipelines("default-pipe", map[string][]map[string]any{
			"default-pipe": {{"kind": "manual", "name": "default-approval"}},
			"quick":        {{"kind": "manual", "name": "quick-approval"}},
		})
		f.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.fast", "quick")

		f.mustExecute("task", "start", taskID, "--repo-root", "--agent", "custom-impl", "--pipeline", "fast")
		completion := aCompletion()
		f.agent.outcomes = []semanticAgentOutcome{{completion: &completion, editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) { w.write("filters.conf", "v1\n") })}}
		_, _ = f.run("p\n", "task", "run", taskID)

		rootCheckout, err := repo.checkout(taskWorkflowRepoRoot)
		require.NoError(t, err)
		rootCheckout.write("dirty.txt", "unsaved root edit\n")
		rootCheckout.stageWorkingFiles()
		branch, expectedWT := f.expectedTarget(taskID)

		repo.addCheckout(expectedWT, "operator", rootCheckout.initial)
		_, _, err = f.executeWithInput("y\n", "task", "reset", taskID, "--repo-root=false")
		require.ErrorContains(t, err, "already exists")
		assert.Equal(t, "unsaved root edit\n", rootCheckout.index["dirty.txt"])
		assert.Equal(t, "operator", repo.worktrees[expectedWT].branch)
		delete(repo.worktrees, expectedWT)

		// Schedule repo-root -> worktree with --repo-root=false and --agent override (preserving --pipeline).
		stdout, warning, err := f.executeWithInput("y\n", "task", "reset", taskID, "--repo-root=false", "--agent", "alt-impl")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Restart scheduled")
		assert.Contains(t, warning, taskWorkflowRepoRoot+" -> "+expectedWT)
		assert.Contains(t, warning, "repo_root -> worktree")
		assert.Contains(t, warning, "A  dirty.txt")
		assert.Contains(t, warning, "dedicated worktree")
		assert.Equal(t, branch, rootCheckout.branch, "scheduling does not mutate repo root")
		assert.Nil(t, repo.worktrees[expectedWT], "scheduling does not create worktree")

		// Interrupt cross-mode reset mid-migration (after switching repo root to main, before creating worktree).
		advanced := repo.advanceOriginMain("reset target commit")
		partialErr := errors.New("interrupted before worktree add")
		git.partialMigrationError = partialErr
		_, partialStderr, err := f.execute("task", "run", taskID)
		require.ErrorIs(t, err, partialErr)
		assert.NotContains(t, partialStderr, "Reset checkout")
		assert.NotContains(t, partialStderr, "Created branch")
		assert.NotContains(t, partialStderr, "Created worktree")
		assert.Equal(t, "main", rootCheckout.branch, "repo root already released task branch")
		assert.Nil(t, repo.worktrees[expectedWT])
		partialView := readWorkflowInspection(t, f.workflowFixture, taskID)
		assert.Equal(t, true, partialView["reset_pending"])

		// Advance origin/main again; retry must reconcile against persisted ResetTarget, not the newer tip.
		repo.advanceOriginMain("newer commit ignored on retry")
		git.partialMigrationError = nil
		markErr := errors.New("task-source metadata update unavailable")
		f.backend.markError = markErr
		_, markErrStderr, err := f.execute("task", "run", taskID)
		require.ErrorIs(t, err, markErr)
		assert.Contains(t, markErrStderr, "◆ PREPARATION · resumed\n  ✓ Reset checkout to "+advanced[:7]+" in "+expectedWT+"\n")
		assert.NotContains(t, markErrStderr, "Created branch", "cross-mode reset migration must not infer branch creation")
		assert.NotContains(t, markErrStderr, "Created worktree")
		assert.NotContains(t, markErrStderr, "Marked task in progress")
		// Authorization is consumed and worktree is established, while backend metadata still has repo root.
		afterEstablish, staleTask := f.loadFinalTask(taskID)
		assert.Nil(t, afterEstablish.Work.ActiveWorkflow().ResetRequestedAt)
		assert.Equal(t, expectedWT, afterEstablish.Work.ActiveWorkflow().Context().Directory)
		assert.Equal(t, advanced, afterEstablish.BaselineCommit)
		assert.Equal(t, taskWorkflowRepoRoot, staleTask.OrpheusMetadata().Worktree)
		require.NotNil(t, repo.worktrees[expectedWT])

		// Retrying after MarkInProgress recovers updates backend metadata to the new worktree and launches alt-impl.
		f.backend.markError = nil
		completion2 := aCompletion()
		f.agent.outcomes = []semanticAgentOutcome{{completion: &completion2, editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) { w.write("filters.conf", "v2\n") })}}
		_, syncStderr := f.run("p\n", "task", "run", taskID)
		assert.Contains(t, syncStderr, "◆ PREPARATION · resumed\n  Baseline: "+advanced[:7]+"\n\n  ✓ Reused worktree "+expectedWT+" on "+branch+"\n")
		assert.NotContains(t, syncStderr, "Marked task in progress", "cross-mode metadata sync for an active task must not report activation")
		assert.NotContains(t, syncStderr, "Reset checkout")
		assert.NotContains(t, syncStderr, "Established baseline")

		final, updatedTask := f.loadFinalTask(taskID)
		assert.Equal(t, expectedWT, updatedTask.OrpheusMetadata().Worktree)
		assert.Equal(t, branch, updatedTask.OrpheusMetadata().Branch)
		assert.Equal(t, advanced, final.BaselineCommit)
		assert.Equal(t, "main", rootCheckout.branch)
		assert.Len(t, git.resolutions, 2, "initial setup and reset only; retry never re-fetches a newer tip once ResetTarget is persisted")
		require.Len(t, f.agent.launches, 2)
		assert.Equal(t, expectedWT, f.agent.launches[1].dir)
		require.Len(t, final.Runs, 2)
		assert.Equal(t, "alt-impl", final.Runs[1].Execution.Profile)
		require.Len(t, final.Reviews, 2)
		assert.Equal(t, "quick", final.Reviews[1].Pipeline, "preserved pipeline alias resolves cleanly after migration")
	})

	t.Run("worktree_to_repo_root", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		otherID := f.createOpenTask("Other repo-root task")
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
		git := &resetFixtureGit{memoryWorktreeRepo: repo}
		f.options.Dependencies.DispatchGit = git
		f.configureAgentProfiles(agent.AgentDefaults{Implementer: "default-impl"}, map[string]agent.Profile{
			"default-impl": {Command: "default-agent", Args: []string{"default", "{{prompt}}"}},
			"custom-impl":  {Command: "custom-agent", Args: []string{"custom", "{{prompt}}"}},
		})
		f.pipelines("default-pipe", map[string][]map[string]any{
			"default-pipe": {{"kind": "manual", "name": "default-approval"}},
		})

		f.mustExecute("task", "start", taskID, "--agent", "custom-impl")
		completion := aCompletion()
		f.agent.outcomes = []semanticAgentOutcome{{completion: &completion, editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) { w.write("filters.conf", "wt-v1\n") })}}
		_, _ = f.run("p\n", "task", "run", taskID)

		branch, wtDir := f.expectedTarget(taskID)
		wtCheckout, err := repo.checkout(wtDir)
		require.NoError(t, err)
		wtCheckout.write("wt-edit.txt", "worktree edit\n")
		wtCheckout.stageWorkingFiles()
		wtHeadBefore := wtCheckout.head

		rootCheckout, err := repo.checkout(taskWorkflowRepoRoot)
		require.NoError(t, err)

		rootCheckout.branch = "other"
		_, _, err = f.executeWithInput("y\n", "task", "reset", taskID, "--repo-root")
		require.ErrorContains(t, err, "unrelated branch")
		rootCheckout.branch = "main"
		git.lockedPath = wtDir
		_, _, err = f.executeWithInput("y\n", "task", "reset", taskID, "--repo-root")
		require.ErrorContains(t, err, "locked")
		assert.Equal(t, wtHeadBefore, wtCheckout.head)
		assert.Equal(t, "worktree edit\n", wtCheckout.index["wt-edit.txt"])
		git.lockedPath = ""

		// Dirty repo root refuses task reset --repo-root before confirmation and without mutating old worktree.
		rootCheckout.write("dirty-root.txt", "keep operator edit\n")
		_, _, err = f.executeWithInput("y\n", "task", "reset", taskID, "--repo-root")
		require.ErrorContains(t, err, "workflow reset migration to repository root")
		assert.Equal(t, wtHeadBefore, wtCheckout.head)
		assert.Equal(t, "worktree edit\n", wtCheckout.files["wt-edit.txt"])
		rootCheckout.remove("dirty-root.txt")

		// Another non-closed task owning repo root refuses task reset --repo-root without mutating old worktree.
		otherTask := f.backend.tasks[otherID]
		otherTask.Status = task.StatusInProgress
		otherTask.Metadata = task.Metadata{task.MetadataBranch: "orpheus/" + otherID, task.MetadataWorktree: taskWorkflowRepoRoot}
		f.backend.tasks[otherID] = otherTask
		_, _, err = f.executeWithInput("y\n", "task", "reset", taskID, "--repo-root")
		require.ErrorContains(t, err, "owning repo-root metadata")
		assert.Equal(t, wtHeadBefore, wtCheckout.head)

		// Release other task's ownership; scheduling now succeeds and discloses old worktree -> repo root.
		otherTask.Status = task.StatusClosed
		f.backend.tasks[otherID] = otherTask
		stdout, warning, err := f.executeWithInput("y\n", "task", "reset", taskID, "--repo-root")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Restart scheduled")
		assert.Contains(t, warning, wtDir+" -> "+taskWorkflowRepoRoot)
		assert.Contains(t, warning, "worktree -> repo_root")
		assert.Contains(t, warning, "A  wt-edit.txt")
		assert.NotNil(t, repo.worktrees[wtDir], "scheduling does not remove old worktree")

		// If repo root becomes dirty or owned by another task BEFORE task run, Preparation refuses before mutating old worktree.
		rootCheckout.write("later-dirty.txt", "dirty before run\n")
		_, _, err = f.execute("task", "run", taskID)
		require.ErrorContains(t, err, "workflow reset migration to repository root")
		assert.Equal(t, wtHeadBefore, wtCheckout.head)
		assert.Equal(t, "worktree edit\n", wtCheckout.files["wt-edit.txt"])
		assert.NotNil(t, repo.worktrees[wtDir])
		rootCheckout.remove("later-dirty.txt")

		otherTask.Status = task.StatusInProgress
		f.backend.tasks[otherID] = otherTask
		_, _, err = f.execute("task", "run", taskID)
		require.ErrorContains(t, err, "owning repo-root metadata")
		assert.Equal(t, wtHeadBefore, wtCheckout.head)
		assert.NotNil(t, repo.worktrees[wtDir])
		otherTask.Status = task.StatusClosed
		f.backend.tasks[otherID] = otherTask

		git.obstruction = errors.New("incoming.txt would overwrite an ignored file")
		_, _, err = f.execute("task", "run", taskID)
		require.ErrorIs(t, err, git.obstruction)
		assert.Equal(t, wtHeadBefore, wtCheckout.head)
		assert.Equal(t, "worktree edit\n", wtCheckout.index["wt-edit.txt"])
		assert.Empty(t, git.applies)
		git.obstruction = nil

		// Interrupt mid-migration (old worktree removed before repo root checks out branch), then retry idempotently.
		advanced := repo.advanceOriginMain("reset target for root")
		partialErr := errors.New("interrupted after worktree remove")
		git.partialMigrationError = partialErr
		_, partialRootStderr, err := f.execute("task", "run", taskID)
		require.ErrorIs(t, err, partialErr)
		assert.NotContains(t, partialRootStderr, "Reset checkout")
		assert.NotContains(t, partialRootStderr, "Created branch")
		assert.Nil(t, repo.worktrees[wtDir], "old worktree was already removed")
		assert.Equal(t, "main", rootCheckout.branch)

		// Advance origin/main again; retry must use persisted ResetTarget, check out branch in repo root, and update metadata.
		newer := repo.advanceOriginMain("ignored newer tip")
		git.partialMigrationError = nil

		// Prepare a dedicated publisher whose public commit can fast-forward main.
		publisher := f.createOpenTask("Competing direct publisher")
		f.options.Dependencies.DirectPublicationGit = &memoryDirectGit{memoryWorktreeRepo: repo}
		f.agent.outcomes = []semanticAgentOutcome{{
			completion: &completion,
			editWorktree: editFixtureCheckout(repo, func(w *memoryWorktree) {
				w.write("publish.txt", "incoming\n")
			}),
		}}
		f.captureImplementationBeforeReview(publisher, repo, "--integration-flow=direct-merge")

		var publishErr error
		require.NoError(t, state.AfterNextMemoryMutationUnlock(f.paths, func() {
			// A waiting publisher may proceed the moment migration releases the root.
			saved, _ := f.loadFinalTask(taskID)
			require.Nil(t, saved.Work.ActiveWorkflow().ResetRequestedAt)
			require.Equal(t, branch, rootCheckout.branch)
			_, _, publishErr = f.runError("a\n", "task", "run", publisher)
		}))
		f.agent.outcomes = []semanticAgentOutcome{{exitWithoutCompletion: true}}
		f.agent.beforeStart = func() {
			assert.Equal(t, branch, rootCheckout.branch)
			assert.Equal(t, advanced, rootCheckout.head)
		}
		_, stderr, err := f.execute("task", "run", taskID)
		require.NoError(t, err, stderr)
		assert.Contains(t, stderr, "◆ PREPARATION · resumed\n  ✓ Reset checkout to "+advanced[:7]+" in "+taskWorkflowRepoRoot+"\n")
		assert.NotContains(t, stderr, "Created branch")
		assert.NotContains(t, stderr, "Created worktree")
		assert.NotContains(t, stderr, "Marked task in progress", "active task metadata migration must not report activation")
		require.ErrorContains(t, publishErr, taskID+" owning repo-root metadata")
		assert.Equal(t, newer, repo.originHeads["main"])
		assert.NotContains(t, rootCheckout.files, "publish.txt")

		final, updatedTask := f.loadFinalTask(taskID)
		assert.Equal(t, taskWorkflowRepoRoot, updatedTask.OrpheusMetadata().Worktree)
		assert.Equal(t, branch, updatedTask.OrpheusMetadata().Branch)
		assert.Equal(t, branch, rootCheckout.branch)
		assert.Equal(t, advanced, rootCheckout.head)
		assert.Equal(t, advanced, final.BaselineCommit)
		assert.Nil(t, repo.worktrees[wtDir])
		assert.Len(t, git.resolutions, 4, "initial setup, obstructed resolution, saved target and publisher setup; retry never re-fetches")
		require.Len(t, f.agent.launches, 3)
		assert.Equal(t, taskWorkflowRepoRoot, f.agent.launches[2].dir)
		require.Len(t, final.Runs, 2)
		assert.Equal(t, "custom-impl", final.Runs[1].Execution.Profile)
	})

	t.Run("same mode refuses wrong branch and partial worktree retry verifies registration", func(t *testing.T) {
		f := newCommandWorkflow(t).withTaskRunner()
		taskID := f.withOpenTask()
		repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"app.txt": "base\n"})
		f.configureImplementer("implementer", agent.Profile{Command: "unused-agent"})
		git := &resetFixtureGit{memoryWorktreeRepo: repo}
		f.options.Dependencies.DispatchGit = git
		f.options.Dependencies.OutputGit = git
		f.options.Dependencies.AgentGit = git
		f.options.Dependencies.ReviewCandidateGit = git

		branch, _ := f.expectedTarget(taskID)
		f.agent.outcomes = []semanticAgentOutcome{{exitWithoutCompletion: true}}
		f.mustExecute("task", "run", taskID)
		wt := f.requireTaskWorktree(repo, taskID)
		wt.write("untracked.txt", "operator scratch\n")
		wtHead := wt.head

		_, _, err := f.executeWithInput("y\n", "task", "reset", taskID)
		require.NoError(t, err)
		wt.branch = "operator"
		_, _, err = f.execute("task", "run", taskID)
		require.ErrorContains(t, err, "operator")
		assert.Empty(t, git.applies, "wrong branch must not be reset")
		assert.Equal(t, "operator scratch\n", wt.files["untracked.txt"], "wrong branch must not discard untracked files")
		assert.Equal(t, wtHead, wt.head)

		// Now switch to repo-root migration and test partial directory + stale registration recovery.
		wt.branch = branch
		for _, partial := range []bool{false, true} {
			t.Run(fmt.Sprintf("partial_dir_%t", partial), func(t *testing.T) {
				f2 := newCommandWorkflow(t).withTaskRunner()
				id2 := f2.withOpenTask()
				repo2 := f2.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"app.txt": "base\n"})
				f2.configureImplementer("implementer", agent.Profile{Command: "unused-agent"})
				git2 := &resetFixtureGit{memoryWorktreeRepo: repo2}
				f2.options.Dependencies.DispatchGit = git2
				f2.options.Dependencies.OutputGit = git2
				f2.options.Dependencies.AgentGit = git2
				f2.options.Dependencies.ReviewCandidateGit = git2

				branch2, wtDir2 := f2.expectedTarget(id2)
				f2.agent.outcomes = []semanticAgentOutcome{{exitWithoutCompletion: true}}
				f2.mustExecute("task", "run", id2)
				previousHead := f2.requireTaskWorktree(repo2, id2).head

				_, _, err := f2.executeWithInput("y\n", "task", "reset", id2, "--repo-root")
				require.NoError(t, err)
				targetCommit := repo2.advanceOriginMain("reset target")
				git2.partialMigrationError = errors.New("interrupted after remove")
				_, _, err = f2.execute("task", "run", id2)
				require.ErrorIs(t, err, git2.partialMigrationError)
				git2.partialMigrationError = nil

				// Simulate lingering partial dir and/or stale registration left by interrupted removal.
				if partial {
					git2.partialDir = wtDir2
				}
				git2.staleRegistration = &gitmeta.Worktree{Path: wtDir2, Branch: branch2, Head: previousHead}
				_, _, err = f2.execute("task", "run", id2)
				require.ErrorContains(t, err, "expected recorded reset target")
				assert.NotNil(t, git2.staleRegistration)

				git2.staleRegistration.Head = targetCommit
				git2.obstruction = errors.New("ignored operator file")
				_, _, err = f2.execute("task", "run", id2)
				require.ErrorIs(t, err, git2.obstruction)
				assert.NotNil(t, git2.staleRegistration)

				git2.obstruction = nil
				f2.agent.outcomes = []semanticAgentOutcome{{exitWithoutCompletion: true}}
				f2.mustExecute("task", "run", id2)
				assert.Empty(t, git2.partialDir)
				assert.Nil(t, git2.staleRegistration)
				assert.Equal(t, branch2, repo2.worktrees[taskWorkflowRepoRoot].branch)
				assert.Equal(t, targetCommit, repo2.worktrees[taskWorkflowRepoRoot].head)
			})
		}
	})
}
