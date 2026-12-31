//go:build workflow

package cli_test

import (
	"encoding/json"
	"errors"
	"fmt"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/workfixture"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestIntegrationWorkflowTaskListListsAllActiveItemsWithStatusProjectionPresentation(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("local-alpha", "Local Alpha", "la"), taskWorkflowRepoSpec("managed-beta", "Managed Beta", "mb"))
	seedPublishedPollingTask(t, fixture, "managed-beta", "mb-1", repos["managed-beta"], "https://example.test/pr/1")
	reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["local-alpha"]: {tasks: []taskmodel.Task{
			taskWFTask("la-1", "Local active", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(2), taskWFDetails("Private requirements", "Private design", "Private acceptance"), taskWFMetadata(map[string]string{taskmodel.MetadataBranch: "task/la-1", taskmodel.MetadataWorktree: "/fixture/la-1"})),
			taskWFTask("la-closed", "Closed local task", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFPriority(1)),
		}},
		repos["managed-beta"]: {tasks: []taskmodel.Task{taskWFTask("mb-1", "Managed active", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFPriority(3), taskWFMetadata(map[string]string{taskmodel.MetadataPRURL: "https://example.test/pr/1"}))}},
	})

	stdout, stderr := fixture.mustExecute("task", "list")

	is.Empty(stderr)
	for _, want := range []string{"TASK_ID", "STATUS", "P", "TITLE", "REPO", "DETAIL", "Local Alpha", "la-1", "Ready", "2", "Local active", "Managed Beta", "mb-1", "Reviewing", "3", "Managed active", "https://example.test/pr/1"} {
		is.Contains(stdout, want)
	}
	for _, hidden := range []string{"REPO_ID", "TASK_PREFIX", "ORPHEUS", "local-alpha", "managed-beta", "task/la-1", "/fixture/la-1", "Private requirements", "Private design", "Private acceptance", "pr=https://example.test/pr/1", "la-closed", "orpheus.branch"} {
		is.NotContains(stdout, hidden)
	}
	jsonStdout, jsonStderr := fixture.mustExecute("task", "list", "--json")
	is.Empty(jsonStderr)
	var jsonEntries []taskViewJSONTaskEntry
	require.NoError(t, json.Unmarshal([]byte(jsonStdout), &jsonEntries))
	jsonIDs := make([]string, 0, len(jsonEntries))
	entriesByID := map[string]taskViewJSONTaskEntry{}
	for _, entry := range jsonEntries {
		jsonIDs = append(jsonIDs, entry.ID)
		entriesByID[entry.ID] = entry
	}
	is.Equal([]string{"la-1", "mb-1"}, jsonIDs)
	is.Equal("ready", entriesByID["la-1"].Status)
	is.Equal("reviewing", entriesByID["mb-1"].Status)
	is.Equal("task", entriesByID["la-1"].IssueType)
	is.Equal(4, reads.count("list"))
}

func TestIntegrationWorkflowTaskListScopesOneRegisteredRepository(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha Repo", "a"), taskWorkflowRepoSpec("beta", "Beta Repo", "b"))
	reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["alpha"]: {tasks: taskListScopeTasks()},
		repos["beta"]:  {tasks: []taskmodel.Task{taskWFTask("b-other", "Excluded task", taskmodel.StatusOpen, taskmodel.IssueTypeTask)}},
	})

	stdout, stderr, err := fixture.execute("task", "list", "--repo", "alpha")
	must.NoError(err)
	is.Empty(stderr)
	for _, want := range []string{"a-open", "a-epic", "Alpha Repo"} {
		is.Contains(stdout, want)
	}
	for _, hidden := range []string{"a-closed", "a-late", "a-other", "Beta Repo", "excluded backend should not be queried"} {
		is.NotContains(stdout, hidden)
	}

	jsonStdout, jsonStderr, jsonErr := fixture.execute("task", "list", "--repo", "a", "--json")
	must.NoError(jsonErr)
	is.Empty(jsonStderr)
	var jsonEntries []taskViewJSONTaskEntry
	must.NoError(json.Unmarshal([]byte(jsonStdout), &jsonEntries))
	jsonIDs := make([]string, 0, len(jsonEntries))
	for _, entry := range jsonEntries {
		jsonIDs = append(jsonIDs, entry.ID)
		is.Equal("Alpha Repo", entry.RepositoryName)
	}
	is.ElementsMatch([]string{"a-epic", "a-open", "a-old-ready", "a-unrelated-ready", "a-blocked"}, jsonIDs)

	// Task-only inventories still exclude unrelated sources; epics above query
	// all registered sources specifically to discover membership.
	reads = withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["alpha"]: {tasks: taskListScopeTasks()},
		repos["beta"]:  {err: errors.New("excluded backend should not be queried")},
	})
	filteredArgs := []string{"task", "list", "--repo", "Alpha Repo", "--query", "MATCH", "--type", "task", "--created-after", "2026-06-01", "--created-before", "2026-06-05", "--updated-after", "2026-06-02", "--updated-before", "2026-06-05"}
	closedArgs := append(append([]string{}, filteredArgs...), "--status", "closed")
	for _, sortMode := range []string{"created", "status"} {
		filteredStdout, filteredStderr, filteredErr := fixture.execute(append(append([]string{}, closedArgs...), "--sort", sortMode)...)
		must.NoError(filteredErr)
		is.Empty(filteredStderr)
		is.Contains(filteredStdout, "a-closed")
		for _, hidden := range []string{"a-open", "a-late", "a-epic", "a-other", "Beta Repo"} {
			is.NotContains(filteredStdout, hidden)
		}
	}
	for _, filter := range []struct {
		flags         []string
		ids, statuses []string
	}{
		{[]string{"--status", "closed"}, []string{"a-closed"}, []string{"closed"}},
		{[]string{"--status", " READY "}, []string{"a-open"}, []string{"ready"}},
		{[]string{"--status", "ready", "--status", "closed"}, []string{"a-closed", "a-open"}, []string{"closed", "ready"}},
	} {
		args := append(append([]string{}, filteredArgs...), "--sort", "updated", "--json")
		filteredJSON, filteredStderr := fixture.mustExecute(append(args, filter.flags...)...)
		is.Empty(filteredStderr)
		var entries []taskViewJSONTaskEntry
		must.NoError(json.Unmarshal([]byte(filteredJSON), &entries))
		var ids, statuses []string
		for _, entry := range entries {
			ids = append(ids, entry.ID)
			statuses = append(statuses, entry.Status)
		}
		is.Equal(filter.ids, ids, "%v", filter.flags)
		is.Equal(filter.statuses, statuses, "%v", filter.flags)
	}
	for _, flags := range [][]string{{"--status", "open"}, {"--type", "bug"}, {"--created-after", "not-a-date"}, {"--created-after", "2026-06-05", "--created-before", "2026-06-04"}} {
		out, _, err := fixture.execute(append([]string{"task", "list"}, flags...)...)
		must.Error(err, "%v", flags)
		is.Empty(out)
	}
	beforeUnknown := append([]string{}, reads.directories()...)
	originalFactory := fixture.options.Dependencies.TaskBackendFactory
	var created []string
	fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		created = append(created, source.Repository.ID)
		return originalFactory(source)
	}
	_, _, unknownErr := fixture.execute("task", "list", "--repo", "missing")
	must.Error(unknownErr)
	is.ErrorContains(unknownErr, `repo "missing" is not registered`)
	is.ErrorContains(unknownErr, "orpheus repo list")
	is.Equal(beforeUnknown, reads.directories())
	is.Empty(created, "unknown selector must not construct any backend")
	is.NotContains(reads.directories(), repos["beta"])
}

func taskListScopeTasks() []taskmodel.Task {
	return []taskmodel.Task{
		taskWFTask("a-closed", "MATCH closed task", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFPriority(1), taskWFCreated("2026-06-03T00:00:00Z"), taskWFUpdated("2026-06-03T00:00:00Z")),
		taskWFTask("a-open", "match open task", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(1), taskWFCreated("2026-06-03T00:00:00Z"), taskWFUpdated("2026-06-03T00:00:00Z")),
		taskWFTask("a-late", "match updated too late", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFPriority(1), taskWFCreated("2026-06-03T00:00:00Z"), taskWFUpdated("2026-06-06T00:00:00Z")),
		taskWFTask("a-epic", "Match epic excluded by type", taskmodel.StatusOpen, taskmodel.IssueTypeEpic, taskWFPriority(1), taskWFCreated("2026-06-03T00:00:00Z"), taskWFUpdated("2026-06-03T00:00:00Z")),
		taskWFTask("a-other", "unrelated", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFPriority(1), taskWFCreated("2026-06-03T00:00:00Z"), taskWFUpdated("2026-06-03T00:00:00Z")),
		taskWFTask("a-old-ready", "match ready outside the date window", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFCreated("2026-05-01T00:00:00Z"), taskWFUpdated("2026-06-03T00:00:00Z")),
		taskWFTask("a-unrelated-ready", "unrelated ready task", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFCreated("2026-06-03T00:00:00Z"), taskWFUpdated("2026-06-03T00:00:00Z")),
		taskWFTask("a-blocked", "match but blocked", taskmodel.StatusBlocked, taskmodel.IssueTypeTask, taskWFCreated("2026-06-03T00:00:00Z"), taskWFUpdated("2026-06-03T00:00:00Z")),
	}
}

