package workflow_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/stretchr/testify/require"
)

type cancelTaskFixture struct {
	item     task.Task
	snapshot *work.State
}

func (f *cancelTaskFixture) Get(context.Context, string) (task.Task, error) {
	return f.item.Clone(), nil
}
func (f *cancelTaskFixture) Cancel(context.Context, string, string) error {
	f.item.Status = task.StatusCancelled
	return nil
}
func (f *cancelTaskFixture) Load(string, string) (taskstate.TaskState, error) {
	return taskstate.TaskState{Work: f.snapshot}, nil
}

func checkCancellationOutcome(t *testing.T, snapshot *work.State, metadata task.Metadata, probe phaseexec.ProcessProbe, wantError string) {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	repo := task.Repository{ID: "alpha", Path: root, DefaultBranch: "main"}
	fixture := &cancelTaskFixture{item: task.Task{ID: "op-1", IssueType: task.IssueTypeTask, Status: task.StatusInProgress, Metadata: metadata}, snapshot: snapshot}
	service := workflow.CancelService{Paths: paths, Store: fixture, ProcessProbe: probe, InspectWorktree: func(string) error { return os.ErrNotExist }}
	result, err := service.Cancel(t.Context(), repo, fixture, fixture.item.ID, "", nil)
	if wantError != "" {
		require.ErrorContains(t, err, wantError)
		require.False(t, result.Changed)
		require.Equal(t, task.StatusInProgress, fixture.item.Status)
		return
	}
	require.NoError(t, err)
	require.True(t, result.Changed)
	require.Equal(t, task.StatusCancelled, fixture.item.Status)
}

func TestCancellationChecksRecordedExecutionLiveness(t *testing.T) {
	probe := func(pid int) (agentexec.ProcessLiveness, error) {
		if pid == 10 {
			return agentexec.ProcessAbsent, nil
		}
		return agentexec.ProcessUnknown, nil
	}
	for _, tc := range []struct {
		name      string
		phase     work.Phase
		wantError string
	}{
		{
			name: "review supervisor cannot be verified",
			phase: &work.ReviewPhase{Steps: []work.ReviewStep{&work.AgentReviewStep{Execution: work.AgentExecution{
				SupervisorPID: 30, Process: &work.RunningProcess{},
			}}}},
			wantError: "review execution is unverifiable",
		},
		{
			name:      "check has no observed result or start failure",
			phase:     &work.ReviewPhase{Steps: []work.ReviewStep{&work.CheckStep{}}},
			wantError: "review check execution is unverifiable",
		},
		{
			name: "prior command success does not verify a reopened inspection",
			phase: &work.ReviewPhase{Steps: []work.ReviewStep{&work.ManualReviewStep{
				InspectionPending: new(true),
				CommandResult:     &work.ExitedProcess{Code: new(0)},
			}}},
			wantError: "manual review command execution is unverifiable",
		},
		{
			name: "stale implementation has no live processes",
			phase: &work.ImplementationPhase{Execution: work.AgentExecution{
				SupervisorPID: 10, ChildPID: 10, Process: &work.RunningProcess{},
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := &work.State{Workflows: []work.Workflow{{Phases: []work.Phase{tc.phase}}}}
			checkCancellationOutcome(t, snapshot, nil, probe, tc.wantError)
		})
	}
}

func TestCancellationRequiresPublicationToBeSettledWithoutDelivery(t *testing.T) {
	const url = "https://example.invalid/pr/123"
	delivered := &work.PublicationPhase{Delivery: &work.PullRequestDelivery{PullRequest: work.PullRequestRef{URL: url}}}
	for _, tc := range []struct {
		name      string
		metadata  task.Metadata
		phases    []work.Phase
		wantError string
	}{
		{
			name:   "no effect reserved at a publication decision",
			phases: []work.Phase{&work.PublicationPhase{}},
		},
		{
			name:      "publication could have pushed without recording a PR",
			phases:    []work.Phase{&work.PublicationPhase{Operation: &work.PublicationOperation{Public: &work.CodeIdentity{Commit: "public"}}}},
			wantError: "unresolved publication",
		},
		{
			name:      "recorded merged PR must finalize",
			phases:    []work.Phase{delivered, &work.ExternalReviewPhase{Outcome: &work.PROutcome{State: work.PRMerged}}},
			wantError: "normal finalization",
		},
		{
			name:      "observed direct delivery must finalize",
			phases:    []work.Phase{&work.PublicationPhase{Delivery: &work.DirectDelivery{}}},
			wantError: "normal finalization",
		},
		{
			name:      "closed PR is unrelated to source pointer",
			metadata:  task.Metadata{task.MetadataPRURL: "https://example.invalid/pr/999"},
			phases:    []work.Phase{delivered, &work.ExternalReviewPhase{Outcome: &work.PROutcome{State: work.PRClosedUnmerged}}},
			wantError: "no verified closed-unmerged outcome",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A pending reset does not erase prior external effects.
			snapshot := &work.State{Workflows: []work.Workflow{{Phases: tc.phases}, {}}}
			checkCancellationOutcome(t, snapshot, tc.metadata, nil, tc.wantError)
		})
	}
}
