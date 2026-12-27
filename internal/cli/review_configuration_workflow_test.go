//go:build integration

package cli_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowReviewContinuationUsesNamedLivePositionWithoutRetrospectiveEffects(t *testing.T) {
	for _, boundary := range []struct {
		name, kind string
		answered   bool
	}{
		{name: "manual assessment", kind: "manual"},
		{name: "automated finding decision", kind: "check"},
		{name: "recorded manual answer", kind: "manual", answered: true},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			kind := boundary.kind
			f := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := f.withCapturedImplementation()
			script := f.withReviewCommands()
			first := script.check("first", checkResult{})
			pending := map[string]any{"kind": kind, "name": "second"}
			answer := "a\n"
			wantChecks := []string{"first", "later"}
			if kind == "check" {
				pending["command"] = script.check("second", checkResult{code: 7})
				answer = "w\nAccepted risk.\n"
				wantChecks = []string{"first", "second", "later"}
			}
			steps := []map[string]any{{"kind": "check", "name": "first", "command": first}, pending}
			if !boundary.answered {
				steps = append(steps, map[string]any{"kind": "check", "name": "removed-later", "command": "must-not-run"})
			}
			f.pipelines("standard", map[string][]map[string]any{"standard": steps})
			f.run("p\n", "task", "run", taskID)
			paused, _ := f.loadFinalTask(taskID)
			require.Len(t, paused.Reviews[0].Steps, 2)
			oldContract := paused.Work.Workflows[0].ReviewContracts[0]
			if boundary.answered {
				// Model interruption after the response persisted but before the
				// controller selected its next phase. The completed gate stays done.
				_, err := f.taskStore.SeedManualDecision(paused.Reviews[0].Steps[1].Address, taskstate.ReviewStatusPassed)
				require.NoError(t, err)
				assert.Equal(t, taskstate.ReviewStatusPassed, loadLatestReview(t, f, taskID).Status)
				answer = ""
			}
			later := script.check("later", checkResult{})
			// The default changes, earlier policy changes and an earlier insertion
			// must not affect this continuation. Only the new later step is reached.
			f.pipelines("other", map[string][]map[string]any{
				"other": {{"kind": "check", "name": "wrong-configuration", "command": "must-not-run"}},
				"standard": {
					{"kind": "check", "name": "inserted-before", "command": "must-not-run"},
					{"kind": "agent_review", "name": "first", "agent": "missing-earlier-profile"},
					pending, {"kind": "check", "name": "later", "command": later},
				},
			})
			if kind == "manual" && !boundary.answered {
				fault := errors.New("cannot save revised pipeline")
				f.rejectWorkWrite(taskID, fault, func(w *work.Workflow) bool { return len(w.ReviewContracts) > 1 })
				_, _, err := f.runError(answer, "task", "run", taskID)
				require.ErrorIs(t, err, fault)
				unchanged, _ := f.loadFinalTask(taskID)
				assert.Equal(t, paused, unchanged, "failed continuation must preserve both the started contract and the unanswered assessment")
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			}
			if kind == "check" {
				_, _, err := f.runError("", "task", "run", taskID, "--pipeline", "other")
				require.ErrorContains(t, err, "unknown flag: --pipeline")
				unchanged, _ := f.loadFinalTask(taskID)
				assert.Equal(t, paused, unchanged, "unknown flags must not capture a forward contract")
			}
			if !boundary.answered {
				_, pausedStderr := f.run("p\n", "task", "run", taskID)
				if kind == "check" {
					assert.Contains(t, pausedStderr, "◆ REVIEW · resumed\n  Pipeline: standard\n")
					assert.Empty(t, extractStepHeadings(pausedStderr), "resumed automated blocker disposition prompt must not emit a step heading")
				}
				stillPending := loadLatestReview(t, f, taskID)
				assert.Equal(t, paused.Reviews[0], stillPending, "configuration changes do not erase results, findings or the pending interaction")
			}

			_, contStderr := f.run(answer, "task", "run", taskID)
			if kind == "check" {
				assert.Equal(t, []string{"  ◇ 3/3 · later · check"}, extractStepHeadings(contStderr), "forward contract continuation announces newly reached slot")
			}

			final, item := f.loadFinalTask(taskID)
			require.Len(t, final.Reviews, 1)
			current := final.Reviews[0]
			assert.Equal(t, taskstate.ReviewStatusPassed, current.Status)
			assert.Equal(t, paused.Reviews[0].StartedAt, current.StartedAt)
			require.Len(t, current.Steps, 3)
			assert.Equal(t, paused.Reviews[0].Steps[0], current.Steps[0])
			assert.Equal(t, paused.Reviews[0].Steps[1].Address, current.Steps[1].Address)
			assert.Equal(t, "later", current.Steps[2].Name)
			assert.Equal(t, wantChecks, script.checkCalls)
			assert.Len(t, f.agent.launches, 1)
			contracts := final.Work.Workflows[0].ReviewContracts
			require.Len(t, contracts, 2)
			assert.Equal(t, oldContract, contracts[0], "the original contract stays immutable history")
			assert.Equal(t, []work.ReviewSlot{oldContract.Slots[0], oldContract.Slots[1], {Kind: work.ReviewCheck, ConfigKey: "later"}}, contracts[1].Slots)
			assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
			assertPRDelivered(t, final)
		})
	}
}