// Filter the displayed tasks, not the relationship evidence used to classify them.
func TestIntegrationWorkflowFilteredTaskListKeepsRelationshipContext(t *testing.T) {
	f := newCommandWorkflow(t)
	repo := registerWorkflowRepo(t, f, "alpha", "Alpha Repo", "a")
	// Corrupt persisted state on unselected relationship context and blocked output
	// candidates must not produce spurious failures when projecting filtered views.
	for _, taskID := range []string{"a-done", "a-parent", "a-child", "a-waiting", "a-dep"} {
		writeMismatchedTaskState(t, f, "alpha", taskID)
	}
	_, err := workfixture.NewStore(f.paths).SeedImplementation("alpha", "a-running", implementation.Reservation{
		Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Agent:   "recorder",
	})
	require.NoError(t, err)
	source := taskSourceResult{tasks: []taskmodel.Task{
		taskWFTask("a-epic", "Selected epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic),
		taskWFTask("a-done", "Completed child", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFParent("a-epic")),
		taskWFTask("a-parent", "Idle epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic),
		taskWFTask("a-child", "Selected child", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFParent("a-parent")),
		taskWFTask("a-waiting", "Selected dependent", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks("a-dep")),
		taskWFTask("a-dep", "Unfinished prerequisite", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
		taskWFTask("a-running", "Selected running", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
	}}
	withWorkflowSources(t, f, map[string]taskSourceResult{repo: source})
	out, stderr := f.mustExecute("task", "list", "--query", "Selected", "--json")
	assert.Empty(t, stderr)
	var rows []taskViewJSONTaskEntry
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	byID := map[string]taskViewJSONTaskEntry{}
	for _, row := range rows {
		byID[row.ID] = row
	}
	require.Len(t, rows, 4)
	assert.Equal(t, &taskViewJSONEpicProgress{Completed: 1, Total: 1}, byID["a-epic"].EpicProgress)
	assert.Equal(t, "parent_not_ready", byID["a-child"].Detail.Kind)
	assert.Equal(t, "a-parent", byID["a-child"].Detail.ID)
	assert.Equal(t, "blocked_dependency", byID["a-waiting"].Detail.Kind)
	assert.Equal(t, "a-dep", byID["a-waiting"].Detail.ID)
	assert.Equal(t, "working", byID["a-running"].Status)
	assert.Equal(t, taskViewJSONDetail{Kind: "run_running", Attempt: 1}, byID["a-running"].Detail)

	// When filtered output candidates are all blocked by relationship context,
	// an unreadable task-state directory must not fail the query.
	require.NoError(t, state.SetMemoryDataListError(f.paths, func(rel string) error {
		if rel == "repos/alpha/tasks" {
			return errors.New("read task-state directory")
		}
		return nil
	}))
	out, stderr = f.mustExecute("task", "list", "--query", "Selected dependent", "--json")
	assert.Empty(t, stderr)
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, "a-waiting", rows[0].ID)
	assert.Equal(t, "blocked_dependency", rows[0].Detail.Kind)
	assert.Equal(t, "a-dep", rows[0].Detail.ID)
	require.NoError(t, state.SetMemoryDataListError(f.paths, nil))

	// A failed lookup isn't evidence that the prerequisite doesn't exist, and a
	// dependency lookup failure must not skip the subsequent parent lookup.
	bothFailing := taskWFTask("a-both", "Selected dual failure", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFParent("a-parent"), taskWFBlocks("a-dep"))
	source.tasks = []taskmodel.Task{bothFailing}
	source.getErrors = map[string]error{
		"a-dep":    errors.New("prerequisite read failed"),
		"a-parent": errors.New("parent read failed"),
	}
	withWorkflowSources(t, f, map[string]taskSourceResult{repo: source})
	out, diagnostics, err := f.execute("task", "list", "--query", "a-both", "--json")
	require.Error(t, err)
	assert.Contains(t, diagnostics, "prerequisite read failed")
	assert.Contains(t, diagnostics, "parent read failed")
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, "a-both", rows[0].ID)
	assert.Equal(t, "relationship_context_unavailable", rows[0].Detail.Kind)
	assert.Equal(t, "a-parent", rows[0].Detail.ID)

	// Complete relationships and RelatedItems supplied on list, context, and detail
	// reads must be reused without redundant backend Get or child-filter queries.
	child := taskWFTask("a-child", "Done child", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFParent("a-epic"))
	parent := taskWFTask("a-parent", "Active parent", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic)
	blocker := taskWFTask("a-blocker", "Closed blocker", taskmodel.StatusClosed, taskmodel.IssueTypeTask)
	secondDep := taskWFTask("a-second", "Second dep", taskmodel.StatusClosed, taskmodel.IssueTypeTask)
	firstDep := taskWFTask("a-first", "First dep", taskmodel.StatusClosed, taskmodel.IssueTypeTask, func(item *taskmodel.Task) {
		item.RelatedItems = []taskmodel.Task{secondDep}
	})
	epic := taskWFTask("a-epic", "Supplied epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic, func(item *taskmodel.Task) {
		item.Relations = taskmodel.RelationSummary{Complete: true, ParentID: parent.ID, ChildIDs: []string{child.ID}, ChildCount: 1, DependencyIDs: []string{blocker.ID}}
		item.RelatedItems = []taskmodel.Task{child, parent}
	})
	chained := taskWFTask("a-chained", "Supplied chain", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks(firstDep.ID, secondDep.ID))
	reads := withWorkflowSources(t, f, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{epic, blocker, chained, firstDep}}})

	out, _ = f.mustExecute("task", "list", "--query", "Supplied epic", "--json")
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, &taskViewJSONEpicProgress{Completed: 1, Total: 1}, rows[0].EpicProgress)
	assert.Equal(t, 1, reads.count("list_filtered"), "complete epic children must not issue a child filter query")
	assert.Equal(t, 1, reads.count("get"), "supplied parent and child must leave only the missing blocker lookup")

	reads = withWorkflowSources(t, f, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{chained, firstDep}}})
	out, _ = f.mustExecute("task", "list", "--query", "Supplied chain", "--json")
	require.NoError(t, json.Unmarshal([]byte(out), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, "ready", rows[0].Status)
	assert.Equal(t, 1, reads.count("get"), "RelatedItems from the first context read must satisfy the second dependency")

	reads = withWorkflowSources(t, f, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{epic, blocker}}})
	shown, _ := f.mustExecute("task", "show", "a-epic")
	assert.Contains(t, shown, "Epic progress: 1/1 done")
	assert.Equal(t, 0, reads.count("list_filtered"), "task show must not issue child filter queries for complete details")
	assert.Equal(t, 2, reads.count("get"), "task show must fetch only the target epic and its missing blocker")
}

func TestIntegrationWorkflowTaskListReportsSelectedRepositoryFailure(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Broken Repo", "a"), taskWorkflowRepoSpec("beta", "Healthy Repo", "b"))
	reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{repos["alpha"]: {err: errors.New("selected backend failed")}, repos["beta"]: {tasks: []taskmodel.Task{taskWFTask("b-1", "Excluded healthy task", taskmodel.StatusOpen, taskmodel.IssueTypeTask)}}})

	stdout, stderr, err := fixture.execute("task", "list", "--repo", "a")

	must.Error(err)
	is.ErrorContains(err, "task list completed with 1 repo failure")
	is.Empty(flatTaskTableIDs(stdout))
	is.NotContains(stdout, "Broken Repo")
	is.Contains(stderr, "task list: repo alpha")
	is.Contains(stderr, "selected backend failed")
	is.NotContains(stdout, "Healthy Repo")
	is.NotContains(stderr, "Healthy Repo")
	is.NotContains(reads.directories(), repos["beta"])
}

