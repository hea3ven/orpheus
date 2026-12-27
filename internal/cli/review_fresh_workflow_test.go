//go:build integration

package cli_test

import (
	"context"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunPausedCheckBlockerRepairStartsFreshReview(t *testing.T) {
	for _, repairCase := range []struct {
		name      string
		completed bool
		staged    bool
	}{
		{name: "completed repair", completed: true},
		{name: "repair without completion"},
		{name: "completed repair with staged changes", completed: true, staged: true},
	} {
		t.Run(repairCase.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			script := fixture.withReviewCommands()
			fixture.options.Dependencies.FinalizationGit = publicationPreviewFor(repo)
			fixture.budget(2)
			profiles := map[string]agent.Profile{
				"selected": {Command: "unused-implementer"},
				"other":    {Command: "unused-other"},
			}
			fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "selected"}, profiles)
			implementation, repair := aCompletion(), aRepairCompletion()
			fixture.agent.outcomes = []semanticAgentOutcome{{completion: &implementation, editWorktree: editFixtureCheckout(repo, func(checkout *memoryWorktree) { checkout.write("filters.conf", "initial implementation\n") })}}
			firstResults := []checkResult{{}}
			if repairCase.completed {
				firstResults = append(firstResults, checkResult{})
			}
			first := script.check("first", firstResults...)
			results := []checkResult{{code: 7}}
			if repairCase.completed {
				results = append(results, checkResult{})
			}
			findingStep := map[string]any{"kind": "check", "name": "correctness", "command": script.check("correctness", results...)}
			if repairCase.completed {
				fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{
					completion: &repair,
					editWorktree: editFixtureCheckout(repo, func(checkout *memoryWorktree) {
						if repairCase.staged {
							checkout.write("staged-repair.txt", "staged repair\n")
							checkout.stageWorkingFiles()
							checkout.remove("staged-repair.txt")
						}
						checkout.write("filters.conf", "repaired\n")
					}),
				})
			} else {
				fixture.agent.outcomes = append(fixture.agent.outcomes, semanticAgentOutcome{exitWithoutCompletion: true})
			}
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {
				{"kind": "check", "name": "first", "command": first}, findingStep,
			}})

			fixture.mustExecute("task", "start", "--repo-root", "--agent", "selected", taskID)
			_, stderr := fixture.run("p\n", "task", "run", taskID)
			assert.Contains(t, stderr, "    ⏸ Decision paused\n      Resume with: orpheus task run "+taskID+"\n")
			paused, item := fixture.loadFinalTask(taskID)
			require.Len(t, paused.Reviews, 1)
			assert.Equal(t, taskstate.ReviewStatusWaitingForAutomatedDecision, paused.Reviews[0].Status)
			assertTaskNotPublished(t, paused, item)
			// Native PR metadata is not an independent continuation authority.
			if !repairCase.completed {
				require.NoError(t, fixture.backend.SetPRURL(context.Background(), taskID, "https://example.test/pr/existing"))
			}
			fixture.configureAgentProfiles(agent.AgentDefaults{Implementer: "other"}, profiles)
			inserted := "must-not-run-before-repair"
			if repairCase.completed {
				inserted = script.check("inserted-before", checkResult{})
			}
			fixture.pipelines("standard", map[string][]map[string]any{"standard": {
				{"kind": "check", "name": "inserted-before", "command": inserted},
				{"kind": "check", "name": "first", "command": first}, findingStep,
			}})
			fixture.budget(2)
			item = fixture.backend.tasks[taskID]
			item.Title = "Updated repair task"
			item.Description = "Evaluate repaired output against current requirements."
			item.Design = "Keep parsing separate from filtering."
			item.AcceptanceCriteria = "Retain the original scope and capture this scope for the new review."
			fixture.backend.tasks[item.ID] = item

			_, stderr, err := fixture.runError("k\n", "task", "run", taskID)
			require.NoError(t, err, "stderr: %s", stderr)

			assert.Contains(t, stderr, "◆ REVIEW · resumed\n")
			assert.Contains(t, stderr, "  Failed check: correctness (exit code 7)\n")
			final, item := fixture.loadFinalTask(taskID)
			require.Len(t, final.Runs, 2)
			assert.Equal(t, "selected", final.Runs[1].Execution.Agent)
			require.NotNil(t, final.Runs[1].ReviewFollowUp)
			assert.Equal(t, 1, final.Runs[1].ReviewFollowUp.ReviewAttempt)
			assert.Equal(t, []int{0}, final.Runs[1].ReviewFollowUp.FindingIndexes)
			priorScope := paused.Work.Workflows[0].Phases[paused.Reviews[0].Address.Phase].(*work.ReviewPhase).Scope
			assert.Equal(t, priorScope, final.Work.Workflows[0].Phases[final.Reviews[0].Address.Phase].(*work.ReviewPhase).Scope)
			assert.NotContains(t, priorScope.Requirements, "Design:")
			prior := final.Reviews[0]
			assert.Equal(t, paused.Reviews[0].StartedAt, prior.StartedAt)
			assert.Equal(t, paused.Reviews[0].Steps, prior.Steps)
			assert.True(t, prior.AutomatedBlockerDecisionKept)
			assert.Equal(t, taskstate.ReviewStatusBlocked, prior.Status)
			require.Len(t, prior.Findings, 1)
			assert.Equal(t, 2, prior.Findings[0].TargetedByRunAttempt)
			wantChecks := []string{"first", "correctness"}

			if !repairCase.completed {
				assert.Contains(t, stderr, "Agent exited successfully without completion")
				assert.Contains(t, stderr, "Retry with: orpheus task run "+taskID)
				require.Len(t, final.Reviews, 1)
				assert.Nil(t, final.Runs[1].Completion)
				assert.Equal(t, "https://example.test/pr/existing", item.OrpheusMetadata().PRURL)
				assert.Nil(t, final.Finalization)
				assert.Equal(t, wantChecks, script.checkCalls)
				return
			}
			assert.Contains(t, stderr, "◆ PUBLICATION\n")
			assert.NotContains(t, stderr, "repair-assessment")
			require.Len(t, final.Reviews, 2)
			fresh := final.Reviews[1]
			assert.Equal(t, 2, fresh.Attempt)
			assert.Equal(t, taskstate.ReviewStatusPassed, fresh.Status)
			freshScope := final.Work.Workflows[0].Phases[fresh.Address.Phase].(*work.ReviewPhase).Scope
			assert.Equal(t, "Title: Updated repair task\n\nDescription:\nEvaluate repaired output against current requirements.\n\nDesign:\nKeep parsing separate from filtering.\n\nAcceptance criteria:\nRetain the original scope and capture this scope for the new review.", freshScope.Requirements)
			assert.NotEqual(t, priorScope.Requirements, freshScope.Requirements)
			require.Len(t, fresh.Steps, 3)
			assert.Equal(t, "inserted-before", fresh.Steps[0].Name)
			assert.Equal(t, "first", fresh.Steps[1].Name)
			assert.Equal(t, "correctness", fresh.Steps[2].Name)
			assert.Empty(t, fresh.Findings)
			assertPRDelivered(t, final)
			assert.Equal(t, fixturePRURL, item.OrpheusMetadata().PRURL)
			checkout := repo.worktrees[taskWorkflowRepoRoot]
			assert.Equal(t, map[string]string{"filters.conf": "repaired\n"}, checkout.filesAt(final.Runs[1].Completion.Commit))
			assert.Equal(t, checkout.files, checkout.index)
			assert.Equal(t, append(append(wantChecks, "inserted-before"), wantChecks...), script.checkCalls)
		})
	}
}
