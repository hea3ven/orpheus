//go:build integration

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskRunRejectsProjectedProblemsUntilResolved(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		relations taskmodel.RelationSummary
		related   []taskmodel.Task
		resolved  []taskmodel.Task
		reason    string
	}{
		{
			name:      "open dependency",
			relations: taskmodel.RelationSummary{DependencyIDs: []string{"alpha-dependency"}},
			related:   []taskmodel.Task{anOpenTask("alpha-dependency")},
			resolved:  []taskmodel.Task{aClosedTask("alpha-dependency")},
			reason:    "blocked by alpha-dependency",
		},
		{
			name:      "in-progress dependency",
			relations: taskmodel.RelationSummary{DependencyIDs: []string{"alpha-dependency"}},
			related:   []taskmodel.Task{anInProgressTask("alpha-dependency")},
			resolved:  []taskmodel.Task{aClosedTask("alpha-dependency")},
			reason:    "blocked by alpha-dependency",
		},
		{
			name:      "missing dependency",
			relations: taskmodel.RelationSummary{DependencyIDs: []string{"alpha-dependency"}},
			resolved:  []taskmodel.Task{aClosedTask("alpha-dependency")},
			reason:    "missing dependency alpha-dependency",
		},
		{
			name:      "missing dependency details",
			relations: taskmodel.RelationSummary{BlockedByCount: 1},
			reason:    "dependency details missing for 1 blocker(s)",
		},
		{
			name:      "open parent",
			relations: taskmodel.RelationSummary{ParentID: "alpha-parent"},
			related:   []taskmodel.Task{anOpenEpic("alpha-parent")},
			resolved:  []taskmodel.Task{anInProgressEpic("alpha-parent")},
			reason:    "immediate parent epic alpha-parent is open",
		},
		{
			name:      "closed parent",
			relations: taskmodel.RelationSummary{ParentID: "alpha-parent"},
			related:   []taskmodel.Task{{ID: "alpha-parent", IssueType: taskmodel.IssueTypeEpic, Status: taskmodel.StatusClosed}},
			resolved:  []taskmodel.Task{anInProgressEpic("alpha-parent")},
			reason:    "immediate parent epic alpha-parent is closed",
		},
		{
			name:      "missing parent",
			relations: taskmodel.RelationSummary{ParentID: "alpha-parent"},
			resolved:  []taskmodel.Task{anInProgressEpic("alpha-parent")},
			reason:    "immediate parent epic alpha-parent is missing",
		},
		{
			name:      "non-epic parent",
			relations: taskmodel.RelationSummary{ParentID: "alpha-parent"},
			related:   []taskmodel.Task{anInProgressTask("alpha-parent")},
			resolved:  []taskmodel.Task{anInProgressEpic("alpha-parent")},
			reason:    "immediate parent alpha-parent has issue_type=task",
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			// Import the external relationship snapshot, including broken references the CLI refuses to author.
			item := fixture.backend.tasks[taskID]
			item.Relations = scenario.relations
			fixture.backend.tasks[taskID] = item
			for _, related := range scenario.related {
				fixture.backend.tasks[related.ID] = related
			}
			before, beforeTask := fixture.loadFinalTask(item.ID)
			statusOutput, _, err := fixture.execute("status", "--full", "--no-truncate")
			require.NoError(t, err)

			stdout, stderr, err := fixture.execute("task", "run", item.ID)

			require.ErrorContains(t, err, scenario.reason)
			if scenario.name == "open parent" {
				assert.ErrorContains(t, err, "immediate parent epic must be in_progress")
			}
			assert.Contains(t, statusOutput, scenario.reason)
			assert.Empty(t, stdout)
			assert.Empty(t, stderr)
			assertPreparationRefused(t, fixture, repo, item.ID, before, beforeTask)

			for _, related := range scenario.resolved {
				fixture.backend.tasks[related.ID] = related
			}
			item.Relations.BlockedByCount = 0
			fixture.backend.tasks[item.ID] = item
			fixture.withAgentExitingWithoutCompletion(1)
			_, stderr, err = fixture.execute("task", "run", item.ID)

			require.NoError(t, err, "stderr: %s", stderr)
			started, startedTask := fixture.loadFinalTask(item.ID)
			require.Len(t, started.Runs, 1)
			assert.Equal(t, taskmodel.StatusInProgress, startedTask.Status)
			assert.Len(t, fixture.agent.launches, 1)
		})
	}
}

