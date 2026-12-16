package status_test

import (
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/status"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/workflow"
)

func TestProjectGroupsItemsByLocalM4Policy(t *testing.T) {
	snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
		Repository: task.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a"},
		Tasks: []task.Task{
			{ID: "a-ready", Title: "ready", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
			{ID: "a-native-blocked", Title: "native blocked", Status: task.StatusBlocked, IssueType: task.IssueTypeTask},
			{ID: "a-cancelled", Status: task.StatusCancelled, IssueType: task.IssueTypeTask},
			{ID: "a-after-cancellation", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{DependencyIDs: []string{"a-cancelled"}}},
			{ID: "a-after-closed", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{DependencyIDs: []string{"a-done"}}},
			{ID: "a-missing-dependency", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{DependencyIDs: []string{"a-missing"}}},
			{ID: "a-dep", Title: "dependency", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
			{
				ID:        "a-blocked",
				Title:     "blocked",
				Status:    task.StatusBlocked,
				IssueType: task.IssueTypeTask,
				Relations: task.RelationSummary{DependencyIDs: []string{"a-dep"}},
			},
			{ID: "a-epic-ready", Title: "epic ready", Status: task.StatusOpen, IssueType: task.IssueTypeEpic},
			{
				ID:        "a-epic-blocked",
				Title:     "epic blocked",
				Status:    task.StatusOpen,
				IssueType: task.IssueTypeEpic,
				Relations: task.RelationSummary{DependencyIDs: []string{"a-dep"}},
			},
			{
				ID:        "a-review",
				Title:     "review",
				Status:    task.StatusInProgress,
				IssueType: task.IssueTypeTask,
				Metadata:  task.Metadata{task.MetadataPRURL: "https://example.test/pr/1"},
			},
			{
				ID:        "a-unexpected-pr",
				Title:     "unexpected pr metadata",
				Status:    task.StatusOpen,
				IssueType: task.IssueTypeTask,
				Metadata:  task.Metadata{task.MetadataPRURL: "https://example.test/pr/unowned"},
			},
			{ID: "a-idle", Title: "idle", Status: task.StatusInProgress, IssueType: task.IssueTypeTask},
			{ID: "a-epic-idle", Title: "epic idle", Status: task.StatusInProgress, IssueType: task.IssueTypeEpic},
			{ID: "a-done", Title: "done", Status: task.StatusClosed, IssueType: task.IssueTypeTask},
			{ID: "a-epic-done", Title: "epic done", Status: task.StatusClosed, IssueType: task.IssueTypeEpic},
			{ID: "a-unknown", Title: "unknown", Status: task.StatusUnknown, IssueType: task.IssueTypeTask},
		},
	}}}

	got := status.ProjectWithLocalTaskStates(state.Paths{}, snapshot, status.LocalTaskStateIndex{
		status.RunStateKey("alpha", "a-review"): {
			Workflow: &workflow.View{Next: workflow.TaskRunRoute{Action: workflow.TaskRunActionOpenPR, PRURL: "https://example.test/pr/1"}},
		},
	})

	assertProjectionGroupOrder(t, got, []status.GroupID{
		status.GroupNeedsAttention,
		status.GroupInReview,
		status.GroupWorking,
		status.GroupIdle,
		status.GroupReadyToRun,
		status.GroupBlocked,
		status.GroupDoneClosed,
		status.GroupCancelled,
	})
	assertGroupTaskIDs(t, got, status.GroupReadyToRun, []string{"a-ready", "a-after-closed", "a-dep", "a-epic-ready"})
	assertGroupTaskIDs(t, got, status.GroupWorking, nil)
	assertGroupTaskIDs(t, got, status.GroupIdle, []string{"a-idle", "a-epic-idle"})
	assertGroupTaskIDs(t, got, status.GroupBlocked, []string{"a-native-blocked", "a-after-cancellation", "a-blocked", "a-epic-blocked"})
	assertGroupTaskIDs(t, got, status.GroupInReview, []string{"a-review"})
	assertGroupTaskIDs(t, got, status.GroupDoneClosed, []string{"a-done", "a-epic-done"})
	assertGroupTaskIDs(t, got, status.GroupCancelled, []string{"a-cancelled"})
	assertGroupTaskIDs(t, got, status.GroupNeedsAttention, []string{"a-missing-dependency", "a-unexpected-pr", "a-unknown"})

	assertLocalM4PolicyProjectionDetails(t, got)
	if entry := projectionEntryByTaskID(t, got, "a-missing-dependency"); entry.Detail != "missing dependency a-missing" {
		t.Fatalf("missing dependency detail = %q", entry.Detail)
	}
	if entry := projectionEntryByTaskID(t, got, "a-unexpected-pr"); entry.SemanticDetail.Kind != status.DetailUnexpectedPRURL || entry.SemanticDetail.URL != "https://example.test/pr/unowned" {
		t.Fatalf("unexpected PR detail = %#v / %q, want unexpected_pr_url", entry.SemanticDetail, entry.Detail)
	}
}

func assertLocalM4PolicyProjectionDetails(t *testing.T, got status.Projection) {
	t.Helper()

	reviewEntry := groupEntries(t, got, status.GroupInReview)[0]
	if reviewEntry.Detail != "https://example.test/pr/1" {
		t.Fatalf("review detail = %q, want PR URL", reviewEntry.Detail)
	}
	nativeBlockedEntry := projectionEntryByTaskID(t, got, "a-native-blocked")
	if nativeBlockedEntry.Detail != "" || nativeBlockedEntry.SemanticDetail.Kind != status.DetailNone {
		t.Fatalf("native blocked detail = %#v / %q, want no explanation", nativeBlockedEntry.SemanticDetail, nativeBlockedEntry.Detail)
	}
	blockedEntry := projectionEntryByTaskID(t, got, "a-blocked")
	if blockedEntry.Detail != "blocked by a-dep" {
		t.Fatalf("blocked detail = %q, want dependency detail", blockedEntry.Detail)
	}
	idleEntry := groupEntries(t, got, status.GroupIdle)[0]
	if idleEntry.Detail != "no attached run recorded" {
		t.Fatalf("idle detail = %q, want no-run detail", idleEntry.Detail)
	}
}

