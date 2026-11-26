//go:build integration

package cli_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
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
			if !boundary.answered {
				f.run("p\n", "task", "run", taskID)
				stillPending := loadLatestReview(t, f, taskID)
				assert.Equal(t, paused.Reviews[0], stillPending, "configuration changes do not erase results, findings or the pending interaction")
			}

			f.run(answer, "task", "run", taskID)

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
			assert.Equal(t, oldContract, final.Work.Workflows[0].ReviewContracts[0], "the original contract stays immutable history")
			assert.Empty(t, item.OrpheusMetadata().PRURL)
			assertUnconsentedPublication(t, final)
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
	for _, selection := range []string{"cli", "quick"} {
		t.Run(selection, func(t *testing.T) {
			is := assert.New(t)
			must := require.New(t)
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID, _ := fixture.withCapturedImplementation()
			fail := "must-not-run"
			pass := fixture.withReviewCommands().check("cli", checkResult{stdout: "cli pipeline\n"})
			fixture.pipelines("global", map[string][]map[string]any{
				"global": []map[string]any{{"kind": "check", "name": "global", "command": fail}},
				"repo":   []map[string]any{{"kind": "check", "name": "repo", "command": fail}},
				"cli":    []map[string]any{{"kind": "check", "name": "cli", "command": pass}},
			})

			fixture.mustExecute("repo", "config", "set", "alpha", "review-pipeline", "repo")
			fixture.mustExecute("repo", "config", "set", "alpha", "review-pipeline-alias.quick", "cli")
			stdout, stderr := fixture.run("", "task", "run", "--pipeline", selection, taskID)

			is.Contains(stdout, "cli pipeline")
			is.NotContains(stdout, "wrong pipeline")
			is.Contains(stdout, "Review passed for "+taskID)
			is.Contains(stderr, "-- STEP: cli (check) --")

			state, _ := fixture.loadFinalTask(taskID)
			latest, ok := taskstate.LatestReview(state)
			must.True(ok)
			is.Equal("cli", latest.Pipeline)
			is.Equal(taskstate.ReviewStatusPassed, latest.Status)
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

	stdout, _, err := fixture.runError("", "task", "run", "--pipeline", "unknown", taskID)

	must.Error(err)
	is.Empty(stdout)
	is.ErrorContains(err, `CLI --pipeline "unknown" does not match a configured review pipeline`)
	is.ErrorContains(err, "configured pipelines: standard")
	is.ErrorContains(err, "configured repo aliases: quick=standard")
}

func TestIntegrationWorkflowTaskReviewInvalidRemainingAgentConfigPreservesFreshAndWaitingState(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		t.Run(fmt.Sprintf("waiting_%t", waiting), func(t *testing.T) {
			fixture := newReviewWorkflowFixture(t, "op-main", "Review preflight", "Validate before persistence.")
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {{"kind": "agent_review", "name": "ai-review"}, {"kind": "manual", "name": "inspect"}}})
			view, _ := fixture.loadFinalTask("op-main")
			capture := implementation.Service{Paths: fixture.paths, Store: workstate.NewStore(fixture.paths), Git: fixture.candidate}
			_, captureErr := capture.Capture(context.Background(), view.Runs[0].Address)
			require.NoError(t, captureErr)
			if waiting {
				fixture.pipelines("standard", map[string][]map[string]any{"standard": {
					{"kind": "agent_review", "name": "ai-review"},
					{"kind": "manual", "name": "inspect"},
					{"kind": "agent_review", "name": "later-reviewer"},
				}})
				attempt, err := beginConfiguredFixtureReview(fixture, fixture.taskStore, "op-main", review.Reservation{Pipeline: "standard"})
				require.NoError(t, err)
				_, err = fixture.taskStore.ObserveStep("alpha", "op-main", attempt.Attempt, review.StepObservation{Address: attempt.Address, Kind: "agent_review", Name: "ai-review", Execution: &taskstate.AgentExecution{Agent: "fixture-reviewer", Status: taskstate.RunStatusSucceeded, StartedAt: attempt.StartedAt, Process: &work.ExitedProcess{Code: fixtureExitCode(0), At: attempt.StartedAt}}})
				require.NoError(t, err)
				_, err = seedFixtureManualEntry(fixture.taskStore, "alpha", "op-main", attempt.Attempt, "inspect")
				require.NoError(t, err)
			}
			before, item := fixture.loadFinalTask("op-main")

			stdout, stderr, err := fixture.runError("", "task", "run", "op-main")

			require.ErrorContains(t, err, "load agent profiles")
			assert.Empty(t, stdout)
			assert.Empty(t, stderr)
			after, got := fixture.loadFinalTask("op-main")
			assert.Equal(t, before, after)
			assert.Equal(t, item, got)
			assert.Empty(t, fixture.agent.launches)
		})
	}
}