func TestIntegrationWorkflowTaskListReportsPartialRepoFailures(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("broken", "Broken Repo", "br"), taskWorkflowRepoSpec("ok", "OK Repo", "ok"))
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repos["broken"]: {err: errors.New("bd exploded")}, repos["ok"]: {tasks: []taskmodel.Task{taskWFTask("ok-1", "Listed despite another repo failure", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(1))}}})

	stdout, stderr, err := fixture.execute("task", "list")

	must.Error(err)
	is.ErrorContains(err, "task list completed with 1 repo failure")
	is.Equal([]string{"ok-1"}, flatTaskTableIDs(stdout))
	for _, want := range []string{"TASK_ID", "OK Repo", "Listed despite another repo failure"} {
		is.Contains(stdout, want)
	}
	is.NotContains(stdout, "Broken Repo")
	is.NotContains(stdout, "bd exploded")
	for _, want := range []string{"task list: repo broken", "needs attention", "Broken Repo", "prefix br", "bd exploded"} {
		is.Contains(stderr, want)
	}
	jsonStdout, jsonStderr, jsonErr := fixture.execute("task", "list", "--status", "ready", "--json")
	must.ErrorContains(jsonErr, "task list completed with 1 repo failure")
	is.Contains(jsonStderr, "task list: repo broken")
	is.Contains(jsonStderr, "bd exploded")
	var jsonEntries []taskViewJSONTaskEntry
	must.NoError(json.Unmarshal([]byte(jsonStdout), &jsonEntries))
	must.Len(jsonEntries, 1)
	is.Equal("ok-1", jsonEntries[0].ID)
	is.Equal("ready", jsonEntries[0].Status)
	is.Equal("OK Repo", jsonEntries[0].RepositoryName)

	t.Run("task state load failure", func(t *testing.T) {
		f := newCommandWorkflow(t)
		r := saveTaskWorkflowRepos(t, f, taskWorkflowRepoSpec("ok", "OK Repo", "ok"))
		_, err := workfixture.NewStore(f.paths).SeedImplementation("ok", "ok-running", implementation.Reservation{
			Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
			Agent:   "recorder",
		})
		require.NoError(t, err)
		writeMismatchedTaskState(t, f, "ok", "ok-corrupt")
		withWorkflowSources(t, f, map[string]taskSourceResult{
			r["ok"]: {tasks: []taskmodel.Task{
				taskWFTask("ok-1", "Ready task", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
				taskWFTask("ok-running", "Running task", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
				taskWFTask("ok-corrupt", "Corrupt task", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
			}},
		})

		out, errOut, runErr := f.execute("task", "list", "--json")

		require.ErrorContains(t, runErr, "task list completed with 1 repo failure")
		for _, want := range []string{"task list: repo ok", "source=task_state", "operation=load", "workflow document identity does not match ok/ok-corrupt"} {
			assert.Contains(t, errOut, want)
		}
		var rows []taskViewJSONTaskEntry
		require.NoError(t, json.Unmarshal([]byte(out), &rows))
		byID := make(map[string]taskViewJSONTaskEntry, len(rows))
		for _, row := range rows {
			byID[row.ID] = row
		}
		assert.Equal(t, "ready", byID["ok-1"].Status)
		assert.Equal(t, "working", byID["ok-running"].Status)
		assert.Equal(t, "idle", byID["ok-corrupt"].Status)
	})

	t.Run("task state inventory failure with relevant candidates", func(t *testing.T) {
		f := newCommandWorkflow(t)
		r := saveTaskWorkflowRepos(t, f, taskWorkflowRepoSpec("broken", "Broken State Repo", "bs"), taskWorkflowRepoSpec("healthy", "Healthy Repo", "hl"))
		_, err := workfixture.NewStore(f.paths).SeedImplementation("healthy", "hl-running", implementation.Reservation{
			Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
			Agent:   "recorder",
		})
		require.NoError(t, err)
		require.NoError(t, state.SetMemoryDataListError(f.paths, func(rel string) error {
			if rel == "repos/broken/tasks" {
				return errors.New("read task-state directory")
			}
			return nil
		}))
		withWorkflowSources(t, f, map[string]taskSourceResult{
			r["broken"]:  {tasks: []taskmodel.Task{taskWFTask("bs-1", "Candidate with unreadable inventory", taskmodel.StatusOpen, taskmodel.IssueTypeTask)}},
			r["healthy"]: {tasks: []taskmodel.Task{taskWFTask("hl-running", "Healthy running task", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)}},
		})

		out, errOut, runErr := f.execute("task", "list", "--json")

		require.ErrorContains(t, runErr, "task list completed with 1 repo failure")
		for _, want := range []string{"task list: repo broken", "source=task_state", "operation=list", "read task-state directory"} {
			assert.Contains(t, errOut, want)
		}
		var rows []taskViewJSONTaskEntry
		require.NoError(t, json.Unmarshal([]byte(out), &rows))
		byID := make(map[string]taskViewJSONTaskEntry, len(rows))
		for _, row := range rows {
			byID[row.ID] = row
		}
		assert.Equal(t, "working", byID["hl-running"].Status)
		assert.Equal(t, "ready", byID["bs-1"].Status)
	})
}

func TestIntegrationWorkflowTaskShowResolvesPrefixQueriesOnlyResolvedRepoAndRendersDetails(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("local-alpha", "Local Alpha", "la"), taskWorkflowRepoSpec("managed-beta", "Managed Beta", "mb"))
	item := taskWFTask("la-42", "Implement local task show", taskmodel.StatusOpen, taskmodel.IssueTypeTask,
		taskWFPriority(2), taskWFExternalRef("TREX-1234"), taskWFLabels("m2", "task-show"),
		taskWFDetails("Render a backend-neutral detail view.\nKeep it read-only.", "Use prefix resolution and the task backend.", "Only the resolved repo is queried."),
		taskWFParent("la-epic"), taskWFBlocks("la-done", "la-open"),
		func(item *taskmodel.Task) { item.Relations.DependentIDs = []string{"la-later"} })
	reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["local-alpha"]: {tasks: []taskmodel.Task{
			item,
			taskWFTask("la-epic", "Active epic", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic),
			taskWFTask("la-done", "Closed prerequisite", taskmodel.StatusClosed, taskmodel.IssueTypeTask),
			taskWFTask("la-open", "Open prerequisite", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
		}},
		repos["managed-beta"]: {err: errors.New("unrelated repository unavailable")},
	})

	stdout, stderr := fixture.mustExecute("task", "show", "la-42")

	is.Empty(stderr)
	for _, want := range []string{"Repository: Local Alpha", "ID: la-42", "Title: Implement local task show", "External reference: TREX-1234", "Status: blocked", "Status detail: blocked by la-open", "Priority: 2", "Type: task", "Labels: m2, task-show", "Description:", "Render a backend-neutral detail view.", "Keep it read-only.", "Design: Use prefix resolution and the task backend.", "Acceptance criteria: Only the resolved repo is queried.", "Parent epic: la-epic", "Prerequisites (block this task): la-done, la-open", "Dependents (blocked by this task): la-later"} {
		is.Contains(stdout, want)
	}
	for _, hidden := range []string{"local-alpha", "Task prefix:", "Status: open", "managed-beta", "Work directory:", "Workflow next action:", "Children:", "History:"} {
		is.NotContains(stdout, hidden)
	}
	is.NotContains(reads.directories(), repos["managed-beta"])
}

func TestIntegrationWorkflowTaskShowEpicRendersSortedDirectChildrenWithProjectedStatus(t *testing.T) {
	for _, scenario := range []string{"empty", "with children"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("local-alpha", "Local Alpha", "la"), taskWorkflowRepoSpec("managed-beta", "Managed Beta", "mb"))
			epic := taskWFTask("la-epic", "Plan release", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic)
			local, remote := []taskmodel.Task{epic}, []taskmodel.Task{}
			if scenario == "with children" {
				epic.Relations.ChildIDs = []string{"la-missing"}
				local[0] = epic
				local = append(local,
					taskWFTask("la-child-z", "Closed task", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFParent("la-epic")),
					taskWFTask("la-child-b", "Nested epic", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic, taskWFParent("la-epic")),
					taskWFTask("la-grandchild", "Must not appear", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFParent("la-child-b")),
				)
				remote = append(remote, taskWFTask("mb-child", "Cancelled task", taskmodel.StatusCancelled, taskmodel.IssueTypeTask, taskWFParent("la-epic")))
			}
			withWorkflowSources(t, fixture, map[string]taskSourceResult{repos["local-alpha"]: {tasks: local}, repos["managed-beta"]: {tasks: remote}})

			stdout, stderr := fixture.mustExecute("task", "show", "la-epic")

			assert.Empty(t, stderr)
			if scenario == "empty" {
				assert.Contains(t, stdout, "Epic progress: no child tasks")
				assert.NotContains(t, stdout, "Children:")
				return
			}
			assert.Contains(t, stdout, "Epic progress: 1/4 (incomplete) done, 1 cancelled")
			previous := strings.Index(stdout, "Children:")
			require.NotEqual(t, -1, previous)
			for _, want := range []string{"la-child-b · idle · epic · Nested epic", "la-child-z · closed · task · Closed task", "la-missing (details unavailable)", "mb-child · cancelled · task · Cancelled task"} {
				index := strings.Index(stdout, want)
				assert.Greater(t, index, previous, want)
				previous = index
			}
			assert.NotContains(t, stdout, "la-grandchild")
			assert.NotContains(t, stdout, "in_progress")
		})
	}
}