func TestProjectNativeBlockedPreservesNeedsAttentionDiagnostics(t *testing.T) {
	for _, tt := range []struct {
		name           string
		relations      task.RelationSummary
		policy         string
		branchTemplate string
		failures       []task.RelationshipContextFailure
		localState     status.LocalTaskState
		wantKind       status.DetailKind
		wantText       string
	}{
		{name: "missing dependency", relations: task.RelationSummary{DependencyIDs: []string{"a-missing"}}, wantKind: status.DetailMissingDependency},
		{name: "missing dependency details", relations: task.RelationSummary{BlockedByCount: 1}, wantKind: status.DetailDependencyDetailsMissing},
		{name: "missing parent", relations: task.RelationSummary{ParentID: "a-missing"}, wantKind: status.DetailParentMissing},
		{name: "non-epic parent", relations: task.RelationSummary{ParentID: "a-dependency"}, wantKind: status.DetailParentNotEpic},
		{name: "publication policy", policy: "[{{external_ref}}] {{summary}}", wantKind: status.DetailMissingExternalRef},
		{name: "branch template policy", branchTemplate: "feature/{{external_ref}}/{{task_id}}", wantKind: status.DetailMissingExternalRef},
		{
			name: "unavailable relationship", relations: task.RelationSummary{DependencyIDs: []string{"a-dependency"}},
			failures: []task.RelationshipContextFailure{{TaskID: "a-blocked", ReferenceID: "a-dependency"}},
			wantKind: status.DetailRelationshipContextUnavailable,
		},
		{
			name: "unresolved sync conflict",
			localState: status.LocalTaskState{ActiveSyncConflict: &taskstate.SyncConflictOperation{
				Phase: taskstate.SyncConflictPhaseUnresolved, Reason: "recovery required",
			}},
			wantKind: status.DetailSyncConflictRecovery,
			wantText: "unresolved sync conflict recovery: recovery required",
		},
		{
			name:      "retained idle work with a missing dependency",
			relations: task.RelationSummary{DependencyIDs: []string{"a-missing"}},
			localState: status.LocalTaskState{
				Workflow:  &workflow.View{Next: workflow.TaskRunRoute{Action: workflow.TaskRunActionStartImplementation}},
				LatestRun: &taskstate.RunAttempt{Status: taskstate.RunStatusSucceeded, Attempt: 1},
			},
			wantKind: status.DetailMissingDependency,
		},
		{
			name: "retained checkout recovery",
			localState: status.LocalTaskState{Workflow: &workflow.View{Next: workflow.TaskRunRoute{
				Action: workflow.TaskRunActionRecoverReviewCheckout, Advice: "Review checkout changed",
			}}},
			wantKind: status.DetailReviewCheckoutRecovery,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
				Repository: task.Repository{ID: "alpha", TitleTemplate: tt.policy, BranchTemplate: tt.branchTemplate},
				Tasks: []task.Task{
					{ID: "a-blocked", Status: task.StatusBlocked, IssueType: task.IssueTypeTask, Relations: tt.relations},
					{ID: "a-dependency", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
				},
				RelationshipContextFailures: tt.failures,
			}}}
			states := status.LocalTaskStateIndex{status.RunStateKey("alpha", "a-blocked"): tt.localState}

			projection := status.ProjectWithLocalTaskStates(state.Paths{}, snapshot, states)

			entries := groupEntries(t, projection, status.GroupNeedsAttention)
			if len(entries) == 0 || entries[0].Task.ID != "a-blocked" || entries[0].SemanticDetail.Kind != tt.wantKind || entries[0].Detail == "" {
				t.Fatalf("needs-attention entries = %#v, want a-blocked with %s diagnostic", entries, tt.wantKind)
			}
			if tt.wantText != "" && entries[0].Detail != tt.wantText {
				t.Errorf("detail = %q, want %q", entries[0].Detail, tt.wantText)
			}
			assertGroupTaskIDs(t, projection, status.GroupBlocked, nil)
		})
	}
}

func TestProjectCarriesEpicProgressWithoutReplacingStatusDetail(t *testing.T) {
	snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
		Repository: task.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a"},
		Tasks: []task.Task{
			{
				ID:        "a-epic",
				Title:     "epic",
				Status:    task.StatusInProgress,
				IssueType: task.IssueTypeEpic,
				Metadata:  task.Metadata{task.MetadataPRURL: "https://github.test/org/alpha/pull/44"},
				Relations: task.RelationSummary{ChildCount: 4},
			},
			{
				ID:        "a-open-child",
				Title:     "open child",
				Status:    task.StatusOpen,
				IssueType: task.IssueTypeTask,
				Relations: task.RelationSummary{ParentID: "a-epic"},
			},
			{
				ID:        "a-waiting-child",
				Status:    task.StatusOpen,
				IssueType: task.IssueTypeTask,
				Relations: task.RelationSummary{ParentID: "a-epic", DependencyIDs: []string{"a-open-child"}},
			},
			{
				ID:        "a-closed-child",
				Title:     "closed child",
				Status:    task.StatusClosed,
				IssueType: task.IssueTypeTask,
				Relations: task.RelationSummary{ParentID: "a-epic"},
			},
		},
	}}}

	projection := status.Project(snapshot)
	entry := projectionEntryByTaskID(t, projection, "a-epic")
	if !strings.Contains(entry.Detail, "https://github.test/org/alpha/pull/44") {
		t.Fatalf("epic detail = %q, want PR URL", entry.Detail)
	}
	if entry.SemanticDetail.Kind != status.DetailUnexpectedPRURL {
		t.Fatalf("epic semantic detail kind = %q, want %q", entry.SemanticDetail.Kind, status.DetailUnexpectedPRURL)
	}
	if entry.EpicProgress.Kind != status.DetailEpicProgress {
		t.Fatalf("epic progress kind = %q, want %q", entry.EpicProgress.Kind, status.DetailEpicProgress)
	}
	if entry.EpicProgress.Completed != 1 || entry.EpicProgress.Total != 4 {
		t.Fatalf(
			"epic progress = %d/%d, want 1/4",
			entry.EpicProgress.Completed,
			entry.EpicProgress.Total,
		)
	}

	snapshot.Repositories[0].Tasks[0].Relations.ChildCount = 0
	observed := status.Project(snapshot)
	assertGroupTaskIDs(t, observed, status.GroupBlocked, []string{"a-waiting-child"})
	if got := projectionEntryByTaskID(t, observed, "a-epic").EpicProgress.Total; got != 3 {
		t.Fatalf("observed child total = %d, want 3 including the dependency-blocked child", got)
	}
}

