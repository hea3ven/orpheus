//go:build integration

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/testutil"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskShowJSONSharesEverySummaryFieldWithTaskList(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha", "op"), taskWorkflowRepoSpec("other", "Other", "other"))
	items := []taskmodel.Task{
		taskWFTask("op-ready", "Ready", taskmodel.StatusOpen, taskmodel.IssueTypeTask,
			taskWFDetails("Description\nwith newline", "Design", "Acceptance"), taskWFExternalRef("REF-1"), taskWFLabels("one", "two"),
			func(item *taskmodel.Task) { item.Relations.DependentIDs = []string{"op-blocked"} },
			taskWFCreated("2026-07-01T12:00:00Z"), taskWFUpdated("2026-07-02T12:00:00Z")),
		taskWFTask("op-blocked", "Blocked", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks("op-ready")),
		taskWFTask("op-native-blocked", "Native blocked", taskmodel.StatusBlocked, taskmodel.IssueTypeTask, taskWFMetadata(map[string]string{taskmodel.MetadataBranch: "retained-branch"})),
		taskWFTask("op-missing", "Missing dependency", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks("op-absent", "op-closed")),
		taskWFTask("op-epic", "Epic", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic),
		taskWFTask("op-empty", "Empty epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic),
		taskWFTask("op-waits", "Waits", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks("op-ready", "op-child"), taskWFParent("op-epic")),
		taskWFTask("op-child", "Child", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFParent("op-epic")),
		taskWFTask("op-closed", "Closed child", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFParent("op-epic")),
		taskWFTask("op-retired", "Cancelled child", taskmodel.StatusCancelled, taskmodel.IssueTypeTask, taskWFParent("op-epic")),
		taskWFTask("op-pr", "Pull request", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFMetadata(map[string]string{taskmodel.MetadataPRURL: "https://example.test/pr/1"})),
		taskWFTask("op-working", "Working", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFMetadata(map[string]string{
			taskmodel.MetadataBranch: "stale-branch", taskmodel.MetadataWorktree: "/fixture/stale", taskmodel.MetadataPRURL: "https://example.test/pr/old",
		})),
		taskWFTask("op-delivered", "Delivered", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
	}
	reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["alpha"]: {tasks: items}, repos["other"]: {},
	})
	delivery, err := testutil.DeliveredPRWork("alpha", "op-delivered", "/fixture/delivered", "task/op-delivered", "https://example.test/pr/2")
	require.NoError(t, err)
	saveReaderHistory(t, fixture, delivery)
	_, err = workfixture.NewStore(fixture.paths).SeedImplementation("alpha", "op-working", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repos["alpha"], TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "implementer", Branch: "main", Worktree: repos["alpha"]})
	require.NoError(t, err)

	listed, stderr := fixture.mustExecute("task", "list", "--repo", "alpha", "--json")
	assert.Empty(t, stderr)
	terminal, stderr := fixture.mustExecute("task", "list", "--repo", "alpha", "--status", "closed", "--status", "cancelled", "--json")
	assert.Empty(t, stderr)
	var activeSummaries, terminalSummaries []map[string]any
	require.NoError(t, json.Unmarshal([]byte(listed), &activeSummaries))
	require.NoError(t, json.Unmarshal([]byte(terminal), &terminalSummaries))
	wantStatuses := map[string]string{
		"op-ready": "ready", "op-blocked": "blocked", "op-native-blocked": "blocked", "op-missing": "needs_attention",
		"op-epic": "idle", "op-empty": "ready", "op-waits": "blocked", "op-child": "ready", "op-closed": "closed", "op-retired": "cancelled", "op-pr": "needs_attention", "op-working": "working", "op-delivered": "reviewing",
	}
	wantParents := map[string]string{"op-waits": "op-epic", "op-child": "op-epic", "op-closed": "op-epic", "op-retired": "op-epic"}
	var activeIDs, terminalIDs []any
	for _, summary := range activeSummaries {
		activeIDs = append(activeIDs, summary["id"])
	}
	for _, summary := range terminalSummaries {
		terminalIDs = append(terminalIDs, summary["id"])
	}
	assert.ElementsMatch(t, []any{"op-ready", "op-blocked", "op-native-blocked", "op-missing", "op-epic", "op-child", "op-pr", "op-working", "op-delivered", "op-empty", "op-waits"}, activeIDs)
	assert.Equal(t, []any{"op-closed", "op-retired"}, terminalIDs)
	summaries := append(activeSummaries, terminalSummaries...)
	for _, summary := range summaries {
		id := summary["id"].(string)
		t.Run(id, func(t *testing.T) {
			shown, stderr := fixture.mustExecute("task", "show", id, "--json")
			assert.Empty(t, stderr)
			var detail map[string]any
			require.NoError(t, json.Unmarshal([]byte(shown), &detail))
			var wantParent any
			if parent, ok := wantParents[id]; ok {
				wantParent = parent
			}
			assert.Equal(t, wantStatuses[id], summary["status"])
			assert.Equal(t, "Alpha", summary["repository_name"])
			assert.Equal(t, map[string]any{"parent": wantParent}, summary["relationships"])
			for field, value := range summary {
				assert.Contains(t, detail, field)
				if field == "relationships" {
					relations, ok := detail[field].(map[string]any)
					require.True(t, ok)
					assert.Contains(t, relations, "parent")
					assert.Equal(t, wantParent, relations["parent"])
					continue
				}
				assert.Equal(t, value, detail[field], "summary field %s", field)
			}
			assert.Len(t, detail, len(summary)+8, "show adds five content fields and three recorded-work fields")
			assert.NotContains(t, detail, "history")
			assertTaskShowWork(t, id, repos["alpha"], detail)
			if id == "op-missing" {
				assert.Equal(t, map[string]any{"parent": nil, "children": []any{}, "dependencies": []any{"op-absent", "op-closed"}, "dependents": []any{}}, detail["relationships"])
			}
			if id == "op-empty" {
				assert.Equal(t, map[string]any{"completed": float64(0), "total": float64(0)}, summary["epic_progress"])
				assert.Nil(t, summary["created_at"])
				assert.Nil(t, summary["updated_at"])
			}
			if id == "op-waits" {
				assert.Equal(t, map[string]any{"kind": "blocked_dependencies", "ids": []any{"op-child", "op-ready"}, "count": float64(2)}, summary["detail"])
			}
			if id == "op-epic" {
				assert.Equal(t, map[string]any{"completed": float64(1), "cancelled": float64(1), "total": float64(4)}, detail["epic_progress"])
				assert.Equal(t, map[string]any{"parent": nil, "children": []any{"op-child", "op-closed", "op-retired", "op-waits"}, "dependencies": []any{}, "dependents": []any{}}, detail["relationships"])
			}
			if id == "op-native-blocked" {
				assert.Equal(t, map[string]any{"parent": nil, "children": []any{}, "dependencies": []any{}, "dependents": []any{}}, detail["relationships"])
				assert.Equal(t, []any{}, detail["labels"])
				for _, key := range []string{"description", "design", "acceptance_criteria", "external_ref"} {
					assert.Equal(t, "", detail[key], key)
				}
				withHistory, _ := fixture.mustExecute("task", "show", id, "--history", "--json")
				var record map[string]any
				require.NoError(t, json.Unmarshal([]byte(withHistory), &record))
				assert.Equal(t, []any{}, record["history"])
				assert.Equal(t, map[string]any{"kind": "none"}, detail["detail"])
			}
			if id == "op-blocked" {
				assert.Equal(t, map[string]any{"parent": nil, "children": []any{}, "dependencies": []any{"op-ready"}, "dependents": []any{}}, detail["relationships"])
			}
			if id == "op-child" {
				assert.Equal(t, map[string]any{"parent": "op-epic", "children": []any{}, "dependencies": []any{}, "dependents": []any{}}, detail["relationships"])
			}
			if id == "op-ready" || id == "op-retired" {
				view := readWorkflowInspection(t, fixture, id)
				assert.Equal(t, id, view["task_id"])
				assert.Equal(t, "Alpha", view["repository_name"])
				assert.Equal(t, float64(0), view["workflow_count"])
				assert.Equal(t, "preparation", view["phase"])
				assert.Equal(t, []any{}, view["findings"])
				assert.NotContains(t, view, "status")
				for _, key := range []string{"workflow", "phase_number", "phase_attempt", "step", "work", "closure", "pending"} {
					assert.Contains(t, view, key)
					assert.Nil(t, view[key])
				}
				action, advice := "start_implementation", ""
				if id == "op-retired" {
					action, advice = "completed", "Task is cancelled."
				}
				assert.Equal(t, map[string]any{"action": action, "advice": advice, "attempt": nil, "step": nil, "pr_url": nil, "recovery": nil}, view["next"])
			}
			if id == "op-ready" {
				assert.Equal(t, map[string]any{"repository_name": "Alpha", "id": id, "title": "Ready", "issue_type": "task", "priority": float64(0), "status": "ready", "detail": map[string]any{"kind": "none"}, "relationships": map[string]any{"parent": nil}, "created_at": "2026-07-01T12:00:00Z", "updated_at": "2026-07-02T12:00:00Z"}, summary)
				assert.Equal(t, "Description\nwith newline", detail["description"])
				assert.Equal(t, "Design", detail["design"])
				assert.Equal(t, "Acceptance", detail["acceptance_criteria"])
				assert.Equal(t, "REF-1", detail["external_ref"])
				assert.Equal(t, []any{"one", "two"}, detail["labels"])
				assert.Equal(t, map[string]any{"parent": nil, "children": []any{}, "dependencies": []any{}, "dependents": []any{"op-blocked"}}, detail["relationships"])
			}
		})
	}
	assert.Contains(t, reads.directories(), repos["other"], "epics discover remote children even when output is repository-filtered")
	assert.Equal(t, 2, reads.count("list"), "show uses targeted membership queries, not full inventories")
	empty, _ := fixture.mustExecute("task", "list", "--repo", "other", "--json")
	assert.JSONEq(t, "[]", empty)

	retained, err := workstate.NewStore(fixture.paths).Load("alpha", "op-delivered")
	require.NoError(t, err)
	assert.Equal(t, delivery.Workflows, retained.Workflows, "inspection does not alter retained work")
}

