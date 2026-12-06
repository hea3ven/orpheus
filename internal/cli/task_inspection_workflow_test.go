//go:build integration

package cli_test

import (
	"encoding/json"
	"errors"
	"fmt"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskListListsAllActiveItemsWithStatusProjectionPresentation(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("local-alpha", "Local Alpha", "la"), taskWorkflowRepoSpec("managed-beta", "Managed Beta", "mb"))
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

func TestIntegrationWorkflowTaskStatsRendersImplementationExecutionUsage(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-1", "Stats", taskmodel.StatusInProgress, taskmodel.IssueTypeTask, taskWFPriority(1))}}})
	start := workflowTime("2026-07-07T10:00:00Z")
	snapshot := readerDeliveredHistory(t, "alpha", "op-1", repo, "orpheus/op-1", start)
	w := &snapshot.Workflows[0]
	implementation := &w.Phases[1].(*workmodel.ImplementationPhase).Execution
	implementation.Args = []string{"exec", "--model", "gpt-5"}
	implementation.Session = &workmodel.Session{ID: "session-123", LogPath: "/fixture/codex.jsonl"}
	implementation.Usage = &workmodel.Usage{InputTokens: 123, CachedInputTokens: 45, OutputTokens: 67, ReasoningOutputTokens: 8, TotalTokens: 190}
	implementation.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_codex_session", CandidateCount: 1}
	reviewer := &w.Phases[2].(*workmodel.ReviewPhase).Steps[0].(*workmodel.AgentReviewStep).Execution
	reviewer.Args = []string{"exec", "--model", "gpt-5", "review"}
	reviewer.Session = &workmodel.Session{ID: "review-session-123", LogPath: "/fixture/codex-review.jsonl"}
	reviewer.Usage = &workmodel.Usage{InputTokens: 20, CachedInputTokens: 5, OutputTokens: 30, ReasoningOutputTokens: 7, TotalTokens: 50}
	reviewer.UsageCapture = workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_codex_session", CandidateCount: 1}
	w.Phases[4].(*workmodel.ExternalReviewPhase).BranchSyncs = []workmodel.BranchSync{{StartedAt: start.Add(20 * time.Minute), Checkpoint: workmodel.BranchSyncCheckpoint{LocalHead: "fixture-output", RemoteHead: "fixture-output", MergeSource: "destination-head"}, ConflictResolution: &workmodel.ConflictResolution{Files: []string{"conflict.txt"}, Execution: workmodel.AgentExecution{Profile: "sync-profile", Harness: "codex", Model: "gpt-5", Command: "codex", Args: []string{"exec", "--profile", "sync-profile"}, SessionName: "sync-conflict-op-1", StartedAt: start.Add(20 * time.Minute), Process: &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: start.Add(32 * time.Minute)}, Session: &workmodel.Session{ID: "sync-session-123", LogPath: "/fixture/codex-sync.jsonl"}, Usage: &workmodel.Usage{InputTokens: 120, CachedInputTokens: 10, OutputTokens: 45, ReasoningOutputTokens: 5, TotalTokens: 165}, UsageCapture: workmodel.UsageCapture{Status: workmodel.UsageCaptured, Reason: "matched_codex_session", CandidateCount: 1}}}, LocalCommit: &workmodel.BranchSyncCommit{Head: "merge123", ObservedAt: start.Add(33 * time.Minute)}, Push: &workmodel.BranchSyncPush{ObservedAt: start.Add(34 * time.Minute)}}}
	saveReaderHistory(t, fixture, snapshot)

	stdout, stderr := fixture.mustExecute("task", "stats", "op-1")

	is.Empty(stderr)
	for _, want := range []string{"Executions", "Estimated cost uses harness-reported estimates", "implementation", "codex-profile", "codex", "gpt-5", `"codex" "exec" "--model" "gpt-5"`, "2026-07-07T10:00:00Z", "2026-07-07T10:02:00Z", "2m0s", "succeeded", "session-123", "total=190 input=123 cached_input=45 output=67 reasoning_output=8", "estimated API-equivalent cost=$0.000773", "review-agent", "ai-review", "review-session-123", "total=50 input=20 cached_input=5 output=30 reasoning_output=7", "combined"} {
		is.Contains(stdout, want)
	}
	for _, want := range []string{"sync-conflict-resolution", "sync-profile", `"codex" "exec" "--profile" "sync-profile"`, "2026-07-07T10:32:00Z", "12m0s", "sync-session-123", "total=165 input=120 cached_input=10 output=45 reasoning_output=5"} {
		is.Contains(stdout, want)
	}
	is.Regexp(`(?m)^sync-conflict-resolution\s+1\s+12m0s\s+165\s+120\s+10\s+45\s+5\s+\$0\.000589\s+0\s+0$`, stdout)
}