func TestProjectRequiresExternalReferenceBeforePrePRWorkflowStates(t *testing.T) {
	const missingRefDetail = "missing required external reference; set it with `orpheus task edit gated-open --external-ref <reference>`"

	snapshot, localStates := externalRefGateFixture()
	projection := status.ProjectWithLocalTaskStates(state.Paths{}, snapshot, localStates)
	attention := groupEntries(t, projection, status.GroupNeedsAttention)
	if len(attention) != 3 {
		t.Fatalf("needs-attention entries = %#v, want three missing-reference tasks", attention)
	}
	for _, entry := range attention {
		if !strings.HasPrefix(entry.Detail, "missing required external reference; set it with `orpheus task edit ") {
			t.Fatalf("needs-attention detail = %q, want external-reference guidance", entry.Detail)
		}
	}
	if attention[0].Detail != missingRefDetail {
		t.Fatalf("open task detail = %q, want %q", attention[0].Detail, missingRefDetail)
	}
	assertGroupTaskIDs(t, projection, status.GroupInReview, []string{"gated-pr"})
	assertGroupTaskIDs(t, projection, status.GroupReadyToRun, []string{"gated-fixed", "default-open"})

}

func TestProjectGatesChildReadinessOnImmediateParentEpic(t *testing.T) {
	snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
		Repository: task.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a"},
		Tasks: []task.Task{
			{ID: "a-paused", Status: task.StatusOpen, IssueType: task.IssueTypeEpic},
			{ID: "a-active", Status: task.StatusInProgress, IssueType: task.IssueTypeEpic, Relations: task.RelationSummary{ParentID: "a-paused"}},
			{ID: "a-child-task", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{ParentID: "a-active"}},
			{ID: "a-child-epic", Status: task.StatusOpen, IssueType: task.IssueTypeEpic, Relations: task.RelationSummary{ParentID: "a-active"}},
			{ID: "a-blocked-child", Status: task.StatusOpen, IssueType: task.IssueTypeBug, Relations: task.RelationSummary{ParentID: "a-paused"}},
			{ID: "a-missing-parent", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{ParentID: "a-gone"}},
			{ID: "a-non-epic-parent", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{ParentID: "a-child-task"}},
			{ID: "a-closed-parent", Status: task.StatusClosed, IssueType: task.IssueTypeEpic},
			{ID: "a-closed-parent-child", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{ParentID: "a-closed-parent"}},
			{ID: "a-unknown-parent", Status: task.Status("paused"), IssueType: task.IssueTypeEpic},
			{ID: "a-unknown-parent-child", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{ParentID: "a-unknown-parent"}},
			{ID: "a-running", Status: task.StatusInProgress, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{ParentID: "a-paused"}},
			{ID: "a-reviewing", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Metadata: task.Metadata{task.MetadataPRURL: "https://example.test/pr/1"}, Relations: task.RelationSummary{ParentID: "a-paused"}},
			{ID: "a-done", Status: task.StatusClosed, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{ParentID: "a-paused"}},
		},
	}}}
	localStates := status.LocalTaskStateIndex{
		status.RunStateKey("alpha", "a-running"): {LatestRun: &taskstate.RunAttempt{Attempt: 1, Status: taskstate.RunStatusRunning}},
		status.RunStateKey("alpha", "a-reviewing"): {
			Workflow: &workflow.View{Next: workflow.TaskRunRoute{Action: workflow.TaskRunActionOpenPR, PRURL: "https://example.test/pr/1"}},
		},
	}

	projection := status.ProjectWithLocalTaskStates(state.Paths{}, snapshot, localStates)
	assertGroupTaskIDs(t, projection, status.GroupReadyToRun, []string{"a-paused", "a-child-task", "a-child-epic"})
	assertGroupTaskIDs(t, projection, status.GroupBlocked, []string{"a-active", "a-blocked-child"})
	assertGroupTaskIDs(t, projection, status.GroupNeedsAttention, []string{"a-missing-parent", "a-non-epic-parent", "a-closed-parent-child", "a-unknown-parent", "a-unknown-parent-child"})
	assertGroupTaskIDs(t, projection, status.GroupWorking, []string{"a-running"})
	assertGroupTaskIDs(t, projection, status.GroupInReview, []string{"a-reviewing"})
	assertGroupTaskIDs(t, projection, status.GroupDoneClosed, []string{"a-closed-parent", "a-done"})

	blocked := groupEntries(t, projection, status.GroupBlocked)[1]
	if blocked.Detail != "immediate parent epic a-paused is open; immediate parent epic must be in_progress" {
		t.Fatalf("blocked detail = %q", blocked.Detail)
	}
	for _, entry := range groupEntries(t, projection, status.GroupNeedsAttention) {
		if entry.Task.Relations.ParentID == "" {
			continue
		}
		if !strings.Contains(entry.Detail, "immediate parent epic must be in_progress") {
			t.Fatalf("attention detail = %q, want parent epic guidance", entry.Detail)
		}
	}

}

