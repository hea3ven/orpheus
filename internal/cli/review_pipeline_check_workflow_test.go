//go:build integration

package cli_test

import (
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewPipelineRestartedCheckRetainsFindingNumberThroughCLI(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	script := fixture.withReviewCommands()
	check := script.check("check", checkResult{code: 7}, checkResult{code: 7})
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "unit", "command": check}}})

	stdout, stderr := fixture.run("r\np\n", "task", "run", taskID)

	is.Empty(stdout)
	is.Equal(2, strings.Count(stderr, "Finding 1:"))
	is.Contains(stderr, "    ⏸ Decision paused\n      Resume with: orpheus task run "+taskID+"\n")
	is.Equal([]string{"  ◇ 1/1 · unit · check", "  ◇ 1/1 · unit · check · attempt 2"}, extractStepHeadings(stderr))
	is.Equal([]string{"check", "check"}, script.checkCalls)
	latest := loadLatestReview(t, fixture, taskID)
	is.Equal(taskstate.ReviewStatusWaitingForAutomatedDecision, latest.Status)
	must.Len(latest.Steps, 2)
	must.Len(latest.Findings, 2)
	is.True(latest.Findings[0].Superseded)
	is.NotEqual(latest.Findings[0].Address, latest.Findings[1].Address, "restart retains distinct native reporting ownership")
	is.Equal("unit", latest.Findings[0].Step)
}