func TestIntegrationWorkflowTaskStatsKeepsTokenUsageWhenCostPricingIsUnknown(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-1", "Stats", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)}}})
	stateStore := workfixture.NewStoreWithClock(fixture.paths, clockSequence(workflowTime("2026-07-07T10:00:00Z"), workflowTime("2026-07-07T10:01:00Z"), workflowTime("2026-07-07T10:02:00Z")))
	run, err := stateStore.SeedImplementation("alpha", "op-1", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repo, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "codex-profile", Profile: "codex-profile", Harness: "codex", Model: "vendor-model", Command: "codex", Args: []string{"exec", "--model", "vendor-model"}, Branch: "main", Worktree: repo})
	must.NoError(err)
	_, err = seedFixtureUsage(stateStore, "alpha", "op-1", run.Attempt, taskstate.RecordRunUsageOptions{Usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}, UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured, Reason: "matched_codex_session"}})
	must.NoError(err)
	_, err = stateStore.ObserveProcess(run.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: workflowTime("2026-07-07T10:02:00Z")}, 0)
	must.NoError(err)
	stdout, stderr := fixture.mustExecute("task", "stats", "op-1")
	is.Empty(stderr)
	for _, want := range []string{"total=150 input=100 cached_input=0 output=50 reasoning_output=0", "unknown: no public pricing metadata for model vendor-model", "implementation", "1", "2m0s", "150", "$0.000000"} {
		is.Contains(stdout, want)
	}
}

func TestIntegrationWorkflowTaskStatsUsesPiReportedEstimatedCost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		usage       *taskstate.AgentUsage
		status      taskstate.UsageCaptureStatus
		reason      string
		wantUsage   string
		wantSummary string
	}{
		{
			name: "with tokens", usage: &taskstate.AgentUsage{InputTokens: 100, CachedInputTokens: 20, OutputTokens: 30, ReasoningOutputTokens: 5, TotalTokens: 130},
			status: taskstate.UsageCaptureCaptured, reason: "matched_pi_session",
			wantUsage:   "total=130 input=100 cached_input=20 output=30 reasoning_output=5",
			wantSummary: `(?m)^implementation\s+1\s+2m0s\s+130\s+100\s+20\s+30\s+5\s+\$0\.001240\s+0\s+0$`,
		},
		{
			name: "cost only", status: taskstate.UsageCaptureUnknown, reason: "matching_pi_session_has_no_assistant_usage",
			wantUsage:   "unknown: matching_pi_session_has_no_assistant_usage",
			wantSummary: `(?m)^implementation\s+1\s+2m0s\s+0\s+0\s+0\s+0\s+0\s+\$0\.001240\s+1\s+0$`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			is := assert.New(t)
			must := require.New(t)

			repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
			withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-1", "Stats", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)}}})
			stateStore := workfixture.NewStoreWithClock(fixture.paths, clockSequence(workflowTime("2026-07-07T10:00:00Z"), workflowTime("2026-07-07T10:01:00Z"), workflowTime("2026-07-07T10:02:00Z")))
			run, err := stateStore.SeedImplementation("alpha", "op-1", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repo, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "pi-profile", Profile: "pi-profile", Harness: "pi", Model: "openai-codex/gpt-5.5", Command: "pi", Args: []string{"--model", "openai-codex/gpt-5.5"}, Branch: "main", Worktree: repo})
			must.NoError(err)
			_, err = seedFixtureUsage(stateStore, "alpha", "op-1", run.Attempt, taskstate.RecordRunUsageOptions{Session: &taskstate.AgentSession{ID: "pi-session", LogPath: "/fixture/pi.jsonl"}, Usage: tc.usage, UsageCost: &taskstate.AgentUsageCost{Kind: agent.UsageCostKindPiReportedEstimated, Currency: "USD", AmountMicroUSD: 1240, Source: "Pi usage.cost.total", Notes: "Pi-reported estimate only; not exact billed cost or invoice reconciliation."}, UsageCapture: taskstate.AgentUsageCapture{Status: tc.status, Reason: tc.reason}})
			must.NoError(err)
			_, err = stateStore.ObserveProcess(run.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: workflowTime("2026-07-07T10:02:00Z")}, 0)
			must.NoError(err)
			stdout, stderr := fixture.mustExecute("task", "stats", "op-1")
			is.Empty(stderr)
			for _, want := range []string{"Estimated cost uses harness-reported estimates", "pi-profile", "pi", "openai-codex/gpt-5.5", "pi-session", "Pi-reported estimated cost=$0.001240", "kind=pi_reported_estimated", "source=Pi usage.cost.total"} {
				is.Contains(stdout, want)
			}
			is.Contains(stdout, tc.wantUsage)
			is.Regexp(tc.wantSummary, stdout)
		})
	}
}