func TestProjectStartedUnpreparedTaskFollowsOpenReadinessWithoutLifecycleConflict(t *testing.T) {
	snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
		Repository: task.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a"},
		Tasks: []task.Task{
			{ID: "a-dep", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
			{ID: "a-started-ready", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
			{ID: "a-started-blocked", Status: task.StatusOpen, IssueType: task.IssueTypeTask, Relations: task.RelationSummary{DependencyIDs: []string{"a-dep"}}},
		},
	}}}
	unpreparedView := func(id string) *workflow.View {
		return &workflow.View{
			TaskID:        id,
			Workflow:      1,
			WorkflowCount: 1,
			Phase:         workflow.PhasePreparation,
			PhaseNumber:   0,
			Next:          workflow.TaskRunRoute{Action: workflow.TaskRunActionStartImplementation},
		}
	}
	localStates := status.LocalTaskStateIndex{
		status.RunStateKey("alpha", "a-started-ready"):   {Workflow: unpreparedView("a-started-ready")},
		status.RunStateKey("alpha", "a-started-blocked"): {Workflow: unpreparedView("a-started-blocked")},
	}

	projection := status.ProjectWithLocalTaskStates(state.Paths{}, snapshot, localStates)

	assertGroupTaskIDs(t, projection, status.GroupReadyToRun, []string{"a-dep", "a-started-ready"})
	assertGroupTaskIDs(t, projection, status.GroupBlocked, []string{"a-started-blocked"})
	assertGroupTaskIDs(t, projection, status.GroupIdle, nil)
	assertGroupTaskIDs(t, projection, status.GroupNeedsAttention, nil)
}

func externalRefGateFixture() (task.SnapshotResult, status.LocalTaskStateIndex) {
	const titleTemplate = "[{{external_ref}}] {{summary}}"

	snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{
		{
			Repository: task.Repository{
				ID:            "gated",
				Name:          "Gated",
				TaskIDPrefix:  "gated",
				TitleTemplate: titleTemplate,
			},
			Tasks: []task.Task{
				{ID: "gated-open", Title: "missing ref open", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
				{ID: "gated-progress", Title: "missing ref in progress", Status: task.StatusInProgress, IssueType: task.IssueTypeTask},
				{
					ID:        "gated-local-review",
					Title:     "missing ref local review",
					Status:    task.StatusInProgress,
					IssueType: task.IssueTypeTask,
					Metadata: task.Metadata{
						task.MetadataBranch:   "main",
						task.MetadataWorktree: "/fixture/gated",
					},
				},
				{ID: "gated-fixed", Title: "external ref set", ExternalRef: "TREX-1234", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
				{
					ID:        "gated-pr",
					Title:     "external ref not needed after PR",
					Status:    task.StatusInProgress,
					IssueType: task.IssueTypeTask,
					Metadata:  task.Metadata{task.MetadataPRURL: "https://example.test/pr/1"},
				},
			},
		},
		{
			Repository: task.Repository{ID: "default", Name: "Default", TaskIDPrefix: "default"},
			Tasks: []task.Task{
				{ID: "default-open", Title: "default repo", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
			},
		},
	}}
	localReviewRun := taskstate.RunAttempt{
		Attempt: 1,
		Status:  taskstate.RunStatusSucceeded,
		Completion: &taskstate.Completion{
			CommitSubject:        "Ready for review",
			TechnicalExplanation: "Technical explanation.",
		},
	}
	localStates := status.LocalTaskStateIndex{
		status.RunStateKey("gated", "gated-local-review"): {
			LatestRun: &localReviewRun,
		},
		status.RunStateKey("gated", "gated-pr"): {
			Workflow: &workflow.View{Next: workflow.TaskRunRoute{Action: workflow.TaskRunActionOpenPR, PRURL: "https://example.test/pr/1"}},
		},
	}

	return snapshot, localStates
}

func TestProjectCompletionRequiresRecordedCompletionRegardlessOfCommitOutcome(t *testing.T) {
	for _, tt := range []struct {
		name, branch, worktree string
		completion             *taskstate.Completion
		wantGroup              status.GroupID
		wantDetail             string
	}{
		{name: "repository root completion", branch: "main", worktree: "/fixture/alpha", completion: &taskstate.Completion{CommitSubject: "Done"}, wantGroup: status.GroupInReview, wantDetail: "local review; run task run"},
		{name: "committed worktree completion", branch: "orpheus/a-task", worktree: "/fixture/worktree", completion: &taskstate.Completion{CommitSubject: "Done", Commit: "abc123"}, wantGroup: status.GroupInReview, wantDetail: "local review; run task run"},
		{name: "worktree commit failure", branch: "orpheus/a-task", worktree: "/fixture/worktree", completion: &taskstate.Completion{CommitSubject: "Done", CommitError: "commit failed"}, wantGroup: status.GroupInReview, wantDetail: "local review; run task run"},
		{name: "successful exit without completion", branch: "main", worktree: "/fixture/alpha", wantGroup: status.GroupIdle, wantDetail: "agent exited without completion"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
				Repository: task.Repository{ID: "alpha", Path: "/fixture/alpha", DefaultBranch: "main"},
				Tasks:      []task.Task{{ID: "a-task", Status: task.StatusInProgress, IssueType: task.IssueTypeTask, Metadata: task.Metadata{task.MetadataBranch: tt.branch, task.MetadataWorktree: tt.worktree}}},
			}}}
			run := taskstate.RunAttempt{Attempt: 1, Status: taskstate.RunStatusSucceeded, Completion: tt.completion}
			states := status.LocalTaskStateIndex{status.RunStateKey("alpha", "a-task"): {
				LatestRun: &run, GitFacts: testTaskTarget(tt.branch, tt.worktree),
				ExpectedTargets: testExpectedTargets("main", "/fixture/alpha", "orpheus/a-task", "/fixture/worktree"),
			}}

			got := status.ProjectWithLocalTaskStates(state.Paths{}, snapshot, states)

			assertGroupTaskIDs(t, got, tt.wantGroup, []string{"a-task"})
			assertGroupTaskIDs(t, got, status.GroupWorking, nil)
			if entry := projectionEntryByTaskID(t, got, "a-task"); !strings.Contains(entry.Detail, tt.wantDetail) {
				t.Fatalf("detail = %q, want %q", entry.Detail, tt.wantDetail)
			}
			if tt.completion == nil {
				assertGroupTaskIDs(t, got, status.GroupInReview, nil)
			}
		})
	}
}