func TestIntegrationWorkflowTaskStatsReportsExecutionsAndTheirModelPair(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-1", "Stats", taskmodel.StatusCancelled, taskmodel.IssueTypeTask, taskWFPriority(1))}}})
	start := workflowTime("2026-07-07T10:00:00Z")
	snapshot := readerDeliveredHistory(t, "alpha", "op-1", repo, "orpheus/op-1", start)
	w := &snapshot.Workflows[0]
	implementation := &w.Phases[1].(*workmodel.ImplementationPhase).Execution
	implementation.Args = []string{"exec", "--model", "gpt-5"}
	implementation.Session = &workmodel.Session{ID: "session-123", LogPath: "/fixture/codex.jsonl"}
	implementation.Usage = &workmodel.Usage{InputTokens: 123, CachedInputTokens: 45, OutputTokens: 67, ReasoningOutputTokens: 8, TotalTokens: 190}
	implementation.Cost = &workmodel.UsageCost{Kind: "estimated_api_equivalent", Currency: "USD", AmountMicroUSD: 773, Pricing: &workmodel.UsagePricing{Provider: "openai", Model: "gpt-5", ServiceTier: "standard", Source: "fixture"}}
	implementation.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_codex_session", CandidateCount: 1}
	reviewer := &w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution
	reviewer.Model = "review-model"
	reviewer.Args = []string{"exec", "--model", "review-model", "review"}
	reviewer.Session = &workmodel.Session{ID: "review-session-123", LogPath: "/fixture/codex-review.jsonl"}
	reviewer.Usage = &workmodel.Usage{InputTokens: 20, CachedInputTokens: 5, OutputTokens: 30, ReasoningOutputTokens: 7, TotalTokens: 50}
	reviewer.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_codex_session", CandidateCount: 1}
	w.Phases[4].(*workmodel.ExternalReviewPhase).BranchSyncs = []workmodel.BranchSync{{StartedAt: start.Add(20 * time.Minute), Checkpoint: workmodel.BranchSyncCheckpoint{LocalHead: "fixture-output", RemoteHead: "fixture-output", MergeSource: "destination-head"}, ConflictResolution: &workmodel.ConflictResolution{Files: []string{"conflict.txt"}, Execution: workmodel.AgentExecution{Profile: "sync-profile", Harness: "codex", Model: "gpt-5", Command: "codex", Args: []string{"exec", "--profile", "sync-profile"}, SessionName: "sync-conflict-op-1", StartedAt: start.Add(20 * time.Minute), Process: &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(32 * time.Minute)}, Session: &workmodel.Session{ID: "sync-session-123", LogPath: "/fixture/codex-sync.jsonl"}, Usage: &workmodel.Usage{InputTokens: 120, CachedInputTokens: 10, OutputTokens: 45, ReasoningOutputTokens: 5, TotalTokens: 165}, Cost: &workmodel.UsageCost{Kind: "estimated_api_equivalent", Currency: "USD", AmountMicroUSD: 589, Pricing: &workmodel.UsagePricing{Provider: "openai", Model: "gpt-5", ServiceTier: "standard", Source: "fixture"}}, UsageCapture: workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_codex_session", CandidateCount: 1}}}, LocalCommit: &workmodel.BranchSyncCommit{Head: "merge123", ObservedAt: start.Add(33 * time.Minute)}, Push: &workmodel.BranchSyncPush{ObservedAt: start.Add(34 * time.Minute)}}}
	seedPreThreadHistory(t, fixture, snapshot)
	assertRetiredTaskHistory(t, fixture)

	stdout, stderr := fixture.mustExecute("task", "stats", "op-1")

	is.Empty(stderr)
	for _, want := range []string{"Executions", "Estimated cost uses harness-reported estimates", "implementation", "codex-profile", "codex", "gpt-5", `"codex" "exec" "--model" "gpt-5"`, "2026-07-07T10:00:00Z", "2026-07-07T10:02:00Z", "2m0s", "succeeded", "session-123", "total=190 input=123 cached_input=45 output=67 reasoning_output=8", "estimated API-equivalent cost=$0.000773", "review-agent", "ai-review", "review-session-123", "total=50 input=20 cached_input=5 output=30 reasoning_output=7", "combined"} {
		is.Contains(stdout, want)
	}
	for _, want := range []string{"sync-conflict-resolution", "sync-profile", `"codex" "exec" "--profile" "sync-profile"`, "2026-07-07T10:32:00Z", "12m0s", "sync-session-123", "total=165 input=120 cached_input=10 output=45 reasoning_output=5"} {
		is.Contains(stdout, want)
	}
	is.Regexp(`(?m)^sync-conflict-resolution\s+1\s+12m0s\s+-\s+-\s+-\s+1/1\s+0/1\s+165\s+120\s+10\s+45\s+5\s+\$0\.000589\s+0\s+0$`, stdout)

	pairs, _ := fixture.mustExecute("task", "stats", "--group", "day", "--view", "model-pair", "--from", "2026-07-01", "--to", "2026-07-31")
	is.Contains(pairs, "No completed tasks in the selected window.", "cancelled tasks must be excluded from aggregate views")
	reviews, _ := fixture.mustExecute("task", "stats", "--group", "day", "--view", "review", "--from", "2026-07-01", "--to", "2026-07-31")
	is.Contains(reviews, "No completed tasks in the selected window.", "cancelled tasks must be excluded from aggregate views")
}

func assertRetiredTaskHistory(t *testing.T, f *workflowFixture) {
	t.Helper()
	history, _ := f.mustExecute("task", "show", "op-1", "--history")
	assert.Contains(t, history, "Status: cancelled")
	assert.Contains(t, history, "2026-07-07T10:12:00Z Review attempt 1 passed")
	assert.Contains(t, history, "https://github.test/org/repo/pull/42")
	attempt := readReviewInspectionJSON(t, f, "op-1", "1")
	assert.Equal(t, "passed", attempt["status"])
	assert.NotContains(t, attempt, "findings")
	threads, _ := f.mustExecute("task", "show", "thread", "op-1", "--json")
	assert.JSONEq(t, "[]", threads)
}

func TestIntegrationWorkflowTaskStatsReportsKnownAndMissingMeasurementsIndependently(t *testing.T) {
	start := workflowTime("2026-07-07T10:00:00Z")
	const missing = "matching_pi_session_has_no_assistant_usage"
	piCost := piReportedCost(1240)
	piSession := &taskstate.AgentSession{ID: "pi-session", LogPath: "/fixture/pi.jsonl"}
	for _, tc := range []struct {
		name, harness, model string
		facts                taskstate.RecordRunUsageOptions
		usage, cost, totals  string
	}{
		{"tokens without pricing", "codex", "vendor-model", taskstate.RecordRunUsageOptions{
			Usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_codex_session"},
		}, "total=150 input=100 cached_input=0 output=50 reasoning_output=0", "unknown: cost was not recorded", `150\s+100\s+0\s+50\s+0\s+\$0\.000000\s+0\s+1`},
		{"tokens and reported cost", "pi", "openai-codex/gpt-5.5", taskstate.RecordRunUsageOptions{
			Session: piSession, Usage: &taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 20, OutputTokens: 30, ReasoningOutputTokens: 5, TotalTokens: 130}, UsageCost: piCost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_pi_session"},
		}, "total=130 input=100 cached_input=20 output=30 reasoning_output=5", "Pi-reported estimated cost=$0.001240", `130\s+100\s+20\s+30\s+5\s+\$0\.001240\s+0\s+0`},
		{"cost only", "pi", "openai-codex/gpt-5.5", taskstate.RecordRunUsageOptions{
			Session: piSession, UsageCost: piCost, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: missing},
		}, "unknown: " + missing, "Pi-reported estimated cost=$0.001240", `0\s+0\s+0\s+0\s+0\s+\$0\.001240\s+1\s+0`},
		{"neither measured", "pi", "openai-codex/gpt-5.5", taskstate.RecordRunUsageOptions{
			UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: missing, CandidateCount: 1},
		}, "unknown: " + missing + " (candidates=1)", "", `0\s+0\s+0\s+0\s+0\s+\$0\.000000\s+1\s+1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandWorkflow(t)
			repo := registerWorkflowRepo(t, f, "alpha", "Alpha", "op")
			withWorkflowSources(t, f, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{anInProgressTask("op-1")}}})
			f.recordStatsRun(repo, "op-1", tc.harness, tc.model, start, start.Add(2*time.Minute), tc.facts)
			out, stderr := f.mustExecute("task", "stats", "op-1")
			assert.Empty(t, stderr)
			assert.Contains(t, out, tc.harness+"-profile")
			assert.Contains(t, out, tc.model)
			assert.Contains(t, out, tc.usage)
			if tc.cost == "" {
				assert.NotContains(t, out, "Pi-reported estimated cost=")
			} else {
				assert.Contains(t, out, tc.cost)
			}
			if tc.facts.UsageCost != nil {
				assert.Contains(t, out, "pi-session")
				assert.Contains(t, out, "kind=pi_reported_estimated")
				assert.Contains(t, out, "source=Pi usage.cost.total")
			}
			assert.Regexp(t, `(?m)^implementation\s+1\s+2m0s\s+-\s+-\s+-\s+1/1\s+0/1\s+`+tc.totals+"$", out)
		})
	}
}

func TestIntegrationWorkflowTaskStatsAggregateGroupsResolvedTasksByDay(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-1", "First", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFCreated("2026-07-01T00:00:00Z"), taskWFClosed("2026-07-02T12:00:00Z")), taskWFTask("op-2", "Second", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFCreated("2026-07-02T08:00:00Z"), taskWFClosed("2026-07-02T18:00:00Z")), taskWFTask("op-3", "Unknown usage", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-03T11:00:00Z")), taskWFTask("op-open", "Still open", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFCreated("2026-07-03T12:00:00Z"))}}})
	fixture.recordStatsRun(repo, "op-1", "codex", "gpt-5", workflowTime("2026-07-02T10:00:00Z"), workflowTime("2026-07-02T10:30:00Z"), taskstate.RecordRunUsageOptions{
		Usage:     &taskstate.AgentUsage{InputTokens: 1230, CachedInputTokens: 450, OutputTokens: 670, ReasoningOutputTokens: 80, TotalTokens: 1900},
		UsageCost: &taskstate.AgentUsageCost{Kind: "estimated_api_equivalent", Currency: "USD", AmountMicroUSD: 7731, Pricing: &taskstate.AgentUsagePricing{Provider: "openai", Model: "gpt-5", ServiceTier: "standard", Source: "fixture"}},
	})
	fixture.recordStatsRun(repo, "op-2", "codex", "vendor-model", workflowTime("2026-07-02T16:00:00Z"), workflowTime("2026-07-02T16:20:00Z"), taskstate.RecordRunUsageOptions{Usage: &taskstate.AgentUsage{InputTokens: 1000, OutputTokens: 150, TotalTokens: 1150}})
	fixture.recordStatsRun(repo, "op-3", "codex", "gpt-5", workflowTime("2026-07-03T10:00:00Z"), workflowTime("2026-07-03T10:15:00Z"), taskstate.RecordRunUsageOptions{})
	stdout, stderr := fixture.mustExecute("task", "stats", "--group", "day", "--from", "2026-07-02", "--to", "2026-07-03")
	is.Empty(stderr)
	is.Contains(stdout, "Recap · completed tasks · UTC · by completion day")
	is.Contains(stdout, "Window: 2026-07-02 to 2026-07-03")
	is.NotContains(stdout, "Excluded:", "open tasks are excluded without warning")
	is.Regexp(`(?m)^2026-07-02\s+2\s+2h\s+0/2\s+1\.5k\s+<\$0\.01$`, stdout)
	is.Regexp(`(?m)^2026-07-03\s+1\s+1h\s+0/1\s+-\s+-$`, stdout)
	is.Contains(stdout, "Tokens: 2026-07-03 0/1.")
	is.Contains(stdout, "Cost: 2026-07-02 1/2, 2026-07-03 0/1.")
	thru, stderr := fixture.mustExecute("task", "stats", "--view", "throughput", "--group", "day", "--from", "2026-07-02", "--to", "2026-07-03")
	is.Empty(stderr)
	is.Contains(thru, "Throughput · completed tasks · UTC · by completion day")
	is.Regexp(`(?m)^2026-07-02\s+2\s+23h\s+2h\s+-\s+2h$`, thru)
	is.Regexp(`(?m)^2026-07-03\s+1\s+-\s+1h\s+-\s+1h$`, thru)
	stdout, stderr = fixture.mustExecute("task", "stats", "--group", "day", "--view", "consumption", "--from", "2026-07-02", "--to", "2026-07-02", "--repo", "alpha", "--detail")
	is.Empty(stderr)
	is.Contains(stdout, "Consumption · completed tasks · UTC · by completion day")
	is.Contains(stdout, "Window: 2026-07-02 to 2026-07-02 · repo: alpha")
	is.Regexp(`(?m)^2026-07-02\s+2\s+3\.1k\s+1\.5k\s+<\$0\.01\*\s+<\$0\.01$`, stdout)
	is.Contains(stdout, "$0.007731 partial")
	is.Contains(stdout, "Cost: 2026-07-02 1/2.")
}

func TestIntegrationWorkflowTaskStatsAggregateRepoFilterSkipsUnselectedRepoFailures(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha", "op"), taskWorkflowRepoSpec("beta", "Beta", "bt"))
	reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{repos["alpha"]: {tasks: []taskmodel.Task{taskWFTask("op-1", "Selected", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-02T12:00:00Z"))}}, repos["beta"]: {err: errors.New("bd exploded")}})
	stdout, stderr := fixture.mustExecute("task", "stats", "--group", "month", "--repo", "alpha", "--from", "2026-07-01", "--to", "2026-07-31")
	is.Empty(stderr)
	is.Contains(stdout, "Recap · completed tasks · UTC · by completion month")
	is.Contains(stdout, "Window: 2026-07-01 to 2026-07-31 · repo: alpha")
	is.NotContains(stdout, "Excluded:")
	is.Regexp(`(?m)^2026-07\s+1\s+-\s+0/1\s+-\s+-$`, stdout)
	flat := strings.Join(strings.Fields(stdout), " ")
	is.Contains(flat, "Flow: 2026-07 0/1 (0 built).")
	is.Contains(flat, "Tokens: 2026-07 0/1 (0 with execs).")
	is.Contains(flat, "Cost: 2026-07 0/1 (0 with execs).")
	is.NotContains(reads.directories(), repos["beta"])
}

func TestIntegrationWorkflowTaskStatsIncludesEpicOnlyWhenSelectedDirectly(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{
		taskWFTask("op-epic", "Closed epic", taskmodel.StatusClosed, taskmodel.IssueTypeEpic, taskWFClosed("2026-07-02T12:00:00Z")),
		taskWFTask("op-epic-corrupt", "Closed epic with corrupt state", taskmodel.StatusClosed, taskmodel.IssueTypeEpic, taskWFClosed("2026-07-02T12:00:00Z")),
	}}})
	fixture.recordStatsRun(repo, "op-epic", "codex", "gpt-5", workflowTime("2026-07-02T10:00:00Z"), workflowTime("2026-07-02T10:05:00Z"), taskstate.RecordRunUsageOptions{Usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}})
	writeMismatchedTaskState(t, fixture, "alpha", "op-epic-corrupt")
	grouped, groupedErr := fixture.mustExecute("task", "stats", "--group", "day", "--from", "2026-07-01", "--to", "2026-07-31")
	is.Empty(groupedErr, "epics must be excluded before local task state is loaded")
	is.Contains(grouped, "No completed tasks in the selected window.", "aggregate excludes epics, even with recorded execution history")
	stdout, stderr := fixture.mustExecute("task", "stats", "op-epic")
	is.Empty(stderr)
	is.Contains(stdout, "Executions")
	is.Contains(stdout, "implementation")
	is.Contains(stdout, "gpt-5")
	is.Contains(stdout, "5m0s")
	is.Contains(stdout, "150")
}

func TestIntegrationWorkflowTaskShowFailsWhenLocalTaskStateCannotBeLoaded(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-corrupt", "Corrupt state", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(1))}}})
	writeMismatchedTaskState(t, fixture, "alpha", "op-corrupt")
	stdout, stderr, err := fixture.execute("task", "show", "op-corrupt")
	require.Error(t, err)
	is.Empty(stdout)
	is.Empty(stderr)
	is.ErrorContains(err, "task show op-corrupt: load local task-state for repo alpha")
	is.ErrorContains(err, "workflow document identity does not match alpha/op-corrupt")
}

func TestIntegrationWorkflowTaskShowPropagatesTaskSourceReadFailure(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {getErrors: map[string]error{"op-bug": errors.New("source read unavailable")}}})
	stdout, stderr, err := fixture.execute("task", "show", "op-bug")
	is.Empty(stdout)
	is.Empty(stderr)
	require.Error(t, err)
	is.ErrorContains(err, "source read unavailable")
}

func TestIntegrationWorkflowTaskDirPrintsWorktreeDirectory(t *testing.T) {
	for _, main := range []bool{false, true} {
		t.Run(fmt.Sprintf("main_%t", main), func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			is := assert.New(t)

			repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha", "op"), taskWorkflowRepoSpec("beta", "Beta", "bt"))
			worktreeDir, branch := "/fixture/worktrees/op-1", "orpheus/op-1"
			if main {
				worktreeDir, branch = filepath.Clean(repos["alpha"]), "main"
			}
			reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{repos["alpha"]: {tasks: []taskmodel.Task{taskWFTask("op-1", "Worktree task", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFMetadata(map[string]string{taskmodel.MetadataBranch: branch, taskmodel.MetadataWorktree: worktreeDir}))}}, repos["beta"]: {err: errors.New("other repo should not be queried")}})
			stdout, stderr := fixture.mustExecute("task", "dir", "op-1")
			is.Empty(stderr)
			is.Equal(worktreeDir+"\n", stdout)
			is.NotContains(reads.directories(), repos["beta"])
		})
	}
}

func TestIntegrationWorkflowTaskDirReportsMissingAndInconsistentMetadata(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, taskID string
		metadata     map[string]string
		want         string
	}{{"missing worktree", "op-missing", map[string]string{}, "task has no Orpheus working directory metadata"}, {"missing branch", "op-incomplete", map[string]string{taskmodel.MetadataWorktree: "/fixture/op-incomplete"}, "orpheus.branch is missing"}, {"inconsistent target", "op-inconsistent", map[string]string{taskmodel.MetadataBranch: "main", taskmodel.MetadataWorktree: "/fixture/op-inconsistent"}, "task Orpheus target metadata is inconsistent"}} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			is := assert.New(t)

			repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
			withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask(tc.taskID, "Task dir metadata case", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFMetadata(tc.metadata))}}})
			stdout, stderr, err := fixture.execute("task", "dir", tc.taskID)
			require.Error(t, err)
			is.Empty(stdout)
			is.Empty(stderr)
			is.ErrorContains(err, "task dir "+tc.taskID)
			is.ErrorContains(err, tc.want)
		})
	}
}

func TestIntegrationWorkflowTaskShowReviewDisplaysCrossAttemptHistoryWithoutFindings(t *testing.T) {
	for _, status := range []taskmodel.Status{taskmodel.StatusInProgress, taskmodel.StatusClosed} {
		t.Run(string(status), func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			is := assert.New(t)
			repoPath := setupTaskShowReviewWorkflowRepo(t, fixture, "op-main", status)
			seedTaskShowReviewState(t, fixture.paths, repoPath)
			stdout, stderr := fixture.mustExecute("task", "show", "review", "op-main")
			is.Empty(stderr)
			for _, want := range []string{"Review state for op-main (repo Alpha Repo)", "Authoritative review history:", "Attempt 1: passed", "Attempt 2: blocked"} {
				is.Contains(stdout, want)
			}
			if status == taskmodel.StatusClosed {
				is.Contains(stdout, "Workflow next action: completed")
			} else {
				is.Contains(stdout, "Workflow next action: implementation_active")
			}
		})
	}
}

func TestIntegrationWorkflowTaskShowReviewScopesRepeatedOrdinalsAfterReset(t *testing.T) {
	f := newCommandWorkflow(t)
	const taskID = "op-snapshot"
	repoPath := setupTaskShowReviewWorkflowRepo(t, f, taskID, taskmodel.StatusClosed)
	withWorkflowSources(t, f, map[string]taskSourceResult{repoPath: {tasks: []taskmodel.Task{
		taskWFTask(taskID, "Ready for review show", taskmodel.StatusClosed, taskmodel.IssueTypeTask,
			taskWFDetails("Current description", "New design, not captured by either review", "Current acceptance")),
	}}})
	snapshot := testutil.ReviewableWork("alpha", taskID, repoPath, "main")
	current := testutil.ReviewableWork("alpha", taskID, repoPath, "main").Workflows[0]
	snapshot.Workflows = append(snapshot.Workflows, current)
	at := workflowTime("2026-01-02T03:04:05Z")
	for wi, label := range []string{"archived", "current"} {
		w := &snapshot.Workflows[wi]
		w.Context().Baseline.Commit = label + "-baseline"
		w.ReviewContracts = []workmodel.ReviewContract{{PipelineKey: "manual", Slots: []workmodel.ReviewSlot{{Kind: workmodel.ReviewManual, ConfigKey: "approval"}}}}
		step := &workmodel.ManualReviewStep{Slot: 0, Decision: &workmodel.ApprovedReview{At: at}, Findings: []workmodel.Finding{{
			Title: label + " cleanup", Classification: workmodel.FindingSeparateTask, Description: "Track cleanup separately.",
			Proposal:    &workmodel.FollowUpProposal{Title: "Cleanup", Description: "Clean up old code.", AcceptanceCriteria: "Cleanup is tested."},
			CreatedTask: &workmodel.CreatedFollowUp{TaskID: "op-" + label, ObservedAt: at},
		}}}
		w.Phases = append(w.Phases, &workmodel.ReviewPhase{StartedAt: at, Steps: []workmodel.ReviewStep{step}, Scope: workmodel.ReviewScope{
			Requirements: label + " requirements", Output: workmodel.OutputRef{Phase: 1},
			Selected:    &workmodel.CodeOutput{CodeIdentity: workmodel.CodeIdentity{Commit: label + "-tip", Tree: label + "-tree"}, RetainedRef: "refs/orpheus/" + label},
			Destination: &workmodel.Destination{Remote: "origin", Branch: "main", Commit: label + "-destination"},
		}})
		if wi != 0 {
			// Phase 2 exists in both workflows; the archived assessment must not link here.
			step.Findings = append(step.Findings, workmodel.Finding{Title: "Current note", Classification: workmodel.FindingAdvisory, Description: "Current workflow only."})
		}
		if wi == 0 {
			firstReview := w.Phases[2].(*workmodel.ReviewPhase)
			w.ReviewContracts[0].Slots = []workmodel.ReviewSlot{{Kind: workmodel.ReviewAgent, ConfigKey: "reviewer"}, {Kind: workmodel.ReviewManual, ConfigKey: "approval"}}
			step.Slot = 1
			step.Decision = &workmodel.RequestedChanges{At: at.Add(time.Second)}
			step.Findings = append(step.Findings, workmodel.Finding{Title: "Archived blocker", Classification: workmodel.FindingBlocking, Description: "Repair the archived revision."})
			firstReview.Steps = append(archivedReviewerRetry(at), step)
			w.Phases = append(w.Phases, &workmodel.ImplementationPhase{
				Input: &workmodel.OutputRef{Phase: 2}, TargetFindings: []workmodel.FindingRef{{Phase: 2, Step: 2, Finding: 1}},
				Execution: workmodel.AgentExecution{StartedAt: at.Add(time.Second), Process: &workmodel.ExitedProcess{Code: fixtureExitCode(1), At: at.Add(2 * time.Second)}},
			})
		}
	}
	snapshot.Workflows[0].Phases = append(snapshot.Workflows[0].Phases, archivedReviewInspection(at.Add(3*time.Second)))
	snapshot.Workflows[0].ReviewContracts = append(snapshot.Workflows[0].ReviewContracts, workmodel.ReviewContract{PipelineKey: "quality", Slots: []workmodel.ReviewSlot{
		{Kind: workmodel.ReviewCheck, ConfigKey: "unit"}, {Kind: workmodel.ReviewAgent, ConfigKey: "reviewer"},
		{Kind: workmodel.ReviewManual, ConfigKey: "approval"}, {Kind: workmodel.ReviewCheck, ConfigKey: "final-check"},
	}})
	seedPreThreadRecord(t, f, snapshot, func(state map[string]any) {
		// Format 2 recorded the limit on the review, before reviewer verdicts existed.
		first := state["workflows"].([]any)[0].(map[string]any)
		review := first["phases"].([]any)[2].(map[string]any)["value"].(map[string]any)
		review["repair_budget_stops"] = []any{map[string]any{"at": at, "used": 4, "maximum": 4}}
	})

	list, _ := f.mustExecute("task", "show", "review", taskID)
	assert.Contains(t, list, "Workflow 1 (--workflow 1):")
	assert.Contains(t, list, "Workflow 2 (--workflow 2):")
	assert.NotContains(t, list, "Archived blocker")
	assert.NotContains(t, list, "current cleanup")

	detail, _ := f.mustExecute("task", "show", "review", taskID, "1")
	assert.Contains(t, detail, "Committed scope (workflow 2)")
	assert.Contains(t, detail, "Full-task comparison: current-baseline -> current-tip")
	assert.Contains(t, detail, "Reviewed tree: current-tree")
	assert.Contains(t, detail, "Retained ref: refs/orpheus/current")
	assert.Contains(t, detail, "Captured requirements: current requirements")
	assert.Contains(t, detail, "Reviewed destination: origin/main at current-destination")
	assert.Contains(t, detail, "op-current (step 1, 2026-01-02T03:04:05Z)")
	assert.NotContains(t, detail, "current cleanup")
	assert.NotContains(t, detail, "op-archived")
	assert.NotContains(t, detail, "Run attempt 2: failed")
	assert.Contains(t, detail, "Workflow next action: completed")

	assertArchivedReviewInspection(t, f, taskID)

	facts, _ := f.mustExecute("task", "show", taskID, "--json")
	assert.Contains(t, facts, "New design, not captured by either review")
	assert.NotContains(t, detail, "New design, not captured by either review")

	historyText, _ := f.mustExecute("task", "show", taskID, "--history")
	assert.Contains(t, historyText, "Review attempt 1 step 3 (workflow 1) created follow-up task op-archived")
	assert.Contains(t, historyText, "Review attempt 1 step 1 (workflow 2) created follow-up task op-current")
	assert.Contains(t, historyText, "Review attempt 1 step 1 (workflow 1) created follow-up task op-old-proposal")

	shown, _ := f.mustExecute("task", "show", taskID, "--json", "--history")
	var history struct {
		History []struct {
			Kind, At      string
			Attempt       int
			WorkflowIndex *int   `json:"workflow_index"`
			FindingNumber *int   `json:"finding_number"`
			ReviewStep    int    `json:"review_step"`
			FollowUpTask  string `json:"follow_up_task_id"`
		}
	}
	require.NoError(t, json.Unmarshal([]byte(shown), &history))
	type receipt struct {
		Workflow, Step int
		At             string
	}
	followUps := map[string]receipt{}
	workflowsByStart := map[string][]int{}
	startAt := map[string]string{"run_started": "2026-01-01T00:00:01Z", "review_started": "2026-01-02T03:04:05Z"}
	for _, event := range history.History {
		if expectedAt, ok := startAt[event.Kind]; ok && event.Attempt == 1 {
			assert.Equal(t, expectedAt, event.At)
			require.NotNil(t, event.WorkflowIndex, "workflow index zero must be explicit")
			workflowsByStart[event.Kind] = append(workflowsByStart[event.Kind], *event.WorkflowIndex)
		}
		if event.Kind == "review_follow_up_created" {
			require.NotNil(t, event.WorkflowIndex)
			assert.Nil(t, event.FindingNumber)
			assert.Equal(t, 1, event.Attempt)
			followUps[event.FollowUpTask] = receipt{*event.WorkflowIndex, event.ReviewStep, event.At}
		}
	}
	assert.Equal(t, map[string][]int{"run_started": {0, 1}, "review_started": {0, 1}}, workflowsByStart)
	assert.Equal(t, map[string]receipt{
		"op-archived":     {0, 3, "2026-01-02T03:04:05Z"},
		"op-old-proposal": {0, 1, "2026-01-02T03:04:07Z"},
		"op-current":      {1, 1, "2026-01-02T03:04:05Z"},
	}, followUps)
}

func TestIntegrationWorkflowTaskShowRendersChronologicalHistoryForClosedEpic(t *testing.T) {
	for _, kind := range []taskmodel.IssueType{taskmodel.IssueTypeTask, taskmodel.IssueTypeEpic} {
		t.Run(string(kind), func(t *testing.T) {
			f := newCommandWorkflow(t)
			repo := registerWorkflowRepo(t, f, "alpha", "Alpha", "op")
			withWorkflowSources(t, f, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-epic", "Closed epic", taskmodel.StatusClosed, kind, taskWFPriority(1))}}})
			snapshot := testutil.ReviewableWork("alpha", "op-epic", repo, "orpheus/op-epic")
			w := &snapshot.Workflows[0]
			at := workflowTime("2026-01-02T03:04:05Z")
			w.Phases[0].(*workmodel.PreparationPhase).EstablishedAt = &at
			effort := w.Phases[1].(*workmodel.ImplementationPhase)
			effort.Execution.StartedAt = at.Add(2 * time.Minute)
			effort.Completion.CompletedAt = at.Add(3 * time.Minute)
			effort.Completion.CommitSubject = "Record task history"
			zero := 0
			effort.Execution.Process = &workmodel.ExitedProcess{At: at.Add(4 * time.Minute), Code: &zero}
			effort.Output = &workmodel.CodeOutput{CodeIdentity: workmodel.CodeIdentity{Commit: "abc123", Tree: "reviewed-tree"}, RetainedRef: "refs/orpheus/fixture-output"}
			w.ReviewContracts = []workmodel.ReviewContract{{PipelineKey: "manual", Slots: []workmodel.ReviewSlot{{Kind: workmodel.ReviewManual, ConfigKey: "approval"}}}}
			w.Phases = append(w.Phases, &workmodel.ReviewPhase{Contract: 0, Scope: workmodel.ReviewScope{Requirements: "Closed epic requirements", Output: workmodel.OutputRef{Phase: 1}, Destination: &workmodel.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}}, StartedAt: at.Add(4*time.Minute + time.Second), Steps: []workmodel.ReviewStep{&workmodel.ManualReviewStep{Slot: 0, Decision: &workmodel.ApprovedReview{At: at.Add(5 * time.Minute)}}}}, &workmodel.PublicationPhase{Target: &workmodel.DirectMergeTarget{}})
			testutil.SeedPublicationInputs(&snapshot)
			w.Phases[3].(*workmodel.PublicationPhase).Delivery = &workmodel.DirectDelivery{ObservedAt: at.Add(6 * time.Minute)}
			testutil.SeedDirectCheckpoints(w.Phases[3].(*workmodel.PublicationPhase), workmodel.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}, at.Add(5*time.Minute+time.Second), "abc123", "native-merge")
			intent := at.Add(7 * time.Minute)
			w.Phases = append(w.Phases, &workmodel.FinalizationPhase{ClosureIntentAt: &intent, Closure: &workmodel.TaskClosure{At: at.Add(7 * time.Minute), Reason: "destination_published"}})
			saveReaderHistory(t, f, snapshot)

			summary, stderr := f.mustExecute("task", "show", "op-epic")
			assert.Empty(t, stderr)
			assert.Contains(t, summary, "ID: op-epic")
			assert.Contains(t, summary, "Status: closed")
			assert.Contains(t, summary, "Work directory: "+repo)
			assert.Contains(t, summary, "Branch: orpheus/op-epic")
			assert.Contains(t, summary, "Task baseline: initial-commit")
			assert.NotContains(t, summary, "History:")
			assert.NotContains(t, summary, "Workflow next action:")

			stdout, stderr := f.mustExecute("task", "show", "op-epic", "--history")
			assert.Empty(t, stderr)
			require.True(t, strings.HasPrefix(stdout, summary+"History:\n"))
			previous := strings.Index(stdout, "History:")
			for _, want := range []string{"2026-01-02T03:04:05Z Work prepared", "2026-01-02T03:06:05Z Run started", "2026-01-02T03:07:05Z Completion recorded", "2026-01-02T03:08:05Z Run finished", "2026-01-02T03:10:05Z Pushed main", "2026-01-02T03:11:05Z Task closed"} {
				index := strings.Index(stdout, want)
				assert.Greater(t, index, previous, want)
				previous = index
			}
			assert.NotContains(t, stdout, "Worktree reused", "unsupported generic event journals cannot become a second history authority")
			defaultJSON, _ := f.mustExecute("task", "show", "op-epic", "--json")
			historyJSON, _ := f.mustExecute("task", "show", "op-epic", "--json", "--history")
			var detail, withHistory map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(defaultJSON), &detail))
			require.NoError(t, json.Unmarshal([]byte(historyJSON), &withHistory))
			assert.NotContains(t, detail, "history")
			var events []struct{ At, Kind string }
			require.NoError(t, json.Unmarshal(withHistory["history"], &events))
			assert.Equal(t, []struct{ At, Kind string }{
				{"2026-01-02T03:04:05Z", "work_prepared"},
				{"2026-01-02T03:06:05Z", "run_started"},
				{"2026-01-02T03:07:05Z", "completion_recorded"},
				{"2026-01-02T03:08:05Z", "run_finished"},
				{"2026-01-02T03:08:06Z", "review_started"},
				{"2026-01-02T03:09:05Z", "review_finished"},
				{"2026-01-02T03:10:05Z", "changes_pushed"},
				{"2026-01-02T03:11:05Z", "task_closed"},
			}, events)
			delete(withHistory, "history")
			assert.Equal(t, detail, withHistory, "the history flag adds only events")
			assert.NotContains(t, historyJSON, "Record task history")
			assert.NotContains(t, historyJSON, "Closed epic requirements")
			assert.NotContains(t, historyJSON, "Synthetic PR description")
		})
	}
}

func TestIntegrationWorkflowTaskShowProjectsReviewAttemptMilestonesIntoHistory(t *testing.T) {
	f := newCommandWorkflow(t)
	repo := registerWorkflowRepo(t, f, "alpha", "Alpha", "op")
	withWorkflowSources(t, f, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-review", "Review history", taskmodel.StatusOpen, taskmodel.IssueTypeTask)}}})
	snapshot := testutil.ReviewableWork("alpha", "op-review", repo, "orpheus/op-review")
	w := &snapshot.Workflows[0]
	at := workflowTime("2026-01-02T03:04:05Z")
	w.Phases[0].(*workmodel.PreparationPhase).EstablishedAt = &at
	first := w.Phases[1].(*workmodel.ImplementationPhase)
	first.Execution.StartedAt = at.Add(10 * time.Second)
	first.Completion.CompletedAt = at.Add(20 * time.Second)
	zero := 0
	first.Execution.Process = &workmodel.ExitedProcess{At: at.Add(30 * time.Second), Code: &zero}
	w.ReviewContracts = []workmodel.ReviewContract{{PipelineKey: "local", Slots: []workmodel.ReviewSlot{{Kind: workmodel.ReviewManual, ConfigKey: "manual"}}}, {PipelineKey: "check", Slots: []workmodel.ReviewSlot{{Kind: workmodel.ReviewCheck, ConfigKey: "check"}}}}
	scope := workmodel.ReviewScope{Requirements: "Review history requirements", Output: workmodel.OutputRef{Phase: 1}, Destination: &workmodel.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}}
	w.Phases = append(w.Phases, &workmodel.ReviewPhase{Contract: 0, Scope: scope, StartedAt: at.Add(time.Minute), Steps: []workmodel.ReviewStep{&workmodel.ManualReviewStep{Slot: 0, Decision: &workmodel.ApprovedReview{At: at.Add(2 * time.Minute)}}}})
	w.Phases = append(w.Phases, &workmodel.ImplementationPhase{Input: &workmodel.OutputRef{Phase: 1}, Execution: workmodel.AgentExecution{StartedAt: at.Add(3 * time.Minute), Process: &workmodel.ExitedProcess{At: at.Add(3*time.Minute + 30*time.Second), Code: &zero}}, Completion: &workmodel.Completion{CommitSubject: "fix: revised output", CommitBody: "Repair work", CompletedAt: at.Add(3*time.Minute + 20*time.Second)}, Output: &workmodel.CodeOutput{CodeIdentity: workmodel.CodeIdentity{Commit: "R2", Tree: "T2"}, RetainedRef: "refs/orpheus/fixture-repair"}})
	scope.Output = workmodel.OutputRef{Phase: 3}
	scope.DeltaFrom = &workmodel.OutputRef{Phase: 1}
	w.Phases = append(w.Phases,
		&workmodel.ReviewPhase{Contract: 0, Scope: scope, StartedAt: at.Add(4 * time.Minute), Steps: []workmodel.ReviewStep{&workmodel.ManualReviewStep{Slot: 0, Findings: []workmodel.Finding{{Classification: workmodel.FindingBlocking, Title: "Fixture blocker", Description: "Still requires work"}}, Decision: &workmodel.RequestedChanges{At: at.Add(5 * time.Minute)}}}},
		&workmodel.ReviewPhase{Contract: 1, Scope: scope, StartedAt: at.Add(6 * time.Minute), Steps: []workmodel.ReviewStep{&workmodel.CheckStep{Slot: 0, StartFailure: &workmodel.StartFailedProcess{At: at.Add(7 * time.Minute), Reason: "Fixture command did not start"}}}},
		&workmodel.ReviewPhase{Contract: 0, Scope: scope, StartedAt: at.Add(8 * time.Minute), Steps: []workmodel.ReviewStep{&workmodel.ManualReviewStep{Slot: 0, Decision: &workmodel.AbortedReview{At: at.Add(9 * time.Minute), Reason: "Operator stopped fixture review"}}}},
	)
	saveReaderHistory(t, f, snapshot)

	stdout, stderr := f.mustExecute("task", "show", "op-review", "--history")

	assert.Empty(t, stderr)
	previous := strings.Index(stdout, "History:")
	for _, want := range []string{"2026-01-02T03:04:05Z Work prepared", "2026-01-02T03:05:05Z Review attempt 1 started", "2026-01-02T03:06:05Z Review attempt 1 passed", "2026-01-02T03:07:05Z Run started", "2026-01-02T03:08:05Z Review attempt 2 started", "2026-01-02T03:09:05Z Review attempt 2 blocked", "2026-01-02T03:10:05Z Review attempt 3 started", "2026-01-02T03:11:05Z Review attempt 3 failed", "2026-01-02T03:12:05Z Review attempt 4 started", "2026-01-02T03:13:05Z Review attempt 4 aborted"} {
		index := strings.Index(stdout, want)
		assert.Greater(t, index, previous, want)
		previous = index
	}
	out, _ := f.mustExecute("task", "show", "op-review", "--history", "--json")
	var detail struct{ History []json.RawMessage }
	require.NoError(t, json.Unmarshal([]byte(out), &detail))
	var outcomes []string
	for _, raw := range detail.History {
		var event struct{ Kind, Outcome string }
		require.NoError(t, json.Unmarshal(raw, &event))
		if event.Kind == "review_finished" {
			outcomes = append(outcomes, event.Outcome)
		}
	}
	assert.Equal(t, []string{"passed", "blocked", "failed", "aborted"}, outcomes)
	assert.NotContains(t, out, "Fixture blocker")
	assert.NotContains(t, out, "Review history requirements")

	step := readReviewInspectionJSON(t, f, "op-review", "3", "--step", "1")
	assert.JSONEq(t, `{"kind":"start_failed","observed_at":"2026-01-02T03:11:05Z","reason":"Fixture command did not start"}`,
		reviewInspectionJSON(t, step["result"]))
}

func TestIntegrationWorkflowFormat3HistoricalPublicationIsInspectableReadOnlyAndRejectsRun(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	taskID := f.withOpenTask()
	closedAt := workflowTime("2026-07-07T10:30:00Z")
	f.backend.tasks[taskID] = taskWFTask(taskID, "Historical format 3 task", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed(closedAt.Format(time.RFC3339)))
	format3YAML := strings.ReplaceAll(`format_version: 3
state:
  version: 6
  repository_id: alpha
  task_id: op-hist3
  workflows:
    - reset_requested_at: null
      experiments: null
      publication:
        commit_subject: "feat: ship"
        commit_body: "body"
        pr_description: "desc"
      threads: null
      review_contracts:
        - pipeline_key: standard
          slots:
            - kind: manual
              config_key: manual
              repair_assessment: false
      phases:
        - kind: preparation
          value:
            reset_target: null
            context:
              directory: /fixture/worktree
              task_branch: orpheus/op-hist3
              checkpoint_ref: refs/orpheus/baselines/alpha/op-hist3/0
              baseline:
                commit: base111
                tree: basetree
            established_at: 2026-07-07T10:00:00Z
        - kind: implementation
          value:
            requirements: Implement task
            execution:
              profile: coder
              harness: codex
              model: gpt-5
              command: codex
              started_at: 2026-07-07T10:01:00Z
              launch:
                kind: fresh
                value:
                  fallback_reason: ""
              process:
                kind: exited
                value:
                  at: 2026-07-07T10:02:00Z
                  code: 0
              usage:
                input_tokens: 100
                output_tokens: 50
                total_tokens: 150
              usage_capture:
                status: captured
                reason: matched_codex_session
                candidate_count: 1
            output:
              kind: code
              value:
                code_identity:
                  commit: out111
                  tree: outtree
                retained_ref: refs/orpheus/revisions/alpha/op-hist3/0/1/output
            completion:
              commit_subject: "feat: ship"
              commit_body: "body"
              technical_explanation: "details"
              completed_at: 2026-07-07T10:02:00Z
        - kind: review
          value:
            contract: 0
            started_at: 2026-07-07T10:03:00Z
            scope:
              output:
                phase: 1
              requirements: Implement task
              destination:
                remote: origin
                branch: main
                commit: base111
            steps:
              - kind: manual_review
                value:
                  slot: 0
                  decision:
                    kind: approved
                    value:
                      at: 2026-07-07T10:04:00Z
        - kind: publication
          value:
            review:
              phase: 2
            target:
              kind: direct_merge_target
              value: {}
            destination:
              remote: origin
              branch: main
              commit: base111
            input:
              code:
                code_identity:
                  commit: out111
                  tree: outtree
                retained_ref: refs/orpheus/revisions/alpha/op-hist3/0/1/output
              provenance: reviewed_output
            comparison:
              relationship: reviewed
              changes: ""
            consent:
              granted_at: 2026-07-07T10:05:00Z
              evidence: interactive
              intent_digest: [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32]
            operation:
              started_at: 2026-07-07T10:05:00Z
              ref: refs/orpheus/public/alpha/op-hist3/0/3
              public:
                commit: pub111
                tree: outtree
            direct_sync:
              started_at: 2026-07-07T10:05:10Z
              source:
                commit: pub111
                tree: outtree
              destination:
                remote: origin
                branch: main
                commit: dest222
              result:
                commit: synced111
                tree: syncedtree
        - kind: publication
          value:
            review:
              phase: 2
            target:
              kind: direct_merge_target
              value: {}
            destination:
              remote: origin
              branch: main
              commit: dest222
            input:
              code:
                code_identity:
                  commit: synced111
                  tree: syncedtree
                retained_ref: refs/orpheus/revisions/alpha/op-hist3/0/1/output
              provenance: direct_sync_not_reviewed
            prepared_from:
              phase: 3
            sync_from:
              phase: 3
            integration:
              started_at: 2026-07-07T10:05:25Z
              result:
                commit: synced111
                tree: syncedtree
            delivery:
              kind: direct_delivery
              value:
                observed_at: 2026-07-07T10:05:30Z
        - kind: finalization
          value:
            closure_intent_at: 2026-07-07T10:05:35Z
            closure:
              at: 2026-07-07T10:30:00Z
              reason: destination_published
`, "op-hist3", taskID)
	var record map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(format3YAML), &record))
	relPath := filepath.Join("repos", "alpha", "tasks", taskID+".yaml")
	require.NoError(t, f.paths.WriteDataYAML(relPath, record))

	wfJSON := readWorkflowInspection(t, f.workflowFixture, taskID)
	assert.Equal(t, "finalization", wfJSON["phase"])
	pub := workflowJSONObject(t, wfJSON["publication"])
	assert.Equal(t, "direct-merge", pub["flow"])
	assert.Equal(t, "2026-07-07T10:05:30Z", pub["delivery_observed_at"])
	assert.Equal(t, "pub111", pub["public_commit"], "historical multi-phase inspection must resolve packaging public commit from earlier publication phase")
	assert.Equal(t, map[string]any{"commit": "synced111", "tree": "syncedtree"}, pub["delivered"])
	assert.Equal(t, map[string]any{"workflow": float64(1), "attempt": float64(1)}, pub["review"])
	assert.Equal(t, map[string]any{
		"code":         map[string]any{"commit": "synced111", "tree": "syncedtree"},
		"retained_ref": "refs/orpheus/revisions/alpha/" + taskID + "/0/1/output",
		"provenance":   "operator_selected",
	}, pub["input"])

	statsOut, statsErr := f.mustExecute("task", "stats", taskID)
	assert.Empty(t, statsErr)
	assert.Contains(t, statsOut, "total=150")

	listOut, listErr := f.mustExecute("task", "list", "--status", "closed")
	assert.Empty(t, listErr)
	assert.Contains(t, listOut, taskID)

	// Verify an in-progress format-3 task refuses active continuation without rewriting disk.
	f.backend.tasks[taskID] = taskWFTask(taskID, "Historical format 3 task", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)
	_, _, err := f.execute("task", "run", taskID)
	require.ErrorContains(t, err, "unsupported workflow serialization format 3")
	var preserved map[string]any
	require.NoError(t, f.paths.ReadDataYAML(relPath, &preserved))
	assert.Equal(t, record, preserved, "inspection and rejected continuation must not modify format-3 record")
}

func saveReaderHistory(t *testing.T, f *workflowFixture, snapshot workmodel.State) {
	t.Helper()
	adapter := workstate.NewStore(f.paths)
	previous, err := adapter.Load(snapshot.RepositoryID, snapshot.TaskID)
	require.NoError(t, err)
	snapshot.Version = previous.Version
	_, err = adapter.Save(snapshot, snapshot.Version)
	require.NoError(t, err)
}
