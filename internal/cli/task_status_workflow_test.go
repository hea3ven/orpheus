//go:build workflow

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/mattn/go-runewidth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowStatusGroupsLocalTaskSnapshots(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)
	paths, repoDir, reads := setupWorkflowStatusGroupsLocalTaskSnapshots(t, fixture)
	_ = paths

	stdout, stderr := fixture.mustExecute("status")

	is.Empty(stderr)
	for _, want := range []string{
		"TASK_ID", "STATUS", "Ready", "Alpha Repo", "ar-ready", "Ready task", "ar-dep", "Open dependency",
		"Needs attention", "ar-failed", "Failed attached agent", "run attempt 1 failed",
		"Working", "ar-running", "Running attached agent", "run attempt 1 is running",
		"Idle", "ar-idle", "Idle without run", "no attached run recorded",
		"ar-succeeded", "Succeeded attached agent", "agent exited without completion",
		"Reviewing", "ar-review", "Review task", "https://example.test/pr/3",
		"ar-missing", "Needs inspection", "missing dependency ar-bug",
		"Blocked", "ar-blocked", "blocked by ar-dep", "ar-held", "parent epic ar-blocked is blocked",
	} {
		is.Contains(stdout, want)
	}
	for _, hidden := range []string{"Done / closed", "ar-closed", "ar-waiting"} {
		is.NotContains(stdout, hidden)
	}
	assertStatusGroupOrder(t, stdout, []string{"Needs attention", "Reviewing", "Working", "Idle", "Ready", "Blocked"})

	fullStdout, fullStderr := fixture.mustExecute("status", "--full")
	is.Empty(fullStderr)
	assertFullStatusGroupOutput(t, fullStdout)

	jsonStdout, jsonStderr := fixture.mustExecute("status", "--json")
	is.Empty(jsonStderr)
	var jsonEntries []taskViewJSONTaskEntry
	must.NoError(json.Unmarshal([]byte(jsonStdout), &jsonEntries))
	jsonEntriesByID := make(map[string]taskViewJSONTaskEntry, len(jsonEntries))
	for _, entry := range jsonEntries {
		jsonEntriesByID[entry.ID] = entry
	}
	for _, taskID := range []string{"ar-ready", "ar-dep", "ar-idle", "ar-running", "ar-failed", "ar-succeeded", "ar-review", "ar-missing", "ar-blocked", "ar-held"} {
		_, ok := jsonEntriesByID[taskID]
		is.True(ok, "JSON output must contain visible task %s", taskID)
	}
	for _, hiddenID := range []string{"ar-closed", "ar-waiting"} {
		_, ok := jsonEntriesByID[hiddenID]
		is.False(ok, "JSON output must hide default status task %s", hiddenID)
	}
	is.Equal("blocked", jsonEntriesByID["ar-blocked"].Status)
	is.Equal("blocked_dependency", jsonEntriesByID["ar-blocked"].Detail.Kind)
	is.Equal("blocked", jsonEntriesByID["ar-held"].Status)
	is.Equal(taskViewJSONDetail{Kind: "parent_not_ready", ID: "ar-blocked"}, jsonEntriesByID["ar-held"].Detail)
	is.Equal("ready", jsonEntriesByID["ar-ready"].Status)
	is.Equal("task", jsonEntriesByID["ar-ready"].IssueType)
	is.Empty(jsonEntriesByID["ar-ready"].EpicProgress)

	fullJSONStdout, fullJSONStderr := fixture.mustExecute("status", "--full", "--json")
	is.Empty(fullJSONStderr)
	var fullJSONEntries []taskViewJSONTaskEntry
	must.NoError(json.Unmarshal([]byte(fullJSONStdout), &fullJSONEntries))
	fullJSONEntriesByID := make(map[string]taskViewJSONTaskEntry, len(fullJSONEntries))
	for _, entry := range fullJSONEntries {
		fullJSONEntriesByID[entry.ID] = entry
	}
	_, hasBlocked := fullJSONEntriesByID["ar-blocked"]
	_, hasClosed := fullJSONEntriesByID["ar-closed"]
	is.True(hasBlocked)
	is.True(hasClosed)
	is.Equal("blocked", fullJSONEntriesByID["ar-waiting"].Status)
	is.Equal("parent_not_ready", fullJSONEntriesByID["ar-waiting"].Detail.Kind)
	is.GreaterOrEqual(reads.count("list"), 4)
	is.Contains(reads.directories(), repoDir)
}

func setupWorkflowStatusGroupsLocalTaskSnapshots(t *testing.T, fixture *workflowFixture) (workfixture.Store, string, *taskSourceReads) {
	t.Helper()

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha Repo", "ar"))
	repoDir := repos["alpha"]
	stateStore := workfixture.NewStore(fixture.paths)
	_, err := stateStore.SeedImplementation("alpha", "ar-running", implementation.Reservation{Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "recorder"})
	require.NoError(t, err)
	failedRun, err := stateStore.SeedImplementation("alpha", "ar-failed", implementation.Reservation{Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "recorder"})
	require.NoError(t, err)
	_, err = seedFixtureExit(stateStore, "alpha", "ar-failed", failedRun.Attempt, 1)
	require.NoError(t, err)
	succeededRun, err := stateStore.SeedImplementation("alpha", "ar-succeeded", implementation.Reservation{Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "recorder"})
	require.NoError(t, err)
	_, err = seedFixtureExit(stateStore, "alpha", "ar-succeeded", succeededRun.Attempt, 0)
	require.NoError(t, err)
	seedPublishedPollingTask(t, fixture, "alpha", "ar-review", repoDir, "https://example.test/pr/3")

	reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: workflowStatusTasks(repoDir)}})
	return stateStore, repoDir, reads
}

