//go:build integration

package cli_test

import (
	"errors"
	"fmt"
	"path/filepath"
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

func TestIntegrationWorkflowTaskReviewAgentReviewStepCapturesUsage(t *testing.T) {
	zeroPiCost := agent.PiReportedUsageCost(0)
	tests := []struct {
		name       string
		harness    string
		model      string
		sessionID  string
		logPath    string
		tokens     int
		timing     *work.ExecutionTiming
		usageCost  *taskstate.AgentUsageCost
		wantReason string
		runErr     error
	}{
		{name: "codex", harness: "codex", model: "gpt-5", sessionID: "review-session", logPath: "/semantic/codex-review.jsonl", tokens: 190, wantReason: "matched_codex_session"},
		{name: "pi", harness: "pi", model: "openai-codex/gpt-5.5", sessionID: "review-pi-session", logPath: "/semantic/pi-review.jsonl", tokens: 180, usageCost: &taskstate.AgentUsageCost{AmountMicroUSD: 1240}, wantReason: "matched_pi_session"},
		{name: "failed pi review with explicit zero", harness: "pi", model: "openai-codex/gpt-5.5", sessionID: "review-pi-error", logPath: "/semantic/pi-error.jsonl", timing: &work.ExecutionTiming{}, usageCost: &zeroPiCost, wantReason: "matched_pi_session", runErr: errors.New("review agent failed")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, checkout := fixture.withCapturedImplementation()
			fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "reviewer", Reviewer: "reviewer"}, map[string]agent.Profile{"reviewer": {Harness: test.harness, Model: test.model}})
			fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{review: true, err: test.runErr})
			var wantLogPath string
			fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				if opts.Harness != test.harness || opts.ExecutionDir != checkout.dir {
					return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: fmt.Sprintf("unexpected capture request: %#v", opts)}}
				}
				logPath := test.logPath
				if test.harness == "pi" {
					expectedDir, dirErr := fixture.paths.DataPath(filepath.Join("repos", "alpha", "sessions", taskID))
					must.NoError(dirErr)
					is.Equal(expectedDir, filepath.Dir(opts.SessionPath))
					is.Equal(".jsonl", filepath.Ext(opts.SessionPath))
					logPath = opts.SessionPath
				}
				wantLogPath = logPath
				return taskstate.RecordRunUsageOptions{Session: &taskstate.AgentSession{ID: test.sessionID, LogPath: logPath}, Usage: &taskstate.AgentUsage{TotalTokens: test.tokens}, Timing: test.timing, UsageCost: test.usageCost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: test.wantReason, CandidateCount: 1}}
			}
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})

			stdout, stderr, err := fixture.runError("", "task", "run", taskID)

			wantStatus := taskstate.RunStatusSucceeded
			if test.runErr != nil {
				must.ErrorIs(err, test.runErr)
				wantStatus = taskstate.RunStatusFailed
			} else {
				must.NoError(err, "task run; stderr: %s", stderr)
				is.Empty(stdout)
				is.Contains(stderr, "    ✓ Approved (")
				is.Contains(stderr, "◆ PUBLICATION\n")
			}
			state, _ := fixture.loadFinalTask(taskID)
			latest, ok := taskstate.LatestReview(state)
			must.True(ok)
			must.Len(latest.Steps, 1)
			must.NotNil(latest.Steps[0].Execution)
			execution := latest.Steps[0].Execution
			is.Equal(wantStatus, execution.Status)
			is.Equal(test.harness, execution.Harness)
			is.Equal(test.model, execution.Model)
			must.NotNil(execution.Session)
			is.Equal(test.sessionID, execution.Session.ID)
			is.Equal(wantLogPath, execution.Session.LogPath)
			must.NotNil(execution.Usage)
			is.Equal(test.tokens, execution.Usage.TotalTokens)
			if test.usageCost != nil {
				must.NotNil(execution.UsageCost)
				is.Equal(test.usageCost.AmountMicroUSD, execution.UsageCost.AmountMicroUSD)
			}
			is.Equal(taskstate.UsageCaptureCaptured, execution.UsageCapture.Status)
			is.Equal(test.wantReason, execution.UsageCapture.Reason)
			is.Equal(1, execution.UsageCapture.CandidateCount)

			if test.runErr != nil {
				stats, _ := fixture.run("", "task", "stats", taskID)
				is.Regexp(`(?m)^review-agent\s+1\s+\S+\s+0s\s+0s\s+0s\s+1/1\s+1/1\s`, stats)
				is.Contains(stats, "total=0 input=0 cached_input=0 output=0 reasoning_output=0")
				is.Contains(stats, "Pi-reported estimated cost=$0.000000 kind=pi_reported_estimated source=Pi usage.cost.total")
				is.Contains(stats, "not exact billed cost")
				diagnostics, _ := fixture.run("", "doctor")
				is.Contains(diagnostics, "No supported agent usage telemetry issues found.")
				is.NotContains(diagnostics, "review-agent", "the stored zero-cost review needs no usage diagnostic")
			}
		})
	}
}