func TestIntegrationWorkflowTaskRunRejectsInvalidExperimentBeforeSetup(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	id := f.withOpenTask()
	repo := f.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	before, item := f.loadFinalTask(id)
	f.withAgentExitingWithoutCompletion(1)
	f.options.Environment["ORPHEUS_EXPERIMENT_AGENT_CONTEXT"] = "unknown"

	_, _, err := f.execute("task", "run", id)
	require.ErrorContains(t, err, `invalid ORPHEUS_EXPERIMENT_AGENT_CONTEXT="unknown"`)
	assertPreparationRefused(t, f, repo, id, before, item)
	inspection := readWorkflowInspection(t, f.workflowFixture, id)
	assert.Equal(t, map[string]any{}, inspection["experiments"])

	f.options.Environment["ORPHEUS_EXPERIMENT_AGENT_CONTEXT"] = "control"
	f.agent.outcomes[0].captureContext = true
	f.mustExecute("task", "run", id)
	inspection = readWorkflowInspection(t, f.workflowFixture, id)
	assert.Equal(t, map[string]any{"agent_context": "control"}, inspection["experiments"])
	require.Len(t, f.agent.contexts, 1)
	assert.Contains(t, f.agent.contexts[0], "Make the requested change.")
	assert.Contains(t, f.agent.contexts[0], "Safe reporting text:")
}

func TestIntegrationWorkflowTaskRunRejectsUnavailableRelationshipContextBeforeSetup(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	dependency := fixture.createOpenTask("Prerequisite")
	taskID := fixture.createOpenTask("Blocked task", "--blocked-by", dependency)
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	before, item := fixture.loadFinalTask(taskID)
	readFailure := errors.New("dependency source unavailable")
	fixture.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		return eligibilityReadFailureBackend{memoryTaskBackend: fixture.backend, id: dependency, err: readFailure}, nil
	}

	stdout, stderr, err := fixture.execute("task", "run", item.ID)

	require.Error(t, err)
	assert.Contains(t, stderr+err.Error(), readFailure.Error())
	assert.Empty(t, stdout)
	assertPreparationRefused(t, fixture, repo, taskID, before, item)
}

type eligibilityReadFailureBackend struct {
	*memoryTaskBackend
	id  string
	err error
}

func (b eligibilityReadFailureBackend) Get(ctx context.Context, id string) (taskmodel.Task, error) {
	if id == b.id {
		return taskmodel.Task{}, b.err
	}
	return b.memoryTaskBackend.Get(ctx, id)
}