func TestProjectWithLocalTaskStatesDoesNotShowClosedFinalizationAsLocalReview(t *testing.T) {
	closedAt := time.Date(2026, 6, 3, 11, 1, 0, 0, time.UTC)
	snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
		Repository: task.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a", Path: "/fixture/alpha", DefaultBranch: "main"},
		Tasks: []task.Task{{
			ID:        "a-main",
			Title:     "local main finalized",
			Status:    task.StatusInProgress,
			IssueType: task.IssueTypeTask,
			Metadata: task.Metadata{
				task.MetadataBranch:   "main",
				task.MetadataWorktree: "/fixture/alpha",
			},
		}},
	}}}
	latestRun := taskstate.RunAttempt{
		Attempt: 1,
		Status:  taskstate.RunStatusSucceeded,
		Completion: &taskstate.Completion{
			CommitSubject:        "Done",
			CommitBody:           "Ready for local review.",
			TechnicalExplanation: "Technical explanation.",
			CompletedAt:          time.Date(2026, 6, 3, 10, 1, 0, 0, time.UTC),
		},
	}
	localStates := status.LocalTaskStateIndex{
		status.RunStateKey("alpha", "a-main"): {
			LatestRun: &latestRun,
			GitFacts:  testTaskTarget("main", "/fixture/alpha"),
			Finalization: taskstate.Finalization{
				Commit:   "abc123",
				ClosedAt: &closedAt,
			},
			ExpectedTargets: testExpectedTargets("main", "/fixture/alpha", "orpheus/a-main", "/fixture/orpheus/worktrees/a-main"),
		},
	}

	got := status.ProjectWithLocalTaskStates(state.Paths{}, snapshot, localStates)

	assertGroupTaskIDs(t, got, status.GroupInReview, nil)
	assertGroupTaskIDs(t, got, status.GroupNeedsAttention, []string{"a-main"})
	entry := groupEntries(t, got, status.GroupNeedsAttention)[0]
	if entry.Detail != "finalization recorded but backend task is not closed" {
		t.Fatalf("needs-attention detail = %q, want stale finalization detail", entry.Detail)
	}
}

func TestProjectWithLocalTaskStatesClassifiesLatestReviewAttempts(t *testing.T) {
	tests := []struct {
		name           string
		review         taskstate.ReviewAttempt
		runs           []taskstate.RunAttempt
		wantGroup      status.GroupID
		wantDetail     string
		wantDetailPart string
	}{
		{
			name: "blocked review is idle follow-up work",
			review: reviewAttempt(1, taskstate.ReviewStatusBlocked, []taskstate.ReviewFinding{
				{Type: taskstate.FindingTypeBlocking, Title: "Bug", Description: "Fix it"},
				{Type: taskstate.FindingTypeAdvisory, Title: "Note", Description: "Consider it"},
			}),
			wantGroup:  status.GroupIdle,
			wantDetail: "review blocked by 1 finding(s); run task run",
		},
		{
			name: "blocked review targeted by follow-up returns to review",
			review: reviewAttempt(1, taskstate.ReviewStatusBlocked, []taskstate.ReviewFinding{
				{Type: taskstate.FindingTypeBlocking, Title: "Bug", Description: "Fix it", TargetedByRunAttempt: 2},
			}),
			wantGroup:  status.GroupInReview,
			wantDetail: "review blockers targeted; run task run",
		},
		{
			name: "failed follow-up target is ready to retry",
			review: reviewAttempt(1, taskstate.ReviewStatusBlocked, []taskstate.ReviewFinding{
				{Type: taskstate.FindingTypeBlocking, Title: "Bug", Description: "Fix it", TargetedByRunAttempt: 2},
			}),
			runs: []taskstate.RunAttempt{{
				Attempt:        2,
				Status:         taskstate.RunStatusFailed,
				ReviewFollowUp: &taskstate.ReviewFollowUp{ReviewAttempt: 1, FindingIndexes: []int{0}},
			}},
			wantGroup:  status.GroupIdle,
			wantDetail: "review follow-up failed; retry task run",
		},
		{
			name: "interrupted automated blocker decision returns to review",
			review: func() taskstate.ReviewAttempt {
				review := reviewAttempt(1, taskstate.ReviewStatusBlocked, []taskstate.ReviewFinding{
					{Type: taskstate.FindingTypeBlocking, Title: "Bug", Description: "Fix it"},
				})
				review.AutomatedBlockerDecisionInterrupted = true
				return review
			}(),
			wantGroup:  status.GroupInReview,
			wantDetail: "review blocker decision interrupted; run task run",
		},
		{
			name: "unkept automated blocker decision returns to review",
			review: func() taskstate.ReviewAttempt {
				review := reviewAttempt(1, taskstate.ReviewStatusBlocked, []taskstate.ReviewFinding{
					{Type: taskstate.FindingTypeBlocking, Step: "lint", Title: "Bug", Description: "Fix it"},
				})
				review.Steps = []taskstate.ReviewStep{{Kind: taskstate.ReviewStepKindCheck, Name: "lint"}}
				return review
			}(),
			wantGroup:  status.GroupInReview,
			wantDetail: "review blocker decision required; run task run",
		},
		{
			name: "running review with unkept automated blocker recovers through task run",
			review: func() taskstate.ReviewAttempt {
				review := reviewAttempt(1, taskstate.ReviewStatusRunning, []taskstate.ReviewFinding{
					{Type: taskstate.FindingTypeBlocking, Step: "lint", Title: "Bug", Description: "Fix it"},
				})
				review.Steps = []taskstate.ReviewStep{{Kind: taskstate.ReviewStepKindCheck, Name: "lint"}}
				return review
			}(),
			wantGroup:  status.GroupInReview,
			wantDetail: "review blocker decision required; run task run",
		},
		{
			name: "paused automated blocker decision resumes through task run",
			review: func() taskstate.ReviewAttempt {
				review := reviewAttempt(1, taskstate.ReviewStatusWaitingForAutomatedDecision, []taskstate.ReviewFinding{
					{Type: taskstate.FindingTypeBlocking, Step: "lint", Title: "Bug", Description: "Fix it"},
				})
				review.Step = "lint"
				review.Steps = []taskstate.ReviewStep{{Kind: taskstate.ReviewStepKindCheck, Name: "lint"}}
				return review
			}(),
			wantGroup:  status.GroupInReview,
			wantDetail: "review blocker decision paused at lint; run task run",
		},
		{
			name:       "aborted review is reviewing retry",
			review:     reviewAttempt(1, taskstate.ReviewStatusAborted, nil),
			wantGroup:  status.GroupInReview,
			wantDetail: "review aborted; run task run",
		},
		{
			name:       "failed review needs operator attention",
			review:     reviewAttempt(1, taskstate.ReviewStatusFailed, nil),
			wantGroup:  status.GroupNeedsAttention,
			wantDetail: "review failed operationally; run task run",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := localReviewSnapshot("a-main", "/fixture/alpha")
			latestRun := localReviewRun("/fixture/alpha")
			localStates := status.LocalTaskStateIndex{
				status.RunStateKey("alpha", "a-main"): {
					LatestRun:       &latestRun,
					Runs:            tt.runs,
					GitFacts:        testTaskTarget("main", "/fixture/alpha"),
					LatestReview:    &tt.review,
					ExpectedTargets: testExpectedTargets("main", "/fixture/alpha", "orpheus/a-main", "/fixture/orpheus/worktrees/a-main"),
				},
			}

			got := status.ProjectWithLocalTaskStates(state.Paths{}, snapshot, localStates)
			assertGroupTaskIDs(t, got, tt.wantGroup, []string{"a-main"})
			entry := groupEntries(t, got, tt.wantGroup)[0]
			if tt.wantDetail != "" && entry.Detail != tt.wantDetail {
				t.Fatalf("detail = %q, want %q", entry.Detail, tt.wantDetail)
			}
			if tt.wantDetailPart != "" && !strings.Contains(entry.Detail, tt.wantDetailPart) {
				t.Fatalf("detail = %q, want to contain %q", entry.Detail, tt.wantDetailPart)
			}
		})
	}
}