func workflowStatusTasks(_ string) []taskmodel.Task {
	return []taskmodel.Task{
		taskWFTask("ar-ready", "Ready task", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(1)),
		taskWFTask("ar-dep", "Open dependency", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(1)),
		taskWFTask("ar-idle", "Idle without run", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFPriority(4)),
		taskWFTask("ar-running", "Running attached agent", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFPriority(2)),
		taskWFTask("ar-failed", "Failed attached agent", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFPriority(2)),
		taskWFTask("ar-succeeded", "Succeeded attached agent", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFPriority(3)),
		taskWFTask("ar-blocked", "Blocked epic", taskmodel.StatusBlocked, taskmodel.IssueTypeEpic, taskWFPriority(2), taskWFBlocks("ar-dep")),
		taskWFTask("ar-held", "Explicitly blocked child", taskmodel.StatusBlocked, taskmodel.IssueTypeTask, taskWFPriority(3), taskWFParent("ar-blocked")),
		taskWFTask("ar-waiting", "Waiting child", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFParent("ar-blocked")),
		taskWFTask("ar-review", "Review task", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFPriority(3), taskWFMetadata(map[string]string{taskmodel.MetadataPRURL: "https://example.test/pr/3"})),
		taskWFTask("ar-missing", "Needs inspection", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(4), taskWFBlocks("ar-bug")),
		taskWFTask("ar-closed", "Closed task", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFPriority(1)),
	}
}

func assertFullStatusGroupOutput(t *testing.T, fullStdout string) {
	t.Helper()
	is := assert.New(t)
	for _, want := range []string{"Blocked", "ar-blocked", "Blocked epic", "blocked by ar-dep", "─ ar-waiting", "Done / closed", "ar-closed", "Closed task"} {
		is.Contains(fullStdout, want)
	}
	is.Contains(fullStdout, "STATUS")
	assertStatusGroupOrder(t, fullStdout, []string{"Needs attention", "Reviewing", "Working", "Idle", "Ready", "Blocked", "Done / closed"})
	header := strings.SplitN(fullStdout, "\n", 2)[0]
	is.Less(strings.Index(header, "TITLE"), strings.Index(header, "DETAIL"))
}

