//go:build integration

package cli_test

import (
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewPipelineRestartedStepRetainsFindingNumberThroughCLI(t *testing.T) {
	for _, kind := range []string{"check", "agent_review"} {
		t.Run(kind, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			var fixture *taskWorkflowFixture
			var script *reviewCommandScript
			var taskID string
			if kind == "check" {
				fixture = newCommandWorkflow(t).withTaskRunner()
				taskID, _ = fixture.withCapturedImplementation()
				script = fixture.withReviewCommands()
			} else {
				taskID = "op-retry-number"
				legacy := newReviewWorkflowFixture(t, taskID, "Retry numbering", "Keep blocker numbering stable.")
				fixture, script = legacy.taskWorkflowFixture, legacy.reviewCommandScript
				legacy.reviewers(
					semanticAgentOutcome{findings: []taskstate.ReviewFinding{{Type: taskstate.FindingTypeBlocking, Title: "Stale blocker", Description: "Discard on restart.", SuggestedAction: "Restart the review."}}},
					semanticAgentOutcome{findings: []taskstate.ReviewFinding{{Type: taskstate.FindingTypeBlocking, Title: "Current blocker", Description: "Keep the new result.", SuggestedAction: "Fix the current defect."}}},
				)
			}
			step := map[string]any{"kind": kind, "name": "unit"}
			if kind == "check" {
				step["command"] = script.check("check", checkResult{code: 7}, checkResult{code: 7})
			}
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {step}})

			stdout, stderr := fixture.run("r\np\n", "task", "run", taskID)

			if kind == "check" {
				is.Empty(stdout)
			} else {
				is.Equal(2, strings.Count(stdout, "Recorded blocking review finding 1 for op-retry-number."))
			}
			is.Equal(2, strings.Count(stderr, "Finding 1:"))
			is.Contains(stderr, "Automated blocker decisions for "+taskID+" are paused; resume with `orpheus task run "+taskID+"`.")
			if kind == "check" {
				is.Equal([]string{"check", "check"}, script.checkCalls)
			} else {
				must.Len(fixture.agent.launches, 2)
				is.Equal("review-agent", fixture.agent.launches[0].command.Command)
				is.Equal("review-agent", fixture.agent.launches[1].command.Command)
			}
			latest := loadLatestReview(t, fixture, taskID)
			is.Equal(taskstate.ReviewStatusWaitingForAutomatedDecision, latest.Status)
			must.Len(latest.Steps, 2)
			must.Len(latest.Findings, 2)
			is.True(latest.Findings[0].Superseded)
			is.NotEqual(latest.Findings[0].Address, latest.Findings[1].Address, "restart retains distinct native reporting ownership")
			is.Equal("unit", latest.Findings[0].Step)
			if kind == "agent_review" {
				is.Equal("Current blocker", latest.Findings[1].Title)
			}
		})
	}
}