func TestProjectUsesControllerActionsBeforeHistoricalPRAndReviewFacts(t *testing.T) {
	for _, tc := range []struct {
		action workflow.TaskRunAction
		group  status.GroupID
		detail status.DetailKind
		text   string
	}{
		{workflow.TaskRunActionResumeReview, status.GroupInReview, status.DetailReviewContinuation, "review continuation ready; run task run"},
		{workflow.TaskRunActionAwaitDecision, status.GroupInReview, status.DetailPublicationDecision, "publication decision pending"},
		{workflow.TaskRunActionPublish, status.GroupInReview, status.DetailPublicationAuthorized, "publication authorized"},
		{workflow.TaskRunActionRetryFinalization, status.GroupNeedsAttention, status.DetailFinalizationPending, "delivery verified"},
		{workflow.TaskRunActionCompleted, status.GroupNeedsAttention, status.DetailFinalizedButOpen, "finalization recorded but backend task is not closed"},
		{workflow.TaskRunActionOpenPR, status.GroupInReview, status.DetailPullRequest, "https://example.test/pr/current"},
		{workflow.TaskRunActionImplementationActive, status.GroupWorking, status.DetailRunRunning, "run attempt 2 is running"},
		{workflow.TaskRunActionFinishImplementation, status.GroupInReview, status.DetailImplementationOutputPending, "implementation output pending; run task run"},
		{workflow.TaskRunActionNeedsAttention, status.GroupNeedsAttention, status.DetailPRClosedUnmerged, "PR is closed without merge"},
	} {
		t.Run(string(tc.action), func(t *testing.T) {
			item := task.Task{ID: "a-task", Status: task.StatusInProgress, IssueType: task.IssueTypeTask, Metadata: task.Metadata{task.MetadataPRURL: "https://example.test/pr/historical"}}
			route := workflow.TaskRunRoute{Action: tc.action, PRURL: "https://example.test/pr/current"}
			if tc.action == workflow.TaskRunActionNeedsAttention {
				route.AttentionReason = workflow.TaskRunAttentionPRClosedUnmerged
				route.Advice = "PR is closed without merge"
			}
			snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{Repository: task.Repository{ID: "alpha"}, Tasks: []task.Task{item}}}}
			run := taskstate.RunAttempt{Attempt: 2, Status: taskstate.RunStatusRunning}
			historicalReview := reviewAttempt(1, taskstate.ReviewStatusWaitingForManual, nil)
			locals := status.LocalTaskStateIndex{status.RunStateKey("alpha", item.ID): {LatestRun: &run, LatestReview: &historicalReview, Workflow: &workflow.View{Next: route}}}

			projected := status.ProjectWithLocalTaskStates(state.Paths{}, snapshot, locals)

			assertGroupTaskIDs(t, projected, tc.group, []string{item.ID})
			entry := projectionEntryByTaskID(t, projected, item.ID)
			if entry.SemanticDetail.Kind != tc.detail || !strings.Contains(entry.Detail, tc.text) {
				t.Fatalf("entry = %+v, want %s with %q", entry, tc.detail, tc.text)
			}
			if strings.Contains(entry.Detail, "historical") {
				t.Fatalf("controller action hidden by historical PR: %s", entry.Detail)
			}
		})
	}
}

