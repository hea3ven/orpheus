//go:build integration

package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"github.com/hea3ven/orpheus/internal/workfixture"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/workflow/implementation"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunReviewFollowUpAllowsDirtyTaskBranch(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewWorkflowFixture(t, "op-followup", "Review approval", "Finalize after approval.")
	paths := fixture.paths
	runStore := workfixture.NewStore(paths)
	reviewAttempt, err := beginConfiguredFixtureReview(fixture, runStore, "op-followup", review.Reservation{})
	must.NoError(err)
	reviewAttempt, err = runStore.SeedManual(reviewAttempt.Address, "local-review")
	must.NoError(err)
	actor := reviewAttempt.Steps[len(reviewAttempt.Steps)-1].Address
	_, err = seedFixtureManualFinding(paths, actor, work.Finding{Classification: work.FindingBlocking, Title: "Fix bug", Description: "The reviewed change still has a blocker.", SuggestedAction: "Patch the dirty candidate changes.", Dispositions: []work.FindingDisposition{&work.RepairRequired{}}})
	must.NoError(err)
	_, err = runStore.SeedManualDecision(actor, taskstate.ReviewStatusBlocked)
	must.NoError(err)
	// New operator changes are valid repair input, not a read-only review target.
	fixture.candidate.contents = "operator changes awaiting repair\n"
	fixture.candidate.hasCandidateChanges = true

	fixture.configureImplementer("followup", agent.Profile{Command: "unused-implementer"})
	fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true})

	stdout, stderr := fixture.run("", "task", "run", "op-followup")

	is.Contains(stderr, "Autonomous review follow-up for op-followup targets review attempt 1 finding(s) 1.")
	is.Empty(stdout)
	is.Equal("operator changes awaiting repair\n", fixture.candidate.contents)
	is.True(fixture.candidate.hasCandidateChanges)
	must.Len(fixture.agent.launches, 1)
	is.Equal(taskWorkflowRepoRoot, fixture.agent.launches[0].dir)
	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-followup.yaml"), &state))
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	must.Len(latest.Findings, 1)
	is.Equal(2, latest.Findings[0].TargetedByRunAttempt)
	must.Len(state.Runs, 2)
	is.Equal("orpheus/op-followup", state.GitFacts.Branch)
	is.Equal(taskWorkflowRepoRoot, state.GitFacts.Worktree)
	is.Equal("Resolving issues in op-followup Ready for review", state.Runs[1].Execution.SessionName)
	must.NotNil(state.Runs[1].ReviewFollowUp)
	is.Equal([]int{0}, state.Runs[1].ReviewFollowUp.FindingIndexes)
}

func TestIntegrationWorkflowTaskReviewRejectsStaleMetadataMirror(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewWorkflowFixture(t, "op-main", "Review approval", "Finalize after approval.")
	paths := fixture.paths
	item := fixture.backend.tasks["op-main"]
	item.Metadata["orpheus.worktree"] = "/fixture/task-workflow/repos/stale"
	fixture.backend.tasks["op-main"] = item

	stdout, stderr, err := fixture.runError("a\n", "task", "run", "op-main")

	must.Error(err)
	is.Empty(stdout)
	is.Contains(stderr, "record-revision (system)")
	is.ErrorContains(err, "metadata target is invalid")
	is.Empty(fixture.agent.launches)
	is.Len(fixture.candidate.commits, 1, "implementation finishes before review admission")
	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
	_, ok := taskstate.LatestReview(state)
	is.False(ok)
	must.NotNil(state.Runs[0].Completion)
	is.NotEmpty(state.Runs[0].Completion.Commit, "review refusal must not erase implementation output")
}

func TestIntegrationWorkflowTaskReviewMarksFailedWhenCandidateChangesMutateDuringManualStep(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newReviewWorkflowFixture(t, "op-main", "Review restore", "Restore mutated candidates.")
	paths := fixture.paths
	var output, diagnostics bytes.Buffer
	writer := &publicationConsentMutation{Writer: &diagnostics, trigger: "Review action", mutate: func() { fixture.candidate.contents = "manual mutation" }}
	err := fixture.runWithWriters("b\nMutating finding\nThe step changed files\nRestore it\nf\nq\n", &output, writer, "task", "run", "op-main")
	stdout, stderr := output.String(), diagnostics.String()

	must.Error(err)
	is.Empty(stdout)
	is.Contains(stderr, "Review action")
	is.ErrorContains(err, "review step changed the checkout")
	is.Equal("manual mutation", fixture.candidate.contents)
	is.Zero(fixture.candidate.restorations)
	is.Contains(stderr, "Roll back discards")
	var state taskstate.TaskState
	must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
	latest, ok := taskstate.LatestReview(state)
	must.True(ok)
	is.Equal(taskstate.ReviewStatusFailed, latest.Status)
	is.Empty(latest.Findings, "failed verification must not submit draft findings")
	is.Empty(taskstate.FinalizationFacts(state).Commit)
}