func TestIntegrationWorkflowTaskRunRejectsOpenTaskWithLocalRunHistory(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.withAgentExitingWithoutCompletion(1)
	_, stderr, err := fixture.execute("task", "run", taskID)
	require.NoError(t, err, "stderr: %s", stderr)
	item := fixture.backend.tasks[taskID]
	item.Status = taskmodel.StatusOpen
	fixture.backend.tasks[item.ID] = item
	before, beforeTask := fixture.loadFinalTask(item.ID)
	refs := maps.Clone(repo.refs)

	stdout, stderr, err := fixture.execute("task", "run", item.ID)

	const conflict = "task lifecycle conflicts with local run attempt 1 (succeeded)"
	require.ErrorContains(t, err, conflict)
	assert.Empty(t, stdout)
	assert.Empty(t, stderr)
	after, afterTask := fixture.loadFinalTask(item.ID)
	assert.Equal(t, before, after)
	assert.Equal(t, beforeTask, afterTask)
	assert.Equal(t, refs, repo.refs)
	assert.Len(t, repo.worktrees, 2)
	assert.Len(t, fixture.agent.launches, 1)
	inspection, _, err := fixture.execute("task", "show", "workflow", item.ID)
	require.NoError(t, err)
	assert.Contains(t, inspection, "Workflow next action: needs_attention")
	assert.Contains(t, inspection, conflict)
	assert.NotContains(t, inspection, "backend status is open")
	view := inspectTaskRunWorkflow(t, fixture, item.ID)
	assert.Equal(t, "needs_attention", view.Next.Action)
	assert.Contains(t, view.Next.Advice, conflict)
	assert.NotContains(t, view.Next.Advice, "backend status is open")

	detailJSON, _ := fixture.mustExecute("task", "show", item.ID, "--json")
	var detail struct {
		Status string
		Detail struct {
			Kind    string
			Attempt int
		}
	}
	require.NoError(t, json.Unmarshal([]byte(detailJSON), &detail))
	assert.Equal(t, "needs_attention", detail.Status)
	assert.Equal(t, "lifecycle_run_conflict", detail.Detail.Kind)
	assert.Equal(t, 1, detail.Detail.Attempt)
}

func TestIntegrationWorkflowTaskRunRetriesAfterActivationIgnoreNewEligibilityProblems(t *testing.T) {
	for _, problem := range []string{"open parent", "closed parent", "missing parent", "new dependency"} {
		t.Run(problem, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
			parentID := fixture.createOpenTask("Parent epic", "--type", "epic")
			fixture.mustExecute("task", "start", parentID)
			parent := fixture.backend.tasks[parentID]
			taskID := fixture.createOpenTask("Retry after activation", "--parent", parentID)
			fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			failure := errors.New("implementation failed")
			fixture.withFailingAgent(failure)
			_, _, err := fixture.execute("task", "run", taskID)
			require.ErrorIs(t, err, failure)
			before, item := fixture.loadFinalTask(taskID)
			switch problem {
			case "open parent":
				fixture.backend.tasks[parent.ID] = anOpenEpic(parent.ID)
			case "closed parent":
				parent.Status = taskmodel.StatusClosed
				fixture.backend.tasks[parent.ID] = parent
			case "missing parent":
				delete(fixture.backend.tasks, parent.ID)
			case "new dependency":
				dependency := fixture.createOpenTask("New prerequisite")
				item.Relations.DependencyIDs = []string{dependency}
				fixture.backend.tasks[item.ID] = item
			}
			fixture.withAgentExitingWithoutCompletion(1)

			_, stderr, err := fixture.execute("task", "run", item.ID)

			require.NoError(t, err, "stderr: %s", stderr)
			after, afterTask := fixture.loadFinalTask(item.ID)
			require.Len(t, after.Runs, 2)
			assert.Equal(t, before.Runs[0], after.Runs[0])
			assert.Equal(t, taskstate.RunStatusSucceeded, after.Runs[1].Status)
			assert.Equal(t, taskmodel.StatusInProgress, afterTask.Status)
			assert.Len(t, fixture.agent.launches, 2)
		})
	}
}