func TestIntegrationWorkflowReviewContinuationRefusesMissingNamedPositionWithoutEffects(t *testing.T) {
	for _, change := range []string{"missing configuration", "missing step", "changed step type"} {
		t.Run(change, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := f.withCapturedImplementation()
			script := f.withReviewCommands()
			first := script.check("first", checkResult{})
			steps := []map[string]any{{"kind": "check", "name": "first", "command": first}, {"kind": "manual", "name": "second"}}
			f.pipelines("standard", map[string][]map[string]any{"standard": steps})
			f.run("p\n", "task", "run", taskID)
			before, itemBefore := f.loadFinalTask(taskID)
			advice := "second"
			switch change {
			case "missing configuration":
				f.pipelines("replacement", map[string][]map[string]any{"replacement": steps})
				advice = "standard"
			case "missing step":
				f.pipelines("standard", map[string][]map[string]any{"standard": {steps[0], {"kind": "manual", "name": "replacement"}}})
			case "changed step type":
				f.pipelines("standard", map[string][]map[string]any{"standard": {steps[0], {"kind": "check", "name": "second", "command": "must-not-run"}}})
			}

			_, _, err := f.runError("a\n", "task", "run", taskID)

			require.ErrorContains(t, err, advice)
			assert.Contains(t, err.Error(), "restore")
			assert.Contains(t, err.Error(), "config.yaml")
			after, itemAfter := f.loadFinalTask(taskID)
			assert.Equal(t, before, after, "refusal must preserve the pending interaction and all recorded results")
			assert.Equal(t, itemBefore, itemAfter)
			assert.Equal(t, []string{"first"}, script.checkCalls)
			assert.Len(t, f.agent.launches, 1)

			f.pipelines("standard", map[string][]map[string]any{"standard": steps})
			f.run("a\n", "task", "run", taskID)
			repaired, _ := f.loadFinalTask(taskID)
			require.Len(t, repaired.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusPassed, repaired.Reviews[0].Status)
			assert.Equal(t, before.Reviews[0].StartedAt, repaired.Reviews[0].StartedAt)
			assert.Equal(t, work.ReviewManual, repaired.Work.Workflows[0].ReviewContracts[0].Slots[1].Kind)
			assert.Equal(t, []string{"first"}, script.checkCalls)
		})
	}
}