func TestIntegrationWorkflowTaskStatsCountsMissingPiUsageCostAsUnknown(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)
	must := require.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-1", "Stats", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)}}})
	stateStore := workfixture.NewStoreWithClock(fixture.paths, clockSequence(workflowTime("2026-07-07T10:00:00Z"), workflowTime("2026-07-07T10:01:00Z"), workflowTime("2026-07-07T10:02:00Z")))
	run, err := stateStore.SeedImplementation("alpha", "op-1", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repo, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "pi-profile", Profile: "pi-profile", Harness: "pi", Model: "openai-codex/gpt-5.5", Command: "pi", Args: []string{"--model", "openai-codex/gpt-5.5"}, Branch: "main", Worktree: repo})
	must.NoError(err)
	_, err = seedFixtureUsage(stateStore, "alpha", "op-1", run.Attempt, taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "matching_pi_session_has_no_assistant_usage", CandidateCount: 1}})
	must.NoError(err)
	_, err = stateStore.ObserveProcess(run.Address, &workmodel.ExitedProcess{Code: fixtureExitCode(0), At: workflowTime("2026-07-07T10:02:00Z")}, 0)
	must.NoError(err)
	stdout, stderr := fixture.mustExecute("task", "stats", "op-1")
	is.Empty(stderr)
	is.Regexp(`(?m)^implementation\s+1\s+2m0s\s+0\s+0\s+0\s+0\s+0\s+\$0\.000000\s+1\s+1$`, stdout)
	is.NotContains(stdout, "Pi-reported estimated cost=")
	for _, want := range []string{"pi-profile", "pi", "openai-codex/gpt-5.5", "unknown: matching_pi_session_has_no_assistant_usage (candidates=1)", "$0.000000"} {
		is.Contains(stdout, want)
	}
}