func TestProjectWithRunStatesClassifiesLatestAttachedAttempts(t *testing.T) {
	snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
		Repository: task.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a"},
		Tasks: []task.Task{
			{ID: "a-running", Title: "running", Status: task.StatusInProgress, IssueType: task.IssueTypeTask},
			{ID: "a-failed", Title: "failed", Status: task.StatusInProgress, IssueType: task.IssueTypeTask},
			{ID: "a-idle-succeeded", Title: "succeeded", Status: task.StatusInProgress, IssueType: task.IssueTypeTask},
			{ID: "a-idle-no-run", Title: "no run", Status: task.StatusInProgress, IssueType: task.IssueTypeTask},
			{ID: "a-open-history", Title: "open history", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
			{ID: "a-ready", Title: "ready", Status: task.StatusOpen, IssueType: task.IssueTypeTask},
		},
	}}}
	runStates := status.RunStateIndex{
		status.RunStateKey("alpha", "a-running"):        {Attempt: 2, Status: taskstate.RunStatusRunning},
		status.RunStateKey("alpha", "a-failed"):         {Attempt: 3, Status: taskstate.RunStatusFailed},
		status.RunStateKey("alpha", "a-idle-succeeded"): {Attempt: 4, Status: taskstate.RunStatusSucceeded},
		status.RunStateKey("alpha", "a-open-history"):   {Attempt: 1, Status: taskstate.RunStatusFailed},
	}

	got := status.ProjectWithRunStates(snapshot, runStates)

	assertLatestAttachedAttemptProjection(t, got)
	assertGroupTaskIDs(t, got, status.GroupReadyToRun, []string{"a-ready"})

	for _, hasHandoff := range []bool{false, true} {
		name := "without handoff"
		var completion *taskstate.Completion
		if hasHandoff {
			name = "handoff without successful exit"
			completion = &taskstate.Completion{CommitSubject: "feat: intent"}
		}
		t.Run(name, func(t *testing.T) {
			interrupted := localReviewSnapshot("a-interrupted", "/fixture/repo")
			projected := status.ProjectWithRunStates(interrupted, status.RunStateIndex{
				status.RunStateKey("alpha", "a-interrupted"): {Attempt: 5, Status: taskstate.RunStatusInterrupted, Completion: completion},
			})
			assertGroupTaskIDs(t, projected, status.GroupInReview, nil)
			assertGroupTaskIDs(t, projected, status.GroupIdle, []string{"a-interrupted"})
			entry := groupEntries(t, projected, status.GroupIdle)[0]
			if entry.Detail != "implementation interrupted; retry task run" {
				t.Fatalf("interrupted detail = %q; must retry rather than imply review permission", entry.Detail)
			}
		})
	}
}

func localReviewSnapshot(taskID string, repoPath string) task.SnapshotResult {
	return task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
		Repository: task.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a", Path: repoPath, DefaultBranch: "main"},
		Tasks: []task.Task{{
			ID:        taskID,
			Title:     "local main review",
			Status:    task.StatusInProgress,
			IssueType: task.IssueTypeTask,
			Metadata: task.Metadata{
				task.MetadataBranch:   "main",
				task.MetadataWorktree: repoPath,
			},
		}},
	}}}
}

func localReviewRun(repoPath string) taskstate.RunAttempt {
	return taskstate.RunAttempt{
		Attempt: 1,
		Status:  taskstate.RunStatusSucceeded,
		Completion: &taskstate.Completion{
			CommitSubject:        "Done",
			CommitBody:           "Ready for local review.",
			TechnicalExplanation: "Technical explanation.",
			CompletedAt:          time.Date(2026, 6, 3, 10, 1, 0, 0, time.UTC),
		},
	}
}

func reviewAttempt(
	attempt int,
	reviewStatus taskstate.ReviewStatus,
	findings []taskstate.ReviewFinding,
) taskstate.ReviewAttempt {
	finishedAt := time.Date(2026, 6, 3, 11, 0, 0, 0, time.UTC)
	return taskstate.ReviewAttempt{
		Attempt:    attempt,
		Status:     reviewStatus,
		Pipeline:   "default",
		Step:       "local-review",
		StartedAt:  time.Date(2026, 6, 3, 10, 30, 0, 0, time.UTC),
		FinishedAt: &finishedAt,
		Findings:   findings,
	}
}

func assertLatestAttachedAttemptProjection(t *testing.T, got status.Projection) {
	t.Helper()

	working := groupEntries(t, got, status.GroupWorking)
	if len(working) != 1 || working[0].Task.ID != "a-running" || working[0].Detail != "run attempt 2 is running" {
		t.Fatalf("working entries = %#v, want running attempt detail", working)
	}
	idle := groupEntries(t, got, status.GroupIdle)
	if len(idle) != 2 || idle[0].Task.ID != "a-idle-succeeded" || idle[1].Task.ID != "a-idle-no-run" {
		t.Fatalf("idle entries = %#v, want succeeded and no-run tasks", idle)
	}
	hasSucceededAttempt := strings.Contains(idle[0].Detail, "run attempt 4 succeeded")
	hasNonInferenceDetail := strings.Contains(
		idle[0].Detail,
		"agent exited without completion",
	)
	if !hasSucceededAttempt || !hasNonInferenceDetail {
		t.Fatalf("succeeded idle detail = %q, want missing-completion detail", idle[0].Detail)
	}
	if idle[1].Detail != "no attached run recorded" {
		t.Fatalf("no-run idle detail = %q, want no-run detail", idle[1].Detail)
	}
	attention := groupEntries(t, got, status.GroupNeedsAttention)
	if len(attention) != 2 {
		t.Fatalf("needs-attention entries = %#v, want failed and open-history tasks", attention)
	}
	if attention[0].Task.ID != "a-failed" || attention[0].Detail != "run attempt 3 failed" {
		t.Fatalf("needs-attention entries = %#v, want failed attempt detail first", attention)
	}
	hasLifecycleConflict := strings.Contains(
		attention[1].Detail,
		"task lifecycle conflicts with local work",
	)
	hasFailedRunDetail := strings.Contains(
		attention[1].Detail,
		"run attempt 1 failed",
	)
	if attention[1].Task.ID != "a-open-history" || !hasLifecycleConflict || !hasFailedRunDetail {
		t.Fatalf("needs-attention entries = %#v, want open task run-history detail", attention)
	}
}