func TestIntegrationWorkflowStatusLimitsStateLoadingToApplicableCandidates(t *testing.T) {
	t.Run("ignores corrupt terminal state and inventory failures with no candidates", func(t *testing.T) {
		fixture := newCommandWorkflow(t)
		is := assert.New(t)

		repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha Repo", "ar"))
		writeMismatchedTaskState(t, fixture, "alpha", "ar-closed")
		writeMismatchedTaskState(t, fixture, "alpha", "ar-cancelled")
		require.NoError(t, state.SetMemoryDataListError(fixture.paths, func(rel string) error {
			if rel == "repos/alpha/tasks" {
				return errors.New("read task-state directory")
			}
			return nil
		}))
		withWorkflowSources(t, fixture, map[string]taskSourceResult{repos["alpha"]: {tasks: []taskmodel.Task{
			taskWFTask("ar-closed", "Closed task", taskmodel.StatusClosed, taskmodel.IssueTypeTask),
			taskWFTask("ar-cancelled", "Cancelled task", taskmodel.StatusCancelled, taskmodel.IssueTypeTask),
		}}})

		stdout, stderr := fixture.mustExecute("status", "--full")

		is.Empty(stderr)
		is.Contains(stdout, "ar-closed")
		is.Contains(stdout, "ar-cancelled")
	})

	t.Run("loads relevant candidates while ignoring irrelevant corrupt state", func(t *testing.T) {
		fixture := newCommandWorkflow(t)
		is := assert.New(t)
		must := require.New(t)

		repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha Repo", "ar"))
		repoDir := repos["alpha"]
		stateStore := workfixture.NewStore(fixture.paths)
		failedRun, err := stateStore.SeedImplementation("alpha", "ar-open-history", implementation.Reservation{
			Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
			Agent:   "recorder",
		})
		must.NoError(err)
		_, err = seedFixtureExit(stateStore, "alpha", "ar-open-history", failedRun.Attempt, 1)
		must.NoError(err)

		completionRun, err := stateStore.SeedImplementation("alpha", "ar-completion", implementation.Reservation{
			Context: &workmodel.WorkContext{Directory: repoDir, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
			Agent:   "recorder", Branch: "main", Worktree: repoDir,
		})
		must.NoError(err)
		_, err = seedFixtureExit(stateStore, "alpha", "ar-completion", completionRun.Attempt, 0)
		must.NoError(err)

		seedPublishedPollingTask(t, fixture, "alpha", "ar-pr", repoDir, "https://example.test/pr/9")
		writeMismatchedTaskState(t, fixture, "alpha", "ar-closed")
		writeMismatchedTaskState(t, fixture, "alpha", "ar-cancelled")
		writeMismatchedTaskState(t, fixture, "alpha", "ar-blocked")

		withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: []taskmodel.Task{
			taskWFTask("ar-dep", "Open dependency", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
			taskWFTask("ar-no-state", "Ready without local state", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
			taskWFTask("ar-blocked", "Blocked by open dependency", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks("ar-dep")),
			taskWFTask("ar-open-history", "Open with failed run", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
			taskWFTask("ar-pr", "Open with PR metadata", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks("ar-dep"), taskWFMetadata(map[string]string{taskmodel.MetadataPRURL: "https://example.test/pr/9"})),
			taskWFTask("ar-completion", "Open with completion target", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks("ar-dep"), taskWFMetadata(map[string]string{taskmodel.MetadataBranch: "main", taskmodel.MetadataWorktree: repoDir})),
			taskWFTask("ar-closed", "Closed task", taskmodel.StatusClosed, taskmodel.IssueTypeTask),
			taskWFTask("ar-cancelled", "Cancelled task", taskmodel.StatusCancelled, taskmodel.IssueTypeTask),
		}}})

		jsonStdout, jsonStderr := fixture.mustExecute("status", "--full", "--json")

		is.Empty(jsonStderr)
		var entries []taskViewJSONTaskEntry
		must.NoError(json.Unmarshal([]byte(jsonStdout), &entries))
		byID := make(map[string]taskViewJSONTaskEntry, len(entries))
		for _, entry := range entries {
			byID[entry.ID] = entry
		}
		is.Equal("ready", byID["ar-dep"].Status)
		is.Equal("ready", byID["ar-no-state"].Status)
		is.Equal("blocked", byID["ar-blocked"].Status)
		is.Equal(taskViewJSONDetail{Kind: "blocked_dependency", ID: "ar-dep", IDs: []string{"ar-dep"}, Count: 1}, byID["ar-blocked"].Detail)
		is.Equal("needs_attention", byID["ar-open-history"].Status)
		is.Equal("lifecycle_run_conflict", byID["ar-open-history"].Detail.Kind)
		is.Equal("needs_attention", byID["ar-pr"].Status)
		is.Equal("lifecycle_run_conflict", byID["ar-pr"].Detail.Kind)
		is.Equal("needs_attention", byID["ar-completion"].Status)
		is.Equal("lifecycle_run_conflict", byID["ar-completion"].Detail.Kind)
		is.Equal("closed", byID["ar-closed"].Status)
		is.Equal("cancelled", byID["ar-cancelled"].Status)
	})
}

func TestIntegrationWorkflowStatusShowsSuccessfulHandoffAwaitingOutputCapture(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	repo := taskWorkflowRepoSpec("alpha", "Alpha Repo", "ar")
	repos := saveTaskWorkflowRepos(t, fixture, repo)
	repoDir := repos["alpha"]
	runStore := workfixture.NewStore(fixture.paths)
	attempt, err := runStore.SeedImplementation("alpha", "ar-main", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repoDir, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "recorder", Branch: "main", Worktree: repoDir})
	must.NoError(err)
	_, err = seedFixtureHandoff(runStore, "alpha", "ar-main", attempt.Attempt, taskstate.CompleteRunOptions{CommitSubject: "Ready", CommitBody: "Ready for local review.", PRDescription: "Detailed PR body.", TechnicalExplanation: "Technical explanation."})
	must.NoError(err)
	_, err = seedFixtureExit(runStore, "alpha", "ar-main", attempt.Attempt, 0)
	must.NoError(err)
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repoDir: {tasks: []taskmodel.Task{
		taskWFTask("ar-main", "Local main review", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFPriority(2), taskWFMetadata(map[string]string{taskmodel.MetadataBranch: "main", taskmodel.MetadataWorktree: repoDir})),
	}}})

	stdout, stderr := fixture.mustExecute("status")

	is.Empty(stderr)
	is.Contains(stdout, "Reviewing")
	is.Contains(stdout, "ar-main")
	is.Contains(stdout, "Local main review")
	is.Contains(stdout, "implementation output pending; run task run")
	is.NotContains(stdout, "agent exited without completion")
}

func TestIntegrationWorkflowStatusAndTaskListUseLocalRunHistoryOnOpenTaskAsNeedsAttention(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha Repo", "ar"))
	_, err := workfixture.NewStore(fixture.paths).SeedImplementation("alpha", "ar-running", implementation.Reservation{Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "recorder"})
	must.NoError(err)
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repos["alpha"]: {tasks: []taskmodel.Task{
		taskWFTask("ar-running", "Already running", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(2)),
		taskWFTask("ar-ready", "Ready task", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(1)),
	}}})

	stdout, stderr := fixture.mustExecute("status")

	is.Empty(stderr)
	is.Contains(stdout, "Needs attention")
	is.Contains(stdout, "ar-running")
	is.Contains(stdout, "task lifecycle conflicts with local run attempt 1 (is running)")
	is.Contains(stdout, "Ready")
	is.Contains(stdout, "ar-ready")
	listStdout, listStderr := fixture.mustExecute("task", "list")
	is.Empty(listStderr)
	is.Contains(listStdout, "ar-ready")
	is.Contains(listStdout, "ar-running")
	row := tableRowForTask(listStdout, "ar-running")
	require.NotEmpty(t, row)
	is.Contains(row, "Needs attention")
	is.Contains(row, "task lifecycle conflicts with local run attempt 1 (is running)")
}

