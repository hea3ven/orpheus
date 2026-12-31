package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPreparedExecutionIsolatesFrozenSelection(t *testing.T) {
	config := agent.Config{
		Defaults: agent.AgentDefaults{Implementer: "implementer"},
		Agents: map[string]agent.Profile{
			"implementer": {Command: "implementer-agent", Args: []string{"{{session_name}}", "{{prompt}}"}},
			"selected":    {Command: "selected-agent", Args: []string{"{{session_name}}", "{{prompt}}"}},
		},
	}
	prepared, err := agent.PrepareImplementation(config, agent.ImplementationPreparation{SessionName: "Feature"})
	require.NoError(t, err)
	execution := prepared.Execution()
	execution.StartedAt = time.Now().UTC()
	execution.Args[0] = "changed recorded copy"
	config.Defaults.Implementer = "selected"
	config.Agents["implementer"] = agent.Profile{Command: "changed-after-preparation"}

	var launches, captures int
	launcher := executionLauncherFunc(func(_ context.Context, command agentexec.Command, opts agentexec.LaunchOptions) error {
		launches++
		assert.Equal(t, "implementer-agent", command.Command)
		assert.Equal(t, "Feature", command.Args[0])
		require.NoError(t, opts.OnStart(4321))
		opts.OnExit(agentexec.ProcessExit{PID: 4321, Code: 0, At: time.Now().UTC()})
		return nil
	})

	result := prepared.Run(context.Background(), launcher, agent.PreparedRunOptions{
		Execution: execution, Workdir: "/fixture/task", Branch: "orpheus/op-1",
		CaptureUsage: func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
			captures++
			return executionCapturedUsage()
		},
	})

	require.NoError(t, result.Err)
	assert.Equal(t, 1, launches)
	assert.Equal(t, 1, captures)
}