func TestProjectTreatsCrossRepositoryContextAsUnavailableRatherThanMissing(t *testing.T) {
	snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
		Repository: task.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a"},
		Tasks: []task.Task{{
			ID:        "a-task",
			Title:     "cross-repository dependency",
			Status:    task.StatusOpen,
			IssueType: task.IssueTypeTask,
			Relations: task.RelationSummary{DependencyIDs: []string{"b-dependency"}},
		}},
		RelationshipContextFailures: []task.RelationshipContextFailure{{
			TaskID:              "a-task",
			ReferenceID:         "b-dependency",
			ReferenceRepository: task.Repository{ID: "beta", Name: "Beta", TaskIDPrefix: "b"},
		}},
	}}}

	entry := projectionEntryByTaskID(t, status.Project(snapshot), "a-task")
	if entry.SemanticDetail.Kind != status.DetailRelationshipContextUnavailable || entry.SemanticDetail.ID != "b-dependency" {
		t.Fatalf("semantic detail = %#v, want unavailable cross-repository dependency", entry.SemanticDetail)
	}
	if !strings.Contains(entry.Detail, "b-dependency in repository beta") || strings.Contains(entry.Detail, "missing dependency") {
		t.Fatalf("detail = %q, want named unavailable dependency without missing diagnostic", entry.Detail)
	}
}

func TestProjectRetainsParentFailureAfterEarlierDependencyFailure(t *testing.T) {
	snapshot := task.SnapshotResult{Repositories: []task.RepositorySnapshot{{
		Repository: task.Repository{ID: "alpha", Name: "Alpha", TaskIDPrefix: "a"},
		Tasks: []task.Task{{
			ID:        "a-task",
			Title:     "failed parent and dependency lookups",
			Status:    task.StatusOpen,
			IssueType: task.IssueTypeTask,
			Relations: task.RelationSummary{
				ParentID:      "a-parent",
				DependencyIDs: []string{"a-dependency"},
			},
		}},
		RelationshipContextFailures: []task.RelationshipContextFailure{
			{TaskID: "a-task", ReferenceID: "a-dependency"},
			{TaskID: "a-task", ReferenceID: "a-parent"},
		},
	}}}

	entry := projectionEntryByTaskID(t, status.Project(snapshot), "a-task")
	if entry.SemanticDetail.Kind != status.DetailRelationshipContextUnavailable || entry.SemanticDetail.ID != "a-parent" {
		t.Fatalf("semantic detail = %#v, want unavailable parent context", entry.SemanticDetail)
	}
	if strings.Contains(entry.Detail, "missing parent") {
		t.Fatalf("detail = %q, must not report failed parent lookup as missing", entry.Detail)
	}
}

func assertProjectionGroupOrder(t *testing.T, projection status.Projection, expected []status.GroupID) {
	t.Helper()

	if len(projection.Groups) != len(expected) {
		t.Fatalf("group count = %d, want %d", len(projection.Groups), len(expected))
	}
	for i, groupID := range expected {
		if projection.Groups[i].ID != groupID {
			t.Fatalf("group order = %#v, want %s at position %d", projection.Groups, groupID, i)
		}
	}
}

func assertGroupTaskIDs(t *testing.T, projection status.Projection, groupID status.GroupID, expected []string) {
	t.Helper()

	entries := groupEntries(t, projection, groupID)
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.Task.ID)
	}
	if len(got) != len(expected) {
		t.Fatalf("group %s task ids = %v, want %v", groupID, got, expected)
	}
	for i := range got {
		if got[i] != expected[i] {
			t.Fatalf("group %s task ids = %v, want %v", groupID, got, expected)
		}
	}
}

func groupEntries(t *testing.T, projection status.Projection, groupID status.GroupID) []status.Entry {
	t.Helper()

	for _, group := range projection.Groups {
		if group.ID == groupID {
			return group.Entries
		}
	}
	t.Fatalf("missing group %s", groupID)
	return nil
}

func projectionEntryByTaskID(t *testing.T, projection status.Projection, taskID string) status.Entry {
	t.Helper()

	for _, group := range projection.Groups {
		for _, entry := range group.Entries {
			if entry.Task.ID == taskID {
				return entry
			}
		}
	}
	t.Fatalf("missing projected task %s", taskID)
	return status.Entry{}
}

func testTaskTarget(branch string, worktree string) *taskstate.GitFacts {
	return &taskstate.GitFacts{
		Branch:   branch,
		Worktree: worktree,
	}
}

func testExpectedTargets(
	mainBranch string,
	mainWorktree string,
	worktreeBranch string,
	worktreePath string,
) *tasktarget.ExpectedTargets {
	return &tasktarget.ExpectedTargets{
		MainSolo: tasktarget.Target{
			Kind:     tasktarget.TargetMainSolo,
			Branch:   mainBranch,
			Worktree: mainWorktree,
		},
		WorktreeTeam: tasktarget.Target{
			Kind:     tasktarget.TargetWorktreeTeam,
			Branch:   worktreeBranch,
			Worktree: worktreePath,
		},
	}
}