func TestIntegrationWorkflowStatusAndTaskListRenderEquivalentRowsIdentically(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	setupWorkflowStatusGroupsLocalTaskSnapshots(t, fixture)

	statusOutput, statusStderr := fixture.mustExecute("status")
	listOutput, listStderr := fixture.mustExecute("task", "list")

	require.Empty(t, statusStderr)
	require.Empty(t, listStderr)
	for _, taskID := range []string{"ar-ready", "ar-review", "ar-running", "ar-blocked"} {
		statusRow, listRow := tableRowForTask(statusOutput, taskID), tableRowForTask(listOutput, taskID)
		require.NotEmpty(t, statusRow, "status row %s", taskID)
		require.NotEmpty(t, listRow, "task list row %s", taskID)
		assert.Equal(t, strings.Fields(statusRow), strings.Fields(listRow))
		for _, want := range map[string][]string{
			"ar-ready":   {"Ready", "Ready task"},
			"ar-review":  {"Reviewing", "https://example.test/pr/3"},
			"ar-running": {"Working", "run attempt 1 is running"},
			"ar-blocked": {"Blocked", "blocked by ar-dep"},
		}[taskID] {
			assert.Contains(t, statusRow, want)
			assert.Contains(t, listRow, want)
		}
	}
	assert.Contains(t, statusOutput, "ar-blocked")
	assert.Contains(t, listOutput, "ar-blocked")
	assert.NotContains(t, listOutput, "ar-closed")
}

func tableRowForTask(output string, taskID string) string {
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, taskID) {
			return line
		}
	}
	return ""
}

func TestIntegrationWorkflowStatusRendersEpicChildrenAsIntegratedTreeRows(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha Repo", "ar"))
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repos["alpha"]: {tasks: []taskmodel.Task{
		taskWFTask("ar-epic", "Active epic", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic, taskWFPriority(1)),
		taskWFTask("ar-ready", "Ready child", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(2), taskWFParent("ar-epic")),
		taskWFTask("ar-nested", "Nested epic", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic, taskWFPriority(2), taskWFParent("ar-epic")),
		taskWFTask("ar-nested-child", "Nested child", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(3), taskWFParent("ar-nested")),
		taskWFTask("ar-blocked", "Blocked child", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(2), taskWFParent("ar-epic"), taskWFBlocks("ar-ready")),
		taskWFTask("ar-native", "Native blocked child", taskmodel.StatusBlocked, taskmodel.IssueTypeTask, taskWFPriority(0), taskWFParent("ar-nested")),
		taskWFTask("ar-standalone", "Standalone ready task", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(3)),
		taskWFTask("ar-done", "Hidden done child", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFPriority(2), taskWFParent("ar-epic")),
		taskWFTask("ar-retired", "Cancelled child", taskmodel.StatusCancelled, taskmodel.IssueTypeTask, taskWFPriority(2), taskWFParent("ar-epic")),
	}}})

	stdout, stderr := fixture.mustExecute("status")

	is.Empty(stderr)
	is.Contains(stdout, "STATUS")
	is.Contains(stdout, "Working")
	is.Contains(tableRowForTask(stdout, "ar-epic"), "1/5 done, 1 cancelled")
	is.Contains(stdout, "└─ ar-ready")
	is.NotContains(stdout, "ar-blocked")
	is.Contains(stdout, "ar-native")
	is.NotContains(stdout, "─ ar-native")
	is.NotContains(stdout, "ar-done")
	is.NotContains(stdout, "ar-retired")
	is.Equal([]string{"ar-native", "Blocked", "0", "Native", "blocked", "child", "Alpha", "Repo"}, strings.Fields(tableRowForTask(stdout, "ar-native")))
	assertStatusGroupOrder(t, stdout, []string{"ar-epic", "├─ ar-nested", "│ └─ ar-nested-child", "└─ ar-ready", "ar-standalone", "ar-native"})

	fullStdout, fullStderr := fixture.mustExecute("status", "--full")
	is.Empty(fullStderr)
	is.Contains(tableRowForTask(fullStdout, "ar-blocked"), "blocked by ar-ready")
	is.Contains(fullStdout, "└─ ar-retired")
	assertStatusGroupOrder(t, fullStdout, []string{"ar-epic", "├─ ar-nested", "│ ├─ ar-nested-child", "│ └─ ar-native", "├─ ar-ready", "├─ ar-blocked", "├─ ar-done", "└─ ar-retired", "ar-standalone"})
	assertTaskListRendersActiveEpicTree(t, fixture)
	fixture.options.Dependencies.Terminal.OutputWidth = func(io.Writer) (int, bool) { return 80, true }
	compact, _ := fixture.mustExecute("status", "--full")
	row := tableRowForTask(compact, "ar-epic")
	is.Contains(row, "1/5 · 1 ⊘")
	is.NotContains(row, "no run")
	is.NotContains(row, "done")
	fixture.options.Dependencies.Terminal.OutputWidth = func(io.Writer) (int, bool) { return 48, true }
	narrow, _ := fixture.mustExecute("status", "--full")
	is.Contains(narrow, "Legend:")
	is.Contains(narrow, "⊘ cancelled")
	is.Contains(tableRowForTask(narrow, "ar-retired"), "⊘")
	is.Contains(narrow, "│ ├─ ar-nested-child")
	is.Contains(tableRowForTask(narrow, "ar-epic"), "Active")
	is.Contains(tableRowForTask(narrow, "ar-ready"), "Ready")
	is.NotContains(narrow, "REPO")
	is.NotContains(tableRowForTask(narrow, "ar-epic"), "no attached run")
	for _, line := range strings.Split(narrow, "\n") {
		is.LessOrEqual(runewidth.StringWidth(line), 48)
	}
	unbounded, _ := fixture.mustExecute("status", "--full", "--no-truncate")
	is.Equal(fullStdout, unbounded)
	is.Greater(runewidth.StringWidth(tableRowForTask(unbounded, "ar-epic")), 48)
	for _, tt := range []struct {
		args []string
		want []string
	}{
		{args: []string{"status", "--json"}, want: []string{"ar-epic", "ar-nested", "ar-nested-child", "ar-ready", "ar-standalone", "ar-native"}},
		{args: []string{"status", "--full", "--json"}, want: []string{"ar-epic", "ar-nested", "ar-nested-child", "ar-native", "ar-ready", "ar-blocked", "ar-done", "ar-retired", "ar-standalone"}},
		{args: []string{"task", "list", "--sort", "status", "--json"}, want: []string{"ar-epic", "ar-nested", "ar-nested-child", "ar-native", "ar-ready", "ar-blocked", "ar-standalone"}},
	} {
		jsonOut, jsonErr := fixture.mustExecute(tt.args...)
		is.Empty(jsonErr)
		var entries []taskViewJSONTaskEntry
		require.NoError(t, json.Unmarshal([]byte(jsonOut), &entries))
		var ids []string
		for _, entry := range entries {
			ids = append(ids, entry.ID)
			if entry.ID == "ar-retired" {
				is.Equal("cancelled", entry.Status)
				require.NotNil(t, entry.Relationships.Parent)
				is.Equal("ar-epic", *entry.Relationships.Parent)
			}
			if entry.ID == "ar-native" {
				is.Equal("blocked", entry.Status)
				is.Equal(taskViewJSONDetail{Kind: "none"}, entry.Detail)
			}
		}
		is.Equal(tt.want, ids, "%v", tt.args)
		require.NotEmpty(t, entries)
		is.Equal("idle", entries[0].Status)
		is.Equal(taskViewJSONDetail{Kind: "no_run"}, entries[0].Detail)
		is.Equal(&taskViewJSONEpicProgress{Completed: 1, Cancelled: 1, Total: 5}, entries[0].EpicProgress)
	}
}

