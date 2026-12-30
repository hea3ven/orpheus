//go:build workflow

package cli_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskStartConfigAndPersistedOverridesAcrossPausesAndRetries(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	f.backend = f.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	depID := f.createOpenTask("Prerequisite")
	blockedID := f.createOpenTask("Blocked task", "--blocked-by", depID)
	taskID := f.createOpenTask("Configured task")
	prTaskID := f.createOpenTask("Unexpected PR task")
	prTask := f.backend.tasks[prTaskID]
	prTask.Metadata = taskmodel.Metadata{taskmodel.MetadataPRURL: "https://example.test/pr/99"}
	f.backend.tasks[prTaskID] = prTask
	epicID := f.createOpenTask("Epic", "--type", "epic")
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
	f.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)

	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "default-impl"}, map[string]agent.Profile{
		"default-impl": {Command: "default-agent", Args: []string{"default", "{{prompt}}"}},
		"custom-impl":  {Command: "custom-agent", Args: []string{"custom", "{{prompt}}"}},
		"alt-impl":     {Command: "alt-agent", Args: []string{"alt", "{{prompt}}"}},
	})
	script := f.withReviewCommands()
	strictCheck := script.check("strict-check", checkResult{code: 7}, checkResult{code: 7})
	f.pipelines("default-pipe", map[string][]map[string]any{
		"default-pipe": {{"kind": "check", "name": "default-check", "command": "must-not-run"}},
		"standard":     {{"kind": "manual", "name": "standard-approval"}},
		"strict":       {{"kind": "check", "name": "strict-check", "command": strictCheck}, {"kind": "manual", "name": "approval"}},
		"quick":        {{"kind": "manual", "name": "quick-review"}},
	})
	f.budget(4)
	f.mustExecute("repo", "config", "set", "alpha", "review-pipeline", "standard")
	f.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.fast", "quick")

	// task start rejects ineligible, unexpected PR metadata, and unknown profile/pipeline before any effects.
	_, _, err := f.execute("task", "start", blockedID)
	require.ErrorContains(t, err, "blocked by "+depID)
	_, _, err = f.execute("task", "start", prTaskID)
	require.ErrorContains(t, err, "orpheus.pr_url=https://example.test/pr/99")
	_, _, err = f.execute("task", "start", taskID, "--agent", "missing")
	require.ErrorContains(t, err, `agent profile "missing" is not configured`)
	_, _, err = f.execute("task", "start", taskID, "--pipeline", "missing")
	require.ErrorContains(t, err, `review pipeline "missing" does not match a configured review pipeline`)
	_, _, err = f.execute("task", "start", taskID, "--integration-flow=invalid")
	require.ErrorContains(t, err, "integration_flow")
	assert.Len(t, repo.worktrees, 1, "failed task start does not touch Git")

	_, _, err = f.execute("task", "start", epicID, "--pr-draft=false")
	require.ErrorContains(t, err, "only to tasks, not epics")

	// task config rejects unstarted tasks, epics, and missing flags.
	_, _, err = f.execute("task", "config", taskID)
	require.ErrorContains(t, err, "specify at least one of")
	_, _, err = f.execute("task", "config", taskID, "--agent", "custom-impl")
	require.ErrorContains(t, err, "task has no active workflow")
	_, _, err = f.execute("task", "config", epicID, "--agent", "custom-impl")
	require.ErrorContains(t, err, "epics do not have a task workflow")

	// task run rejects removed setup/override flags.
	for _, flag := range [][]string{{"--repo-root"}, {"--interactive"}, {"--agent", "custom-impl"}, {"--pipeline", "strict"}} {
		_, _, err = f.execute(append([]string{"task", "run", taskID}, flag...)...)
		require.ErrorContains(t, err, "unknown flag:")
	}

	// task start persists intent-only workflow without Git or task-source mutation.
	f.options.Environment["ORPHEUS_EXPERIMENT_REVIEW_SCOPE"] = "incremental"
	stdout, stderr := f.mustExecute("task", "start", taskID, "--repo-root", "--interactive", "--agent", "custom-impl", "--pipeline", "fast", "--integration-flow", "direct-merge", "--pr-draft=false")
	assert.Empty(t, stderr)
	assert.Contains(t, stdout, "Task "+taskID+" started")
	assert.Len(t, repo.worktrees, 1, "task start does not create worktrees")
	assert.Empty(t, f.backend.markCalls, "task start does not activate task in source")

	startedState, startedTask := f.loadFinalTask(taskID)
	assert.Equal(t, taskmodel.StatusOpen, startedTask.Status)
	require.NotNil(t, startedState.Work)
	require.Len(t, startedState.Work.Workflows, 1)
	assert.Empty(t, startedState.Work.Workflows[0].Phases)
	assert.Equal(t, work.WorkflowConfig{
		WorkDirectory:   work.WorkDirectoryRepoRoot,
		Implementer:     "custom-impl",
		Interactive:     true,
		ReviewPipeline:  "fast",
		IntegrationFlow: "direct-merge", PRDraft: new(false),
	}, startedState.Work.Workflows[0].Config)
	assert.Equal(t, map[string]string{"review_scope": "incremental"}, startedState.Work.Workflows[0].Experiments)

	// Re-starting an already started task is refused.
	_, _, err = f.execute("task", "start", taskID)
	require.ErrorContains(t, err, "task already has an active workflow")

	// task show workflow (text and JSON) exposes recorded workflow config.
	wfText, _ := f.mustExecute("task", "show", "workflow", taskID)
	assert.Contains(t, wfText, "Work directory: repo_root")
	assert.Contains(t, wfText, "Implementer: custom-impl")
	assert.Contains(t, wfText, "Interactive: true")
	assert.Contains(t, wfText, "Review pipeline: fast")
	assert.Contains(t, wfText, "Integration flow: direct-merge")
	assert.Contains(t, wfText, "PR draft: false")
	assert.Contains(t, wfText, "Experiment: review_scope=incremental")
	wfJSON := readWorkflowInspection(t, f.workflowFixture, taskID)
	assert.Equal(t, map[string]any{"review_scope": "incremental"}, wfJSON["experiments"])
	assert.Equal(t, map[string]any{
		"work_directory":   "repo_root",
		"implementer":      "custom-impl",
		"interactive":      true,
		"review_pipeline":  "fast",
		"integration_flow": "direct-merge", "pr_draft": false,
	}, wfJSON["config"])

	// status and task list project started-but-unprepared tasks as Ready to run, not Idle or Needs attention.
	statusOut, _ := f.mustExecute("status", "--no-truncate")
	assert.Contains(t, tableRowForTask(statusOut, taskID), "Ready")
	listOut, _ := f.mustExecute("task", "list", "--status", "ready")
	assert.Contains(t, listOut, taskID)
	listAttention, _ := f.mustExecute("task", "list", "--status", "needs-attention")
	assert.NotContains(t, listAttention, taskID)

	// Before preparation, task config can toggle --repo-root and update/clear --agent and --pipeline.
	f.options.Environment["ORPHEUS_EXPERIMENT_REVIEW_SCOPE"] = "invalid"
	_, _, err = f.execute("task", "config", taskID, "--integration-flow=pull-request", "--pr-draft=maybe")
	require.ErrorContains(t, err, "--pr-draft")
	preserved, _ := f.loadFinalTask(taskID)
	assert.Equal(t, startedState.Work, preserved.Work)
	f.mustExecute("task", "config", taskID, "--repo-root=false", "--pipeline", "strict", "--integration-flow=pull-request", "--pr-draft", "true")
	f.mustExecute("task", "config", taskID, "--repo-root")
	cfgAfterPrePrep, _ := f.loadFinalTask(taskID)
	assert.Equal(t, work.WorkflowConfig{
		WorkDirectory:   work.WorkDirectoryRepoRoot,
		Implementer:     "custom-impl",
		Interactive:     true,
		ReviewPipeline:  "strict",
		IntegrationFlow: "pull-request", PRDraft: new(true),
	}, cfgAfterPrePrep.Work.ActiveWorkflow().Config)
	assert.Equal(t, map[string]string{"review_scope": "incremental"}, cfgAfterPrePrep.Work.ActiveWorkflow().Experiments)

	// task run prepares repo-root, activates task source, runs custom-impl, and enters strict review (pauses on failing check).
	f.implementerEditsAndHandsOff(repo, func(w *memoryWorktree) { w.write("filters.conf", "v1\n") })
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: "default-impl"}, map[string]agent.Profile{
		"default-impl": {Command: "default-agent", Args: []string{"default", "{{prompt}}"}},
		"custom-impl":  {Command: "custom-agent", Args: []string{"custom", "{{prompt}}"}},
		"alt-impl":     {Command: "alt-agent", Args: []string{"alt", "{{prompt}}"}},
	})
	// The reservation and child identity are durable before the agent can
	// acquire ownership. Its supervisor must adopt intervening commits.
	f.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) { return agentexec.ProcessLive, nil }
	f.agent.afterStart = func() error {
		running, _ := f.loadFinalTask(taskID)
		require.Len(t, running.Runs, 1)
		require.Positive(t, running.Runs[0].Execution.SupervisorPID)
		require.Equal(t, 4242, running.Runs[0].Execution.ChildPID)
		f.mustExecute("task", "edit", taskID, "--title", "Updated during execution")
		f.mustExecute("task", "config", taskID, "--agent", "alt-impl", "--interactive=false")
		_, _, err := f.execute("task", "cancel", taskID)
		require.ErrorContains(t, err, "implementation execution is live")
		return nil
	}
	_, stderr = f.run("p\n", "task", "run", taskID)
	f.agent.afterStart = nil
	assert.Contains(t, stderr, "    ⏸ Decision paused\n      Resume with: orpheus task run "+taskID+"\n")
	afterFirstRun, activeTask := f.loadFinalTask(taskID)
	assert.Equal(t, taskmodel.StatusInProgress, activeTask.Status)
	assert.Equal(t, "Updated during execution", activeTask.Title)
	assert.Equal(t, "alt-impl", afterFirstRun.Work.ActiveWorkflow().Config.Implementer)
	assert.Equal(t, taskWorkflowRepoRoot, afterFirstRun.Work.ActiveWorkflow().Context().Directory)
	require.Len(t, afterFirstRun.Runs, 1)
	assert.Equal(t, "custom-impl", afterFirstRun.Runs[0].Execution.Profile)
	assert.True(t, afterFirstRun.Runs[0].Execution.Interactive)
	assert.Contains(t, f.agent.contexts[0], "- **Interaction:** interactive")
	require.Len(t, afterFirstRun.Reviews, 1)
	assert.Equal(t, "strict", afterFirstRun.Reviews[0].Pipeline)

	// Once preparation established a checkout, --repo-root changes are rejected.
	for _, flag := range []string{"--repo-root", "--repo-root=false"} {
		_, _, err = f.execute("task", "config", taskID, flag)
		require.ErrorContains(t, err, "--repo-root cannot be changed once preparation has established a checkout")
	}

	// The update made during execution applies to repair, not to the existing reservation.
	f.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "v2\n") })
	_, stderr = f.run("k\np\n", "task", "run", taskID)
	assert.Contains(t, stderr, "    ⏸ Decision paused\n      Resume with: orpheus task run "+taskID+"\n")

	afterRepair, _ := f.loadFinalTask(taskID)
	require.Len(t, afterRepair.Runs, 2)
	assert.Equal(t, "alt-impl", afterRepair.Runs[1].Execution.Profile)
	assert.False(t, afterRepair.Runs[1].Execution.Interactive)
	require.Len(t, afterRepair.Reviews, 2)
	assert.Equal(t, "strict", afterRepair.Reviews[1].Pipeline, "persisted pipeline survives pause and repair")

	// Clearing overrides before send-back keeps the paused attempt on its recorded pipeline
	// while restoring defaults for the subsequent repair and fresh review.
	f.mustExecute("task", "config", taskID, "--agent", "", "--pipeline", "", "--integration-flow=", "--pr-draft=")
	clearedJSON := readWorkflowInspection(t, f.workflowFixture, taskID)
	assert.Equal(t, map[string]any{
		"work_directory":   "repo_root",
		"implementer":      nil,
		"interactive":      false,
		"review_pipeline":  nil,
		"integration_flow": nil, "pr_draft": nil,
	}, clearedJSON["config"])

	f.queueRepair(repo, aRepairCompletion(), func(w *memoryWorktree) { w.write("filters.conf", "v3\n") })
	stdout, stderr = f.run("k\na\n", "task", "run", taskID)
	assert.Contains(t, stdout, "Recorded completion for "+taskID)
	assert.Contains(t, stderr, "◆ REVIEW · resumed\n  Attempt: 2\n")
	assert.Contains(t, stderr, "◆ PUBLICATION\n")

	afterCleared, _ := f.loadFinalTask(taskID)
	require.Len(t, afterCleared.Runs, 3)
	assert.Equal(t, "default-impl", afterCleared.Runs[2].Execution.Profile, "cleared --agent restores default implementer")
	require.Len(t, afterCleared.Reviews, 3)
	assert.Equal(t, "strict", afterCleared.Reviews[1].Pipeline, "paused review keeps its recorded pipeline")
	assert.Equal(t, "standard", afterCleared.Reviews[2].Pipeline, "cleared --pipeline restores repository default for fresh repair review")
	require.Len(t, afterCleared.Reviews[2].Steps, 1)
	assert.Equal(t, "standard-approval", afterCleared.Reviews[2].Steps[0].Name)
	assert.Equal(t, taskstate.ReviewStatusPassed, afterCleared.Reviews[2].Status)
	assert.Equal(t, map[string]string{"review_scope": "incremental"}, afterCleared.Work.ActiveWorkflow().Experiments)
}