func assertTaskShowWork(t *testing.T, id, repo string, detail map[string]any) {
	t.Helper()
	for _, field := range []string{"work", "pull_request", "next_action"} {
		require.Contains(t, detail, field)
	}
	switch id {
	case "op-native-blocked":
		assert.Equal(t, map[string]any{"branch": "retained-branch", "directory": nil, "baseline_commit": nil}, detail["work"])
		assert.Nil(t, detail["next_action"])
		assert.Nil(t, detail["pull_request"])
	case "op-working":
		assert.Equal(t, map[string]any{"directory": repo, "branch": "main", "baseline_commit": "initial-commit"}, detail["work"])
		assert.Equal(t, map[string]any{"url": "https://example.test/pr/old"}, detail["pull_request"], "the PR is a recorded fact despite active implementation")
		assert.Equal(t, "implementation_active", detail["next_action"])
	case "op-delivered":
		assert.Equal(t, map[string]any{"directory": "/fixture/delivered", "branch": "task/op-delivered", "baseline_commit": "initial-commit"}, detail["work"])
		assert.Equal(t, map[string]any{"url": "https://example.test/pr/2"}, detail["pull_request"])
		assert.Equal(t, "open_pr", detail["next_action"])
	case "op-pr":
		assert.Nil(t, detail["work"], "a link alone does not establish a work location")
		assert.Equal(t, map[string]any{"url": "https://example.test/pr/1"}, detail["pull_request"])
		assert.Equal(t, "needs_attention", detail["next_action"])
	default:
		assert.Nil(t, detail["work"])
		assert.Nil(t, detail["pull_request"])
		assert.Nil(t, detail["next_action"])
	}
}