func assertTaskListRendersActiveEpicTree(t *testing.T, fixture *workflowFixture) {
	t.Helper()
	listStdout, listStderr := fixture.mustExecute("task", "list")
	require.Empty(t, listStderr)
	assert.Contains(t, listStdout, "1/5 done, 1 cancelled")
	assert.Contains(t, listStdout, "├─ ar-blocked")
	assert.Contains(t, listStdout, "├─ ar-nested")
	assert.Contains(t, listStdout, "└─ ar-ready")
	assert.NotContains(t, listStdout, "ar-done")
	assert.NotContains(t, listStdout, "ar-retired")
}

func TestIntegrationWorkflowStatusReportsRepoFailuresOnlyOnStderr(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("broken", "Broken Repo", "br"), taskWorkflowRepoSpec("ok", "OK Repo", "ok"))
	withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["broken"]: {err: errors.New("bd exploded")},
		repos["ok"]: {tasks: []taskmodel.Task{
			taskWFTask("ok-1", "Ready despite another repo failure", taskmodel.StatusOpen, taskmodel.IssueTypeTask),
			taskWFTask("ok-2", "Needs a dependency", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFBlocks("ok-absent")),
		}},
	})

	stdout, stderr, err := fixture.execute("status")

	require.ErrorContains(t, err, "status completed with 1 repo failure")
	assert.Equal(t, []string{"ok-2", "ok-1"}, flatTaskTableIDs(stdout))
	assert.Contains(t, tableRowForTask(stdout, "ok-1"), "Ready")
	assert.Contains(t, tableRowForTask(stdout, "ok-2"), "Needs attention")
	assert.Contains(t, tableRowForTask(stdout, "ok-2"), "missing dependency ok-absent")
	assert.NotContains(t, stdout, "Broken Repo")
	assert.NotContains(t, stdout, "bd exploded")
	for _, want := range []string{"status: repo broken", "source=task_backend", "operation=snapshot", "Broken Repo", "prefix br", "bd exploded"} {
		assert.Contains(t, stderr, want)
	}

	jsonStdout, jsonStderr, jsonErr := fixture.execute("status", "--json")
	require.ErrorContains(t, jsonErr, "status completed with 1 repo failure")
	assert.Contains(t, jsonStderr, "status: repo broken")
	assert.Contains(t, jsonStderr, "bd exploded")
	var entries []taskViewJSONTaskEntry
	require.NoError(t, json.Unmarshal([]byte(jsonStdout), &entries))
	require.Len(t, entries, 2)
	assert.Equal(t, "ok-2", entries[0].ID)
	assert.Equal(t, "needs_attention", entries[0].Status)
	assert.Equal(t, "missing_dependency", entries[0].Detail.Kind)
	assert.Equal(t, "ok-absent", entries[0].Detail.ID)
	assert.Equal(t, "ok-1", entries[1].ID)
	assert.Equal(t, "ready", entries[1].Status)

	// Relevant task-state load and inventory failures stay visible on stderr without hiding unaffected results.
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
				taskWFTask("ok-corrupt", "Corrupt in-progress task", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
			}},
		})

		out, errOut, runErr := f.execute("status", "--json")

		require.ErrorContains(t, runErr, "status completed with 1 repo failure")
		for _, want := range []string{"status: repo ok", "source=task_state", "operation=load", "workflow document identity does not match ok/ok-corrupt"} {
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

		out, errOut, runErr := f.execute("status", "--json")

		require.ErrorContains(t, runErr, "status completed with 1 repo failure")
		for _, want := range []string{"status: repo broken", "source=task_state", "operation=list", "read task-state directory"} {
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

func TestIntegrationWorkflowTaskViewsApplySharedSortModesAcrossRepositories(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("beta", "Beta", "b"), taskWorkflowRepoSpec("alpha", "Alpha", "a"))
	seedPublishedPollingTask(t, fixture, "beta", "b-review", repos["beta"], "https://example.test/pr/1")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{
		repos["beta"]: {tasks: []taskmodel.Task{
			taskWFTask("b-review", "Review", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFPriority(4), taskWFCreated("2026-01-04T00:00:00Z"), taskWFUpdated("2026-01-01T00:00:00Z"), taskWFMetadata(map[string]string{taskmodel.MetadataPRURL: "https://example.test/pr/1"})),
			taskWFTask("b-ready", "Ready", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(1), taskWFCreated("2026-01-03T00:00:00Z"), taskWFUpdated("2026-01-05T00:00:00Z")),
			taskWFTask("b-undated", "No timestamps", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(4)),
			taskWFTask("b-waiting", "Waiting for prerequisite", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(4), taskWFBlocks("b-ready")),
		}},
		repos["alpha"]: {tasks: []taskmodel.Task{
			taskWFTask("a-tie-z", "Tied timestamp Z", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(1), taskWFCreated("2026-01-03T00:00:00Z"), taskWFUpdated("2026-01-05T00:00:00Z")),
			taskWFTask("a-tie", "Tied timestamp", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(1), taskWFCreated("2026-01-03T00:00:00Z"), taskWFUpdated("2026-01-05T00:00:00Z")),
			taskWFTask("a-ready-p2", "Lowest priority", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(2), taskWFCreated("2026-01-01T00:00:00Z"), taskWFUpdated("2026-01-03T00:00:00Z")),
			taskWFTask("a-blocked", "Newest blocked task", taskmodel.StatusBlocked, taskmodel.IssueTypeTask, taskWFPriority(0), taskWFCreated("2026-01-06T00:00:00Z"), taskWFUpdated("2026-01-04T00:00:00Z")),
			taskWFTask("a-ready-p0-old", "Older highest priority", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(0), taskWFCreated("2025-12-31T00:00:00Z"), taskWFUpdated("2025-12-31T00:00:00Z")),
			taskWFTask("a-ready-p0", "Highest priority", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFPriority(0), taskWFCreated("2026-01-02T00:00:00Z"), taskWFUpdated("2026-01-02T00:00:00Z")),
		}},
	})

	statusOrder := []string{"b-review", "a-ready-p0", "a-ready-p0-old", "a-tie", "a-tie-z", "b-ready", "a-ready-p2", "b-undated", "a-blocked"}
	createdOrder := []string{"a-blocked", "b-review", "a-tie", "a-tie-z", "b-ready", "a-ready-p0", "a-ready-p2", "a-ready-p0-old", "b-undated"}
	updatedOrder := []string{"a-tie", "a-tie-z", "b-ready", "a-blocked", "a-ready-p2", "a-ready-p0", "b-review", "a-ready-p0-old", "b-undated"}
	wantStatuses := map[string]string{
		"a-blocked": "blocked", "b-waiting": "blocked", "b-review": "reviewing", "b-ready": "ready",
		"a-tie": "ready", "a-tie-z": "ready", "b-undated": "ready",
		"a-ready-p0": "ready", "a-ready-p0-old": "ready", "a-ready-p2": "ready",
	}
	for _, test := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "status default", args: []string{"status"}, want: statusOrder},
		{name: "status created", args: []string{"status", "--sort", "created"}, want: createdOrder},
		{name: "status updated", args: []string{"status", "--sort", "updated"}, want: updatedOrder},
		{name: "task list default", args: []string{"task", "list"}, want: append(createdOrder, "b-waiting")},
		{name: "task list status", args: []string{"task", "list", "--sort", "status"}, want: append(statusOrder, "b-waiting")},
		{name: "status normalized", args: []string{"status", "--sort", " UPDATED "}, want: updatedOrder},
		{name: "task list normalized", args: []string{"task", "list", "--sort", " UPDATED "}, want: append(updatedOrder, "b-waiting")},
		{name: "task list updated", args: []string{"task", "list", "--sort", "updated"}, want: append(updatedOrder, "b-waiting")},
	} {
		stdout, stderr := fixture.mustExecute(test.args...)
		if stderr != "" {
			t.Errorf("%s stderr = %q, want empty", test.name, stderr)
			continue
		}
		assert.Equal(t, test.want, flatTaskTableIDs(stdout), "%s text row order", test.name)
		jsonArgs := append(append([]string{}, test.args...), "--json")
		jsonStdout, jsonStderr := fixture.mustExecute(jsonArgs...)
		if jsonStderr != "" {
			t.Errorf("%s JSON stderr = %q, want empty", test.name, jsonStderr)
			continue
		}
		var jsonEntries []taskViewJSONTaskEntry
		if err := json.Unmarshal([]byte(jsonStdout), &jsonEntries); err != nil {
			t.Errorf("%s JSON output does not parse: %v\n%s", test.name, err, jsonStdout)
			continue
		}
		jsonIDs := make([]string, 0, len(jsonEntries))
		for _, entry := range jsonEntries {
			jsonIDs = append(jsonIDs, entry.ID)
			assert.Equal(t, wantStatuses[entry.ID], entry.Status, "%s status for %s", test.name, entry.ID)
		}
		assert.Equal(t, test.want, jsonIDs, "%s JSON entry order", test.name)
	}
	for _, command := range [][]string{{"status"}, {"task", "list"}} {
		stdout, _, err := fixture.execute(append(command, "--sort", "priority")...)
		require.EqualError(t, err, `invalid --sort "priority"; expected status, created, or updated`)
		assert.Empty(t, stdout)
	}
}

