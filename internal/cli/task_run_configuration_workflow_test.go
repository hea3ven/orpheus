//go:build integration

package cli_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowRepoAddInheritsGlobalSummaryStyleInAgentContext(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	fixture.setConfig("publication", map[string]any{"summary_guidance_style": registry.SummaryGuidanceStyleCapitalized})
	taskID := fixture.withOpenTask()
	fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.withAgentExitingWithoutCompletion(1)
	fixture.agent.outcomes[0].captureContext = true

	fixture.mustExecute("task", "run", taskID)

	final := fixture.loadFinalRegistry()
	require.Len(t, final.Repos, 1)
	assert.Empty(t, final.Repos[0].SummaryGuidanceStyle, "registration must preserve global inheritance")
	require.Len(t, fixture.agent.contexts, 1)
	context := fixture.agent.contexts[0]
	assert.Contains(t, context, "- ID: "+taskID+"\n")
	assert.Contains(t, context, "- Title: An open task\n")
	assert.Contains(t, context, "Use one capitalized plain-English summary line")
}
