//go:build integration

package cli_test

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/cli"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRejectsClosedTaskWithoutChangingRecordedState(t *testing.T) {
	item := aClosedTask("op-closed")
	fixture := newTaskWorkflowFixture(t, item)
	fixture.withCompletedRunAndPassedReview(item.ID)
	before, beforeTask := fixture.loadFinalTask(item.ID)
	priorSetups := len(fixture.git.setups)

	stdout, stderr, err := fixture.execute("task", "run", item.ID)

	require.ErrorContains(t, err, "task is closed")
	assert.Empty(t, stdout)
	assert.Empty(t, stderr)
	final, finalTask := fixture.loadFinalTask(item.ID)
	assert.Equal(t, before, final)
	assert.Equal(t, beforeTask, finalTask)
	assert.Len(t, fixture.git.setups, priorSetups)
	assert.Empty(t, fixture.agent.launches)
	assert.Empty(t, fixture.backend.markCalls)
}

func TestIntegrationWorkflowTaskRunMissingExternalReferenceBlocksSetup(t *testing.T) {
	for _, source := range []string{"repository", "global"} {
		t.Run(source, func(t *testing.T) {
			fixture := newTaskWorkflowFixture(t, anOpenTask("op-reference"))
			template := "[{{external_ref}}] {{summary}}"
			if source == "global" {
				fixture.setConfig("publication", map[string]any{"title_template": template})
			} else {
				repo := taskWorkflowRepository()
				repo.TitleTemplate = template
				fixture.withRegisteredRepos(repo)
			}

			statusOutput, statusStderr, statusErr := fixture.execute("status", "--no-truncate")
			require.NoError(t, statusErr)
			stdout, stderr, err := fixture.execute("task", "run", "op-reference")

			assert.Contains(t, statusOutput, "op-reference")
			assert.Contains(t, statusOutput, "missing required external reference")
			assert.Empty(t, statusStderr)
			assert.ErrorContains(t, err, "missing required external reference")
			assert.ErrorContains(t, err, "orpheus task edit op-reference --external-ref <reference>")
			assert.Empty(t, stdout)
			assert.Empty(t, stderr)
			final, _ := fixture.loadFinalTask("op-reference")
			fixture.assertDispatchDidNotStart(final)
		})
	}
}

func TestIntegrationWorkflowTaskRunReleasesMutationLockDuringAgentAndReacquiresForFinish(t *testing.T) {
	fixture := newTaskWorkflowFixture(t, anOpenTask("op-lock"))
	fixture.withAgentExitingWithoutCompletion(1)
	fixture.agent.afterStart = func() error {
		// Acquiring here also verifies the launch/child-PID lock has been released.
		holdMutationLock(t, fixture.paths)
		return nil
	}

	_, stderr, err := fixture.execute("task", "run", "op-lock")

	assert.ErrorIs(t, err, os.ErrExist)
	assert.ErrorContains(t, err, "record phase result")
	assert.Contains(t, stderr, "-- STEP: implement (agent) --")
	final, _ := fixture.loadFinalTask("op-lock")
	require.Len(t, final.Runs, 1)
	assert.Equal(t, taskstate.RunStatusRunning, final.Runs[0].Status)
	assert.Equal(t, 4242, final.Runs[0].Execution.ChildPID)
	assertEventTypes(t, final.Events, taskstate.EventWorkPrepared, taskstate.EventRunStarted)
}

func TestIntegrationWorkflowTaskRunAgentStartFailureRecordsFailedStartWithoutChildPID(t *testing.T) {
	fixture := newTaskWorkflowFixture(t, anOpenTask("op-start"))
	fixture.configureImplementer("missing", agent.Profile{Command: "missing-agent"})
	startErr := &agentexec.StartError{Name: "missing", Err: errors.New("missing executable")}
	fixture.agent.outcomes = []semanticAgentOutcome{{startFailure: startErr}}
	captures := 0
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		captures++
		return aCapturedPiUsage()
	}

	stdout, stderr, err := fixture.execute("task", "run", "op-start")

	assert.ErrorIs(t, err, startErr)
	assert.Zero(t, captures)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "-- STEP: implement (agent) --")
	final, _ := fixture.loadFinalTask("op-start")
	require.Len(t, final.Runs, 1)
	assert.Equal(t, taskstate.RunStatusFailed, final.Runs[0].Status)
	assert.Zero(t, final.Runs[0].Execution.ChildPID)
	assert.NotNil(t, final.Runs[0].Execution.FinishedAt)
	assertEventTypes(t, final.Events, taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventRunStartFailed)
	assert.Contains(t, final.Events[2].Error, "missing executable")
}

func TestIntegrationWorkflowTaskRunHeaderFailurePreventsLaunchAndRecordsFailedStart(t *testing.T) {
	fixture := newTaskWorkflowFixture(t, anOpenTask("op-header"))
	fixture.configureImplementer("recorder", agent.Profile{Command: "unused-agent"})
	captures := 0
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		captures++
		return aCapturedPiUsage()
	}
	command := cli.NewRootCommandWithOptions(fixture.options)
	command.SetIn(bytes.NewReader(nil))
	command.SetOut(new(bytes.Buffer))
	command.SetErr(unavailableOutput{})
	command.SetArgs([]string{"task", "run", "op-header"})

	err := command.Execute()

	assert.ErrorContains(t, err, "render workflow context")
	assert.ErrorContains(t, err, "output unavailable")
	assert.Zero(t, captures)
	assert.Empty(t, fixture.agent.launches)
	final, _ := fixture.loadFinalTask("op-header")
	require.Len(t, final.Runs, 1)
	assert.Equal(t, taskstate.RunStatusFailed, final.Runs[0].Status)
	assert.NotNil(t, final.Runs[0].Execution.FinishedAt)
	assertEventTypes(t, final.Events, taskstate.EventWorkPrepared, taskstate.EventRunStarted, taskstate.EventRunStartFailed)
	assert.Contains(t, final.Events[2].Error, "output unavailable")
}

func (f *taskWorkflowFixture) withBackendTarget(id, branch, dir string) {
	f.t.Helper()
	item := f.backend.tasks[id]
	item.Metadata = taskmodel.Metadata{taskmodel.MetadataBranch: branch, taskmodel.MetadataWorktree: dir}
	f.backend.tasks[id] = item
}

func (f *taskWorkflowFixture) assertDispatchDidNotStart(final taskstate.TaskState) {
	f.t.Helper()
	assert.Empty(f.t, final.Runs)
	assert.Empty(f.t, final.Events)
	assert.Empty(f.t, f.git.repoRootSetups)
	assert.Empty(f.t, f.git.worktreeSetups)
	assert.Empty(f.t, f.agent.launches)
	assert.Empty(f.t, f.backend.markCalls)
}

type unavailableOutput struct{}

func (unavailableOutput) Write([]byte) (int, error) { return 0, errors.New("output unavailable") }