func TestIntegrationWorkflowStatusSnapshotConcurrencyBoundingAndCancellation(t *testing.T) {
	t.Run("overlaps distinct workspaces and preserves repository failure order", func(t *testing.T) {
		fixture := newCommandWorkflow(t)
		saveTaskWorkflowRepos(t, fixture,
			taskWorkflowRepoSpec("alpha", "Alpha", "a"),
			taskWorkflowRepoSpec("beta", "Beta", "b"),
			taskWorkflowRepoSpec("gamma", "Gamma", "g"),
		)
		started := make(chan string, 3)
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		createErr := errors.New("create alpha backend")
		listErr := errors.New("list beta backend")
		fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			return &concurrentSnapshotBackend{id: source.Repository.ID, started: started, release: release}, nil
		}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		type outcome struct {
			stdout, stderr string
			err            error
		}
		done := make(chan outcome, 1)
		go func() {
			out, errOut, err := fixture.executeContext(ctx, "status", "--json")
			done <- outcome{out, errOut, err}
		}()

		var entered []string
		for len(entered) < 2 {
			select {
			case id := <-started:
				entered = append(entered, id)
			case <-ctx.Done():
				t.Fatal("distinct workspaces did not overlap before deadline")
			}
		}
		require.NotEqual(t, entered[0], entered[1], "distinct workspaces must overlap concurrently")
		unblock()
		var got outcome
		select {
		case got = <-done:
		case <-ctx.Done():
			t.Fatal("concurrent status snapshot did not finish before deadline")
		}
		require.NoError(t, got.err)
		var rows []taskViewJSONTaskEntry
		require.NoError(t, json.Unmarshal([]byte(got.stdout), &rows))
		require.Len(t, rows, 3)
		assert.Equal(t, []string{"a-1", "b-1", "g-1"}, []string{rows[0].ID, rows[1].ID, rows[2].ID})

		// Delay alpha's factory failure until after beta's List failure completes
		// so registration order is verified even when completion order is reversed.
		failCtx, failCancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer failCancel()
		betaFailed := make(chan struct{})
		var betaFailedOnce sync.Once
		fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			switch source.Repository.ID {
			case "alpha":
				select {
				case <-betaFailed:
				case <-failCtx.Done():
					return nil, failCtx.Err()
				}
				return nil, createErr
			case "beta":
				return &signalingFailureSnapshotBackend{
					err: listErr,
					onFail: func() {
						betaFailedOnce.Do(func() { close(betaFailed) })
					},
				}, nil
			default:
				return workflowReadBackend{result: taskSourceResult{tasks: []taskmodel.Task{taskWFTask("g-1", "Gamma", taskmodel.StatusOpen, taskmodel.IssueTypeTask)}}, reads: &taskSourceReads{}}, nil
			}
		}
		stdout, stderr, err := fixture.executeContext(failCtx, "status", "--json")
		require.ErrorContains(t, err, "status completed with 2 repo failure(s)")
		alphaIndex := strings.Index(stderr, "status: repo alpha")
		betaIndex := strings.Index(stderr, "status: repo beta")
		require.NotEqual(t, -1, alphaIndex)
		require.NotEqual(t, -1, betaIndex)
		assert.Less(t, alphaIndex, betaIndex, "failure diagnostics must preserve repository order")
		assert.Contains(t, stderr, "operation=create_backend")
		assert.Contains(t, stderr, "create alpha backend")
		assert.Contains(t, stderr, "operation=snapshot")
		assert.Contains(t, stderr, "list beta backend")
		require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
		require.Len(t, rows, 1)
		assert.Equal(t, "g-1", rows[0].ID)
	})

	t.Run("bounds concurrent workspace reads", func(t *testing.T) {
		fixture := newCommandWorkflow(t)
		specs := make([]taskWorkflowRepo, 32)
		for i := range specs {
			specs[i] = taskWorkflowRepoSpec(fmt.Sprintf("repo-%02d", i), fmt.Sprintf("Repo %02d", i), fmt.Sprintf("r%02d", i))
		}
		saveTaskWorkflowRepos(t, fixture, specs...)
		started := make(chan struct{}, len(specs))
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			return &boundedSnapshotBackend{prefix: source.Repository.TaskIDPrefix, started: started, release: release}, nil
		}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, _, err := fixture.executeContext(ctx, "status")
			done <- err
		}()

		entered := 0
		for entered < 2 {
			select {
			case <-started:
				entered++
			case <-ctx.Done():
				t.Fatal("distinct workspace reads did not overlap before deadline")
			}
		}
		idle := time.NewTimer(50 * time.Millisecond)
		defer idle.Stop()
	saturate:
		for {
			select {
			case <-started:
				entered++
				idle.Reset(50 * time.Millisecond)
			case <-idle.C:
				break saturate
			case <-ctx.Done():
				t.Fatal("snapshot did not reach a bounded pool before deadline")
			}
		}
		assert.GreaterOrEqual(t, entered, 2)
		assert.Less(t, entered, len(specs), "worker pool must bound concurrent workspace reads")
		unblock()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-ctx.Done():
			t.Fatal("snapshot workers did not finish")
		}
	})

	t.Run("cancellation waits for workers and reports per-repo failures", func(t *testing.T) {
		fixture := newCommandWorkflow(t)
		specs := make([]taskWorkflowRepo, 6)
		for i := range specs {
			specs[i] = taskWorkflowRepoSpec(fmt.Sprintf("repo-%d", i), fmt.Sprintf("Repo %d", i), fmt.Sprintf("r%d", i))
		}
		saveTaskWorkflowRepos(t, fixture, specs...)
		started := make(chan struct{}, 4)
		var active, calls atomic.Int32
		fixture.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
			return &cancelingSnapshotBackend{started: started, active: &active, calls: &calls}, nil
		}

		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		waitCtx, waitCancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer waitCancel()
		type outcome struct {
			stderr string
			err    error
		}
		done := make(chan outcome, 1)
		go func() {
			_, stderr, err := fixture.executeContext(ctx, "status")
			done <- outcome{stderr, err}
		}()
		for range cap(started) {
			select {
			case <-started:
			case <-waitCtx.Done():
				t.Fatal("snapshot workers did not start before deadline")
			}
		}
		cancel()
		var got outcome
		select {
		case got = <-done:
		case <-waitCtx.Done():
			t.Fatal("canceled status snapshot did not finish before deadline")
		}

		assert.Zero(t, active.Load(), "active workers must drain before status returns")
		assert.Equal(t, int32(len(specs)), calls.Load(), "cancellation preserves per-repository partial failure reporting")
		require.ErrorContains(t, got.err, "status completed with 6 repo failure(s)")
		lines := strings.Split(got.stderr, "\n")
		for _, spec := range specs {
			var matched string
			for _, line := range lines {
				if strings.Contains(line, "status: repo "+spec.id) {
					matched = line
					break
				}
			}
			require.NotEmpty(t, matched, "missing diagnostic for %s in:\n%s", spec.id, got.stderr)
			assert.Contains(t, matched, "operation=snapshot")
			assert.Contains(t, matched, context.Canceled.Error())
		}
	})
}