func TestIntegrationWorkflowTaskReviewAgentReviewStepCapturesUsage(t *testing.T) {
	tests := []struct {
		name       string
		harness    string
		model      string
		sessionID  string
		logPath    string
		tokens     int
		usageCost  *taskstate.AgentUsageCost
		wantReason string
	}{
		{name: "codex", harness: "codex", model: "gpt-5", sessionID: "review-session", logPath: "/semantic/codex-review.jsonl", tokens: 190, wantReason: "matched_codex_session"},
		{name: "pi", harness: "pi", model: "openai-codex/gpt-5.5", sessionID: "review-pi-session", logPath: "/semantic/pi-review.jsonl", tokens: 180, usageCost: &taskstate.AgentUsageCost{AmountMicroUSD: 1240}, wantReason: "matched_pi_session"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			fixture := newReviewWorkflowFixture(t, "op-main", "Review agent", "Run attached reviewer.")
			paths := fixture.paths
			fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "reviewer", Reviewer: "reviewer"}, map[string]agent.Profile{"reviewer": {Harness: test.harness, Model: test.model}})
			fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{review: true})
			fixture.options.Dependencies.CaptureUsage = func(opts agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
				if opts.Harness != test.harness || opts.ExecutionDir != taskWorkflowRepoRoot {
					return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: fmt.Sprintf("unexpected capture request: %#v", opts)}}
				}
				return taskstate.RecordRunUsageOptions{Session: &taskstate.AgentSession{ID: test.sessionID, LogPath: test.logPath}, Usage: &taskstate.AgentUsage{TotalTokens: test.tokens}, UsageCost: test.usageCost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: test.wantReason, CandidateCount: 1}}
			}
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}}})

			stdout, _ := fixture.run("", "task", "run", "op-main")

			is.Contains(stdout, "Review passed for op-main")
			var state taskstate.TaskState
			must.NoError(paths.ReadDataYAML(filepath.Join("repos", "alpha", "tasks", "op-main.yaml"), &state))
			latest, ok := taskstate.LatestReview(state)
			must.True(ok)
			must.Len(latest.Steps, 1)
			must.NotNil(latest.Steps[0].Execution)
			execution := latest.Steps[0].Execution
			is.Equal(taskstate.RunStatusSucceeded, execution.Status)
			is.Equal(test.harness, execution.Harness)
			is.Equal(test.model, execution.Model)
			must.NotNil(execution.Session)
			is.Equal(test.sessionID, execution.Session.ID)
			is.Equal(test.logPath, execution.Session.LogPath)
			must.NotNil(execution.Usage)
			is.Equal(test.tokens, execution.Usage.TotalTokens)
			if test.usageCost != nil {
				must.NotNil(execution.UsageCost)
				is.Equal(test.usageCost.AmountMicroUSD, execution.UsageCost.AmountMicroUSD)
			}
			is.Equal(taskstate.UsageCaptureCaptured, execution.UsageCapture.Status)
			is.Equal(test.wantReason, execution.UsageCapture.Reason)
			is.Equal(1, execution.UsageCapture.CandidateCount)
		})
	}
}
func TestIntegrationWorkflowTaskReviewAdmissionPreventsReviewUntilCandidateIsReady(t *testing.T) {
	fixture := newReviewWorkflowFixture(t, "op-main", "Review preflight", "Reject a clean wrong revision.")
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "check", "name": "check", "command": fixture.check("check", checkResult{})}, {"kind": "manual", "name": "approval"}}})
	view, item := fixture.loadFinalTask("op-main")
	capture := implementation.Service{Paths: fixture.paths, Store: workstate.NewStore(fixture.paths), Git: fixture.candidate}
	_, err := capture.Capture(context.Background(), view.Runs[0].Address)
	require.NoError(t, err)
	before, _ := fixture.loadFinalTask("op-main")
	output := before.Work.Workflows[0].Phases[1].(*work.ImplementationPhase).Output.(*work.CodeOutput)
	for _, wrong := range []string{"head", "branch", "retention", "index"} {
		t.Run(wrong, func(t *testing.T) {
			switch wrong {
			case "head":
				fixture.candidate.head = "clean-wrong-commit"
			case "branch":
				fixture.git.targets[taskWorkflowRepoRoot] = memoryGitTarget{branch: "another-task"}
			case "retention":
				delete(fixture.git.retained, output.RetainedRef)
			case "index":
				fixture.candidate.hasStagedChanges = true
			}
			stdout, stderr, err := fixture.runError("", "task", "run", "op-main")
			require.Error(t, err)
			assert.Empty(t, stdout)
			assert.Empty(t, stderr)
			after, got := fixture.loadFinalTask("op-main")
			assert.Equal(t, before, after)
			assert.Equal(t, item, got)
			assert.Empty(t, after.Reviews)
			assert.Empty(t, fixture.checkCalls)
			assert.Zero(t, fixture.candidate.snapshots)
			fixture.candidate.head = output.Commit
			fixture.git.targets[taskWorkflowRepoRoot] = memoryGitTarget{branch: "orpheus/op-main"}
			fixture.git.retained[output.RetainedRef] = gitmeta.Revision{Commit: output.Commit, Tree: output.Tree, RetainedRef: output.RetainedRef}
			fixture.candidate.hasStagedChanges = false
		})
	}
	_, stderr := fixture.run("", "task", "run", "op-main")
	assert.Contains(t, stderr, "waiting for manual step")
	after, got := fixture.loadFinalTask("op-main")
	require.Len(t, after.Reviews, 1)
	assert.Equal(t, taskstate.ReviewStatusWaitingForManual, after.Reviews[0].Status)
	assert.Equal(t, []string{"check"}, fixture.checkCalls)
	assert.Equal(t, item, got)
	assert.Len(t, fixture.candidate.commits, 1, "review uses captured output without making another implementation commit")
	assert.Empty(t, fixture.candidate.pushes)
}