func TestIntegrationWorkflowTaskRunRejectsClosedTaskWithoutChangingRecordedState(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	taskID := fixture.withOpenTask()
	repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.implementerEditsAndHandsOff(repo, func(checkout *memoryWorktree) { checkout.write("completed.txt", "implementation output\n") })
	requirePendingManualReview(t, runWithoutReviewDecision(t, fixture, taskID))
	// Record an approval without delivering anything. The operator closes the
	// source task after the destination becomes unavailable.
	publicationErr := errors.New("publication destination unavailable")
	fixture.options.Dependencies.FinalizationGit = unavailableEligibilityPublication{err: publicationErr}
	_, _, err := fixture.executeWithInput("a\n", "task", "run", taskID)
	require.ErrorIs(t, err, publicationErr)
	approved, _ := fixture.loadFinalTask(taskID)
	review, ok := taskstate.LatestReview(approved)
	require.True(t, ok)
	require.Equal(t, taskstate.ReviewStatusPassed, review.Status)
	assertTaskNotPublished(t, approved, fixture.backend.tasks[taskID])
	item := fixture.backend.tasks[taskID]
	item.Status = taskmodel.StatusClosed
	fixture.backend.tasks[taskID] = item
	before, beforeTask := fixture.loadFinalTask(taskID)
	refs := maps.Clone(repo.refs)

	stdout, stderr, err := fixture.execute("task", "run", item.ID)

	require.ErrorContains(t, err, "task is closed")
	assert.Empty(t, stdout)
	assert.Empty(t, stderr)
	final, finalTask := fixture.loadFinalTask(item.ID)
	assert.Equal(t, before, final)
	assert.Equal(t, beforeTask, finalTask)
	assert.Equal(t, refs, repo.refs)
	assert.Len(t, repo.worktrees, 2)
	assert.Len(t, fixture.agent.launches, 1)
}

type unavailableEligibilityPublication struct {
	delivery.Git
	err error
}

func (g unavailableEligibilityPublication) ObservePublicationInput(context.Context, gitmeta.PublicationInputRequest) (gitmeta.PublicationInputObservation, error) {
	return gitmeta.PublicationInputObservation{}, g.err
}

func TestIntegrationWorkflowTaskRunMissingExternalReferenceBlocksSetup(t *testing.T) {
	for _, source := range []string{"repository", "global"} {
		t.Run(source, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			before, item := fixture.loadFinalTask(taskID)
			template := "[{{external_ref}}] {{summary}}"
			if source == "global" {
				fixture.setConfig("publication", map[string]any{"title_template": template})
			} else {
				fixture.mustExecute("repo", "config", "set", "alpha", "title-template", template)
			}

			statusOutput, statusStderr, statusErr := fixture.execute("status", "--no-truncate")
			require.NoError(t, statusErr)
			stdout, stderr, err := fixture.execute("task", "run", taskID)

			assert.Contains(t, statusOutput, taskID)
			assert.Contains(t, statusOutput, "missing required external reference")
			assert.Empty(t, statusStderr)
			assert.ErrorContains(t, err, "missing required external reference")
			assert.ErrorContains(t, err, "orpheus task edit "+taskID+" --external-ref <reference>")
			assert.Empty(t, stdout)
			assert.Empty(t, stderr)
			assertPreparationRefused(t, fixture, repo, taskID, before, item)
		})
	}
}

func TestIntegrationWorkflowTaskRunDispatchesChildOfInProgressEpic(t *testing.T) {
	is := assert.New(t)
	fixture := newCommandWorkflow(t).withTaskRunner()
	fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	parentID := fixture.createOpenTask("Parent epic", "--type", "epic")
	fixture.mustExecute("task", "start", parentID)
	taskID := fixture.createOpenTask("Child task", "--parent", parentID)
	_, parent := fixture.loadFinalTask(parentID)
	fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	fixture.withAgentExitingWithoutCompletion(1)

	_, stderr, err := fixture.execute("task", "run", taskID)
	require.NoError(t, err, "task run; stderr: %s", stderr)

	childState, child := fixture.loadFinalTask(taskID)
	parentState, finalParent := fixture.loadFinalTask(parentID)
	require.Len(t, childState.Runs, 1)
	is.Equal(taskstate.RunStatusSucceeded, childState.Runs[0].Status)
	is.Equal(taskmodel.StatusInProgress, child.Status)
	is.Equal(parent.ID, child.Relations.ParentID)
	// Related rows reflect the child's new status, not a change to the parent.
	parent.RelatedItems, finalParent.RelatedItems = nil, nil
	is.Equal(parent, finalParent, "dispatching a child must not mutate its parent")
	is.Empty(parentState.Runs, "only the child should be dispatched")
}