type concurrentSnapshotBackend struct {
	id      string
	started chan<- string
	release <-chan struct{}
}

func (b *concurrentSnapshotBackend) Get(context.Context, string) (taskmodel.Task, error) {
	return taskmodel.Task{}, taskmodel.ErrNotFound
}

func (b *concurrentSnapshotBackend) List(ctx context.Context) ([]taskmodel.Task, error) {
	select {
	case b.started <- b.id:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []taskmodel.Task{taskWFTask(b.id[:1]+"-1", b.id, taskmodel.StatusOpen, taskmodel.IssueTypeTask)}, nil
}

type signalingFailureSnapshotBackend struct {
	err    error
	onFail func()
}

func (b *signalingFailureSnapshotBackend) Get(context.Context, string) (taskmodel.Task, error) {
	return taskmodel.Task{}, taskmodel.ErrNotFound
}

func (b *signalingFailureSnapshotBackend) List(context.Context) ([]taskmodel.Task, error) {
	if b.onFail != nil {
		b.onFail()
	}
	return nil, b.err
}

type boundedSnapshotBackend struct {
	prefix  string
	started chan<- struct{}
	release <-chan struct{}
}

func (b *boundedSnapshotBackend) Get(context.Context, string) (taskmodel.Task, error) {
	return taskmodel.Task{}, taskmodel.ErrNotFound
}

func (b *boundedSnapshotBackend) List(ctx context.Context) ([]taskmodel.Task, error) {
	b.started <- struct{}{}
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []taskmodel.Task{taskWFTask(b.prefix+"-1", b.prefix, taskmodel.StatusOpen, taskmodel.IssueTypeTask)}, nil
}

type cancelingSnapshotBackend struct {
	started chan<- struct{}
	active  *atomic.Int32
	calls   *atomic.Int32
}

func (b *cancelingSnapshotBackend) Get(context.Context, string) (taskmodel.Task, error) {
	return taskmodel.Task{}, taskmodel.ErrNotFound
}

func (b *cancelingSnapshotBackend) List(ctx context.Context) ([]taskmodel.Task, error) {
	b.calls.Add(1)
	b.active.Add(1)
	defer b.active.Add(-1)
	select {
	case b.started <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// flatTaskTableIDs reads IDs from a table without epic tree markers.
func flatTaskTableIDs(output string) []string {
	_, rows, _ := strings.Cut(output, "\n")
	var ids []string
	for _, row := range strings.Split(rows, "\n") {
		if fields := strings.Fields(row); len(fields) > 0 {
			ids = append(ids, fields[0])
		}
	}
	return ids
}

func assertStatusGroupOrder(t *testing.T, output string, groups []string) {
	t.Helper()
	previous := -1
	for _, group := range groups {
		index := strings.Index(output, group)
		if index < 0 {
			t.Fatalf("output missing section %q:\n%s", group, output)
		}
		if index <= previous {
			t.Fatalf("section %q appeared out of order in output:\n%s", group, output)
		}
		previous = index
	}
}