func TestIntegrationWorkflowTaskReviewPipelineOverridePrecedence(t *testing.T) {
	for _, tc := range []struct{ name, flag, want string }{
		{"repository overrides global", "", "repo"},
		{"explicit pipeline", "cli", "cli"},
		{"repository alias", "quick", "cli"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t).withTaskRunner()
			id, _ := f.withCapturedImplementation()
			commands := f.withReviewCommands()
			commands.check(tc.want, checkResult{stdout: tc.want + " pipeline\n"})
			f.pipelines("global", map[string][]map[string]any{
				"global": {{"kind": "check", "name": "global", "command": "must-not-run"}},
				"repo":   {{"kind": "check", "name": "repo", "command": "repo"}},
				"cli":    {{"kind": "check", "name": "cli", "command": "cli"}},
			})
			f.mustExecute("repo", "config", "set", "alpha", "review-pipeline", "repo")
			f.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.quick", "cli")
			if tc.flag != "" {
				f.mustExecute("task", "config", "--pipeline", tc.flag, id)
			}

			stdout, stderr := f.run("", "task", "run", id)

			assert.Equal(t, []string{tc.want}, commands.checkCalls)
			assert.Equal(t, tc.want+" pipeline\n", stdout)
			assert.Contains(t, stderr, "  ◇ 1/1 · "+tc.want+" · check\n")
			assert.Contains(t, stderr, "    ✓ Passed (")
			latest := loadLatestReview(t, f, id)
			assert.Equal(t, tc.want, latest.Pipeline)
			assert.Equal(t, taskstate.ReviewStatusPassed, latest.Status)
		})
	}
}

func TestIntegrationWorkflowTaskReviewUnknownPipelineIncludesRepoAliases(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID, _ := fixture.withCapturedImplementation()
	fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "manual", "name": "standard-review"}}})
	fixture.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.quick", "standard")

	stdout, _, err := fixture.runError("", "task", "config", "--pipeline", "unknown", taskID)

	must.Error(err)
	is.Empty(stdout)
	is.ErrorContains(err, `review pipeline "unknown" does not match a configured review pipeline`)
	is.ErrorContains(err, "configured pipelines: standard")
	is.ErrorContains(err, "configured repo aliases: quick=standard")
}

func TestIntegrationWorkflowTaskReviewInvalidRemainingAgentConfigPreservesFreshAndWaitingState(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		t.Run(fmt.Sprintf("waiting_%t", waiting), func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			fixture.configureReviewPipeline("standard", []review.Step{
				{Kind: review.KindAgentReview, Name: "ai-review"},
				{Kind: review.KindManual, Name: "inspect"},
				{Kind: review.KindAgentReview, Name: "later-reviewer"},
			})
			if waiting {
				fixture.reviewers(semanticAgentOutcome{})
				fixture.run("q\n", "task", "run", taskID)
				require.Equal(t, taskstate.ReviewStatusWaitingForManual, loadLatestReview(t, fixture, taskID).Status)
			}
			fixture.setConfig("agents", "unreadable agent profile configuration")
			before, item := fixture.loadFinalTask(taskID)
			launches := len(fixture.agent.launches)

			stdout, stderr, err := fixture.runError("", "task", "run", taskID)

			require.ErrorContains(t, err, "load agent profiles")
			assert.Empty(t, stdout)
			if waiting {
				assert.Equal(t, []string{"◆ REVIEW · resumed"}, extractPhaseHeadings(stderr))
				assert.NotContains(t, stderr, "✓ Approved", "resumed review must not replay prior verdict")
			} else {
				assert.Equal(t, []string{"◆ IMPLEMENTATION · resumed", "◆ REVIEW"}, extractPhaseHeadings(stderr))
				assert.NotContains(t, stderr, "Pipeline: standard", "unreserved review must not emit saved scope")
			}
			assert.Empty(t, extractStepHeadings(stderr), "failed pre-reservation resolution must not announce a step")
			assert.Equal(t, 1, strings.Count(stderr, taskID+"  An open task"))
			after, got := fixture.loadFinalTask(taskID)
			assert.Equal(t, before, after)
			assert.Equal(t, item, got)
			assert.Len(t, fixture.agent.launches, launches)
		})
	}
}
