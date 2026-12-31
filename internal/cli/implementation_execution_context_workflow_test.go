//go:build workflow

package cli_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunConfiguredDefaultPreservesLaunchContextAndAuditFacts(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	const title = "Add search filters"
	taskID := fixture.createOpenTask(title)
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.options.Environment["ORPHEUS_EXPERIMENT_AGENT_CONTEXT"] = "invalid"
	fixture.options.Environment["XDG_CONFIG_HOME"] = "/fixture/ignored-config"
	fixture.options.Environment["XDG_DATA_HOME"] = "/fixture/ignored-data"
	fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("filters.conf", "alpha\n") })
	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "selected"}, map[string]agent.Profile{
		"decoy": {Command: "must-not-run"},
		"selected": {
			Command: "unused-agent", PromptAppend: " \n\t ",
			Args: []string{"--literal", "keep this argument", "--name", "{{session_name}}", "--prompt", "{{prompt}}"},
		},
	})
	branch, worktree := fixture.expectedTarget(taskID)
	session := "Implementing " + taskID + " " + title
	wantArgs := []string{"--literal", "keep this argument", "--name", session, "--prompt", agent.RenderBootstrapPrompt()}

	_, stderr, err := fixture.execute("task", "run", taskID)
	require.NoError(t, err, "task run; stderr: %s", stderr)

	launch := fixture.onlyAgentLaunch()
	is.Equal("selected", launch.command.Name)
	is.Equal("unused-agent", launch.command.Command)
	is.Equal(worktree, launch.dir)
	is.False(launch.hasStdin, "non-interactive implementation must not attach stdin")
	require.Equal(t, wantArgs, launch.command.Args)
	for key, want := range map[string]string{
		"ORPHEUS_REPO_ID": "alpha", "ORPHEUS_TASK_ID": taskID,
		"ORPHEUS_BRANCH": branch, "ORPHEUS_WORKTREE": worktree,
		"ORPHEUS_WORKFLOW": "0", "ORPHEUS_PHASE": "1",
		"ORPHEUS_AGENT_PURPOSE": "implementation",
		"ORPHEUS_AGENT_PROMPT":  agent.RenderBootstrapPrompt(),
		"XDG_CONFIG_HOME":       commandWorkflowRoot(t),
		"XDG_DATA_HOME":         commandWorkflowRoot(t),
	} {
		is.Equal(want, launch.environment[key], "environment variable %s", key)
	}
	for _, excluded := range []string{
		"ORPHEUS_REVIEW_ATTEMPT", "ORPHEUS_REVIEW_STEP", "ORPHEUS_STEP_INDEX",
		"ORPHEUS_CONFLICT_FILES", "ORPHEUS_BRANCH_SYNC_INDEX",
	} {
		is.NotContains(launch.environment, excluded)
	}
	is.Equal("/fixture/ignored-config", fixture.options.Environment["XDG_CONFIG_HOME"], "caller environment is unchanged")
	is.Equal("/fixture/ignored-data", fixture.options.Environment["XDG_DATA_HOME"], "caller environment is unchanged")
	assertBootstrapPromptOmitsTaskDetails(t, launch.command.Args[5], title)
	require.Len(t, fixture.agent.contexts, 1)
	is.Contains(fixture.agent.contexts[0], "- **Task:** `"+taskID+"` | "+title)
	is.Contains(fixture.agent.contexts[0], "Work in the checkout and branch where Orpheus launched you.")
	is.NotContains(fixture.agent.contexts[0], worktree)
	finalState, finalTask := fixture.loadFinalTask(taskID)
	is.Equal(map[string]string{"review_scope": "full"}, finalState.Work.ActiveWorkflow().Experiments)
	assertPersistedTaskTarget(t, finalState, finalTask, branch, worktree)

	require.Len(t, finalState.Runs, 1)
	execution := finalState.Runs[0].Execution
	is.Equal("selected", execution.Agent)
	is.Equal("selected", execution.Profile)
	is.False(execution.Interactive)
	is.Nil(execution.Launch, "ordinary implementation must not acquire an implicit resume")
	is.Contains(fixture.agent.contexts[0], "- **Interaction:** non-interactive")
	is.Equal("unused-agent", execution.Command)
	is.Equal(session, execution.SessionName)
	is.Equal(wantArgs, execution.Args)
	is.Equal(taskstate.RunStatusSucceeded, execution.Status)
	is.Equal(4242, execution.ChildPID)
	is.Positive(execution.SupervisorPID)
	is.False(execution.StartedAt.IsZero())
	is.NotNil(execution.FinishedAt)

	events := finalState.Events
	wantEvents := []struct {
		kind    taskstate.EventType
		attempt int
		status  taskstate.RunStatus
	}{
		{kind: taskstate.EventWorkPrepared},
		{kind: taskstate.EventRunStarted, attempt: 1, status: taskstate.RunStatusRunning},
		{kind: taskstate.EventCompletionRecorded, attempt: 1, status: taskstate.RunStatusRunning},
		{kind: taskstate.EventRunFinished, attempt: 1, status: taskstate.RunStatusSucceeded},
	}
	require.Len(t, events, len(wantEvents))
	for i, want := range wantEvents {
		is.Equal(want.kind, events[i].Type, "event %d", i)
		is.Equal(want.attempt, events[i].Attempt, "event %d", i)
		is.Equal(want.status, events[i].Status, "event %d", i)
	}
}