func TestIntegrationWorkflowTaskShowJSONReadFailuresProduceNoJSON(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		task      taskmodel.Task
		getErrors map[string]error
		corrupt   bool
		want      string
	}{
		{name: "task read", task: taskWFTask("op-1", "Task", taskmodel.StatusOpen, taskmodel.IssueTypeTask), getErrors: map[string]error{"op-1": errors.New("relationship read failed")}, want: "relationship read failed"},
		{name: "dependency read", task: taskWFTask("op-1", "Task", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks("op-dep")), getErrors: map[string]error{"op-dep": errors.New("dependency unavailable")}, want: "dependency unavailable"},
		{name: "parent read", task: taskWFTask("op-1", "Task", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFParent("op-parent")), getErrors: map[string]error{"op-parent": errors.New("parent unavailable")}, want: "parent unavailable"},
		{name: "child read", task: taskWFTask("op-1", "Epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic, func(item *taskmodel.Task) { item.Relations.ChildIDs = []string{"op-child"} }), getErrors: map[string]error{"op-child": errors.New("child unavailable")}, want: "child unavailable"},
		{name: "local state", task: taskWFTask("op-1", "Task", taskmodel.StatusOpen, taskmodel.IssueTypeTask), corrupt: true, want: "load local task-state"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
			withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{scenario.task}, getErrors: scenario.getErrors}})
			if scenario.corrupt {
				writeMismatchedTaskState(t, fixture, "alpha", "op-1")
			}

			stdout, stderr, err := fixture.execute("task", "show", "op-1", "--json", "--history")

			require.Error(t, err, "main exits nonzero for command errors")
			assert.Empty(t, stdout)
			// main writes returned errors to stderr; relationship diagnostics may already be there.
			assert.Contains(t, stderr+err.Error(), scenario.want)

			if scenario.name == "task read" || scenario.corrupt {
				stdout, stderr, err := fixture.execute("task", "show", "workflow", "op-1", "--json")
				require.Error(t, err, "main exits nonzero and prints the command error to stderr")
				assert.Empty(t, stdout)
				assert.Contains(t, stderr+err.Error(), scenario.want)
			}
		})
	}
}

func TestIntegrationWorkflowTaskShowJSONRejectsIncompleteRelationships(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	fixture.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		return incompleteShowJSONBackend{}, nil
	}

	stdout, _, err := fixture.execute("task", "show", "op-1", "--json")

	require.ErrorContains(t, err, "incomplete relationships")
	assert.Empty(t, stdout)
}

type incompleteShowJSONBackend struct{}

func (incompleteShowJSONBackend) Get(context.Context, string) (taskmodel.Task, error) {
	return taskWFTask("op-1", "Task", taskmodel.StatusOpen, taskmodel.IssueTypeTask), nil
}

func (incompleteShowJSONBackend) List(context.Context) ([]taskmodel.Task, error) {
	return nil, errors.New("unexpected list")
}
