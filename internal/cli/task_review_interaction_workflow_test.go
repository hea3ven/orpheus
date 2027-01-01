//go:build workflow

package cli_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunReviewFollowUpAllowsDirtyTaskBranch(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, checkout := fixture.withCapturedImplementation()
	fixture.run("q\n", "task", "run", taskID)
	// Simulate retained edits after review submits its decision, but before the
	// repair reads its input. Review itself still requires a clean checkout.
	var diagnostics strings.Builder
	stderr := &publicationConsentMutation{Writer: &diagnostics, trigger: "◆ IMPLEMENTATION", mutate: func() {
		checkout.write("filters.conf", "operator changes awaiting repair\n")
	}}
	fixture.configureImplementer("recorder", agent.Profile{Command: "unused-implementer"})
	fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true})

	stdout := &strings.Builder{}
	must.NoError(fixture.runWithWriters("b\n", stdout, stderr, "task", "run", taskID))

	is.Contains(diagnostics.String(), "    ↩ Sent back for changes\n")
	is.Contains(diagnostics.String(), "◆ IMPLEMENTATION\n  Attempt: 2\n  Implementer: recorder\n  Follow-up: R1\n")
	is.Empty(stdout.String())
	is.Equal("operator changes awaiting repair\n", checkout.files["filters.conf"])
	is.NotEqual(checkout.files, checkout.index)
	must.Len(fixture.agent.launches, 2)
	is.Equal(checkout.dir, fixture.agent.launches[1].dir)
	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusBlocked, latest.Status)
	must.Len(state.Runs, 2)
	is.Equal(checkout.branch, state.GitFacts.Branch)
	is.Equal(checkout.dir, state.GitFacts.Worktree)
	is.Equal("Resolving issues in "+taskID+" An open task", state.Runs[1].Execution.SessionName)
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Empty(state.Runs[1].ReviewFollowUp.FindingIndexes)
}

func TestIntegrationWorkflowTaskReviewAgentReviewPreservesExplicitZeroUsageAndTiming(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "reviewer", Reviewer: "reviewer"}, map[string]agent.Profile{
		"reviewer": {Harness: "pi", Model: "openai-codex/gpt-5.5"},
	})
	runErr := errors.New("review agent failed")
	fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{review: true, err: runErr})
	zeroPiCost := agent.PiReportedUsageCost(0)
	var sessionPath string
	fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		sessionPath = opts.SessionPath
		return taskstate.RecordRunUsageOptions{
			Session:      &taskstate.AgentSession{ID: "review-pi-error", LogPath: opts.SessionPath},
			Usage:        &taskstate.AgentUsage{TotalTokens: 0},
			Timing:       &work.ExecutionTiming{},
			UsageCost:    &zeroPiCost,
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session", CandidateCount: 1},
		}
	}
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})

	_, _, err := fixture.runError("", "task", "run", taskID)
	must.ErrorIs(err, runErr)

	state, _ := fixture.loadFinalTask(taskID)
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	must.Len(latest.Steps, 1)
	execution := latest.Steps[0].Execution
	must.NotNil(execution)
	is.Equal(taskstate.RunStatusFailed, execution.Status)
	is.Equal(&taskstate.AgentSession{ID: "review-pi-error", LogPath: sessionPath}, execution.Session)
	must.NotNil(execution.Usage)
	is.Zero(execution.Usage.TotalTokens)
	must.NotNil(execution.UsageCost)
	is.Zero(execution.UsageCost.AmountMicroUSD)
	is.Equal(taskstate.UsageCaptureCaptured, execution.UsageCapture.Status)

	stats, _ := fixture.run("", "task", "stats", taskID)
	is.Regexp(`(?m)^review-agent\s+1\s+\S+\s+0s\s+0s\s+0s\s+1/1\s+1/1\s`, stats)
	is.Contains(stats, "total=0 input=0 cached_input=0 output=0 reasoning_output=0")
	is.Contains(stats, "Pi-reported estimated cost=$0.000000 kind=pi_reported_estimated source=Pi usage.cost.total")
	is.Contains(stats, "not exact billed cost")
	diagnostics, _ := fixture.run("", "doctor")
	is.Contains(diagnostics, "No supported agent usage telemetry issues found.")
	is.NotContains(diagnostics, "review-agent", "the stored zero-cost review needs no usage diagnostic")
}