func TestIntegrationWorkflowTaskStatsAggregateGroupsResolvedTasksByDay(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-1", "First", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFCreated("2026-07-01T00:00:00Z"), taskWFClosed("2026-07-02T12:00:00Z")), taskWFTask("op-2", "Second", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFCreated("2026-07-02T08:00:00Z"), taskWFClosed("2026-07-02T18:00:00Z")), taskWFTask("op-3", "Unknown usage", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-03T11:00:00Z")), taskWFTask("op-open", "Still open", taskmodel.StatusOpen, taskmodel.IssueTypeTask, taskWFCreated("2026-07-03T12:00:00Z"))}}})
	now := time.Time{}
	stateStore := workfixture.NewStoreWithClock(fixture.paths, func() time.Time { return now })
	recordWorkflowTaskStatsAggregateRun(t, stateStore, &now, repo, taskStatsWorkflowRunFixture{taskID: "op-1", model: "gpt-5", startedAt: workflowTime("2026-07-02T10:00:00Z"), finishedAt: workflowTime("2026-07-02T10:30:00Z"), usage: &taskstate.AgentUsage{InputTokens: 1230, CachedInputTokens: 450, OutputTokens: 670, ReasoningOutputTokens: 80, TotalTokens: 1900}})
	recordWorkflowTaskStatsAggregateRun(t, stateStore, &now, repo, taskStatsWorkflowRunFixture{taskID: "op-2", model: "vendor-model", startedAt: workflowTime("2026-07-02T16:00:00Z"), finishedAt: workflowTime("2026-07-02T16:20:00Z"), usage: &taskstate.AgentUsage{InputTokens: 1000, OutputTokens: 150, TotalTokens: 1150}})
	recordWorkflowTaskStatsAggregateRun(t, stateStore, &now, repo, taskStatsWorkflowRunFixture{taskID: "op-3", model: "gpt-5", startedAt: workflowTime("2026-07-03T10:00:00Z"), finishedAt: workflowTime("2026-07-03T10:15:00Z")})
	stdout, stderr := fixture.mustExecute("task", "stats", "--group", "day")
	is.Empty(stderr)
	is.Contains(stdout, "Task stats throughput view grouped by day")
	is.Contains(stdout, "Tasks without resolved timestamp: 1")
	is.Regexp(`(?m)^2026-07-02\s+2\s+2h0m0s\s+2h0m0s\s+2/2$`, stdout)
	is.Regexp(`(?m)^2026-07-03\s+1\s+1h0m0s\s+1h0m0s\s+1/1$`, stdout)
	stdout, stderr = fixture.mustExecute("task", "stats", "--group", "day", "--view", "consumption", "--from", "2026-07-02", "--to", "2026-07-02", "--repo", "alpha")
	is.Empty(stderr)
	is.Contains(stdout, "Task stats consumption view grouped by day")
	is.Contains(stdout, "Filters: from=2026-07-02 to=2026-07-02 repo=alpha")
	is.Regexp(`(?m)^2026-07-02\s+2\s+2\s+3K\s+1\.5K\s+2/2\s+\$0\.007731\s+\$0\.007731\s+1/2$`, stdout)
}

func TestIntegrationWorkflowTaskStatsAggregateGroupsResolvedTasksByMonth(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-1", "July", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-02T12:00:00Z")), taskWFTask("op-2", "August", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-08-03T00:00:00Z"))}}})
	stdout, stderr := fixture.mustExecute("task", "stats", "--group", "month")
	is.Empty(stderr)
	is.Contains(stdout, "Task stats throughput view grouped by month")
	is.Contains(stdout, "Tasks without resolved timestamp: 0")
	is.Regexp(`(?m)^2026-07\s+1\s+-\s+-\s+0/1$`, stdout)
	is.Regexp(`(?m)^2026-08\s+1\s+-\s+-\s+0/1$`, stdout)
}