func TestIntegrationWorkflowLegacyFormat3StateWithoutConfigAdvancesWithDefaults(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, map[string]string{"filters.conf": "all\n"})
	branch, dir := f.expectedTarget(taskID)
	require.NoError(t, repo.CreateBranch(t.Context(), repo.root, branch, "refs/heads/main"))
	require.NoError(t, repo.AddWorktree(t.Context(), repo.root, dir, branch))
	checkout := repo.worktrees[dir]
	baseline := checkout.head
	baselineRef := "refs/orpheus/baselines/616c706861/legacy/0"
	repo.refs[baselineRef] = baseline
	require.NoError(t, f.backend.MarkInProgress(t.Context(), taskID, branch, dir))

	legacyYAML := "format_version: 3\nstate:\n  version: 1\n  repository_id: alpha\n  task_id: " + taskID + "\n  workflows:\n    - reset_requested_at: null\n      experiments: null\n      publication: null\n      review_contracts: null\n      threads: null\n      phases:\n        - kind: preparation\n          value:\n            reset_target: null\n            context:\n              directory: " + dir + "\n              task_branch: " + branch + "\n              checkpoint_ref: " + baselineRef + "\n              baseline:\n                commit: " + baseline + "\n                tree: " + memoryTreeID(map[string]string{"filters.conf": "all\n"}) + "\n            established_at: 2026-01-01T12:00:00Z\n"
	decoded, err := workstate.Decode([]byte(legacyYAML))
	require.NoError(t, err)
	decoded.Version = 0
	_, err = workstate.NewStore(f.paths).Save(decoded, 0)
	require.NoError(t, err)

	f.withAgentExitingWithoutCompletion(1)
	f.mustExecute("task", "run", taskID)

	final, _ := f.loadFinalTask(taskID)
	require.Len(t, final.Runs, 1)
	assert.Equal(t, taskstate.RunStatusSucceeded, final.Runs[0].Status)
	wfJSON := readWorkflowInspection(t, f.workflowFixture, taskID)
	assert.Equal(t, map[string]any{
		"work_directory":   "worktree",
		"implementer":      nil,
		"interactive":      false,
		"review_pipeline":  nil,
		"integration_flow": nil, "pr_draft": nil,
	}, wfJSON["config"])
}