func TestIntegrationWorkflowTaskStatsAggregateRepoFilterSkipsUnselectedRepoFailures(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha", "op"), taskWorkflowRepoSpec("beta", "Beta", "bt"))
	reads := withWorkflowSources(t, fixture, map[string]taskSourceResult{repos["alpha"]: {tasks: []taskmodel.Task{taskWFTask("op-1", "Selected", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-02T12:00:00Z"))}}, repos["beta"]: {err: errors.New("bd exploded")}})
	stdout, stderr := fixture.mustExecute("task", "stats", "--group", "day", "--repo", "alpha")
	is.Empty(stderr)
	is.Contains(stdout, "Task stats throughput view grouped by day")
	is.Contains(stdout, "Filters: repo=alpha")
	is.Regexp(`(?m)^2026-07-02\s+1\s+-\s+-\s+0/1$`, stdout)
	is.NotContains(reads.directories(), repos["beta"])
}

func TestIntegrationWorkflowTaskStatsAggregateReceivesOnlyTaskSourceItems(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-task", "Task", taskmodel.StatusClosed, taskmodel.IssueTypeTask, taskWFClosed("2026-07-02T12:00:00Z")), taskWFTask("op-epic-closed", "Closed epic", taskmodel.StatusClosed, taskmodel.IssueTypeEpic, taskWFClosed("2026-07-02T12:00:00Z")), taskWFTask("op-epic-open", "Open epic", taskmodel.StatusOpen, taskmodel.IssueTypeEpic)}}})
	writeMismatchedTaskState(t, fixture, "alpha", "op-epic-closed")
	stdout, stderr := fixture.mustExecute("task", "stats", "--group", "day")
	is.Empty(stderr)
	is.Contains(stdout, "Task stats throughput view grouped by day")
	is.Regexp(`(?m)^2026-07-02\s+1\s+-\s+-\s+0/1$`, stdout)
}

func TestIntegrationWorkflowTaskStatsDirectEpicStatsRemainAvailable(t *testing.T) {
	fixture := newCommandWorkflow(t)
	t.Parallel()
	is := assert.New(t)

	repo := registerWorkflowRepo(t, fixture, "alpha", "Alpha", "op")
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repo: {tasks: []taskmodel.Task{taskWFTask("op-epic", "Closed epic", taskmodel.StatusClosed, taskmodel.IssueTypeEpic, taskWFClosed("2026-07-02T12:00:00Z"))}}})
	now := time.Time{}
	stateStore := workfixture.NewStoreWithClock(fixture.paths, func() time.Time { return now })
	recordWorkflowTaskStatsAggregateRun(t, stateStore, &now, repo, taskStatsWorkflowRunFixture{taskID: "op-epic", model: "gpt-5", startedAt: workflowTime("2026-07-02T10:00:00Z"), finishedAt: workflowTime("2026-07-02T10:05:00Z"), usage: &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}})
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

func TestIntegrationWorkflowTaskShowReviewDisplaysCrossAttemptFindingHistory(t *testing.T) {
	for _, status := range []taskmodel.Status{taskmodel.StatusInProgress, taskmodel.StatusClosed} {
		t.Run(string(status), func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			is := assert.New(t)
			repoPath := setupTaskShowReviewWorkflowRepo(t, fixture, "op-main", status)
			seedTaskShowReviewState(t, fixture.paths, repoPath)
			stdout, stderr := fixture.mustExecute("task", "show", "review", "op-main")
			is.Empty(stderr)
			for _, want := range []string{"Review state for op-main (repo Alpha Repo)", "Authoritative review history:", "Attempt 1: passed (1 authoritative finding(s))", "1/1 · separate_task · open · Older cleanup", "Attempt 2: blocked (4 authoritative finding(s))", "2/1 · blocking · open · Tests fail", "2/2 · blocking · open · Race condition", "2/3 · blocking · waived · Known limitation", "2/4 · separate_task · open · Extract helper", "orpheus task show review <task-id> <review-attempt> <finding-number> --workflow <workflow>"} {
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
	saveReaderHistory(t, f, snapshot)

	list, _ := f.mustExecute("task", "show", "review", taskID)
	assert.Contains(t, list, "Workflow 1 (--workflow 1):")
	assert.Contains(t, list, "Workflow 2 (--workflow 2):")
	assert.Contains(t, list, "1/2 · blocking · open · Archived blocker")
	assert.Contains(t, list, "1/1 · separate_task · open · current cleanup")

	detail, _ := f.mustExecute("task", "show", "review", taskID, "1")
	assert.Contains(t, detail, "Committed scope (workflow 2)")
	assert.Contains(t, detail, "Full-task comparison: current-baseline -> current-tip")
	assert.Contains(t, detail, "Reviewed tree: current-tree")
	assert.Contains(t, detail, "Retained ref: refs/orpheus/current")
	assert.Contains(t, detail, "Captured requirements: current requirements")
	assert.Contains(t, detail, "Reviewed destination: origin/main at current-destination")
	assert.Contains(t, detail, "op-current (finding 1)")
	assert.NotContains(t, detail, "op-archived")
	assert.NotContains(t, detail, "Run attempt 2: failed")
	assert.Contains(t, detail, "Workflow next action: completed")

	assertArchivedReviewInspection(t, f, taskID)

	facts, _ := f.mustExecute("task", "show", taskID, "--json")
	assert.Contains(t, facts, "New design, not captured by either review")
	assert.NotContains(t, detail, "New design, not captured by either review")

	historyText, _ := f.mustExecute("task", "show", taskID, "--history")
	assert.Contains(t, historyText, "Review attempt 1 finding 1 (workflow 1) created follow-up task op-archived")
	assert.Contains(t, historyText, "Review attempt 1 finding 1 (workflow 2) created follow-up task op-current")
	assert.Contains(t, historyText, "Review attempt 1 audit-only report in step 1 (workflow 1) created follow-up task op-old-proposal")

	shown, _ := f.mustExecute("task", "show", taskID, "--json", "--history")
	var history struct {
		History []struct {
			Kind, At      string
			Attempt       int
			WorkflowIndex *int   `json:"workflow_index"`
			FindingNumber int    `json:"finding_number"`
			ReviewStep    int    `json:"review_step"`
			FollowUpTask  string `json:"follow_up_task_id"`
		}
	}
	require.NoError(t, json.Unmarshal([]byte(shown), &history))
	followUps := map[string][2]int{}
	workflowsByStart := map[string][]int{}
	startAt := map[string]string{"run_started": "2026-01-01T00:00:01Z", "review_started": "2026-01-02T03:04:05Z"}
	for _, event := range history.History {
		if expectedAt, ok := startAt[event.Kind]; ok && event.Attempt == 1 {
			assert.Equal(t, expectedAt, event.At)
			require.NotNil(t, event.WorkflowIndex, "workflow index zero must be explicit")
			workflowsByStart[event.Kind] = append(workflowsByStart[event.Kind], *event.WorkflowIndex)
		}
		if event.Kind == "review_follow_up_created" && event.WorkflowIndex != nil && *event.WorkflowIndex == 0 && event.Attempt == 1 {
			followUps[event.FollowUpTask] = [2]int{event.FindingNumber, event.ReviewStep}
		}
	}
	assert.Equal(t, map[string][]int{"run_started": {0, 1}, "review_started": {0, 1}}, workflowsByStart)
	assert.Equal(t, map[string][2]int{"op-archived": {1, 0}, "op-old-proposal": {0, 1}}, followUps)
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
			w.Phases = append(w.Phases, &workmodel.ReviewPhase{Contract: 0, Scope: workmodel.ReviewScope{Requirements: "Closed epic requirements", Output: workmodel.OutputRef{Phase: 1}, Destination: &workmodel.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}}, StartedAt: at.Add(4*time.Minute + time.Second), Steps: []workmodel.ReviewStep{&workmodel.ManualReviewStep{Slot: 0, Decision: &workmodel.ApprovedReview{At: at.Add(5 * time.Minute)}}}}, &workmodel.PublicationPhase{Review: workmodel.ReviewRef{Phase: 2}, Target: &workmodel.DirectMergeTarget{}})
			testutil.SeedPublicationInputs(&snapshot)
			require.NoError(t, snapshot.AuthorizePublication(0, workmodel.PublicationRef{Phase: 3}, at.Add(5*time.Minute+time.Second), "Explicit historical fixture grant"))
			w.Phases[3].(*workmodel.PublicationPhase).Delivery = &workmodel.DirectDelivery{ObservedAt: at.Add(6 * time.Minute)}
			testutil.SeedDirectCheckpoints(w.Phases[3].(*workmodel.PublicationPhase), "abc123", "native-merge")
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

func saveReaderHistory(t *testing.T, f *workflowFixture, snapshot workmodel.State) {
	t.Helper()
	adapter := workstate.NewStore(f.paths)
	previous, err := adapter.Load(snapshot.RepositoryID, snapshot.TaskID)
	require.NoError(t, err)
	snapshot.Version = previous.Version
	_, err = adapter.Save(snapshot, snapshot.Version)
	require.NoError(t, err)
}
