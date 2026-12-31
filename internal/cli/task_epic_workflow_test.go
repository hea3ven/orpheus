//go:build workflow

package cli_test

import (
	"errors"
	"strings"
	"testing"

	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowTaskStartActivatesEligibleEpicAndRejectsOrdinaryTask(t *testing.T) {
	f := newCommandWorkflow(t).withTaskRunner()
	f.backend = f.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	parent := f.createOpenTask("Parent", "--type", "epic")
	f.mustExecute("task", "start", parent)
	dependency := f.createOpenTask("Prerequisite")
	require.NoError(t, f.backend.Close(t.Context(), dependency))
	epic := f.createOpenTask("Release", "--type", "epic", "--parent", parent, "--blocked-by", dependency)

	stdout, stderr := f.mustExecute("task", "start", epic)

	assert.Empty(t, stderr)
	assert.Equal(t, "Epic "+epic+" started.\n", stdout)
	_, active := f.loadFinalTask(epic)
	assert.Equal(t, taskmodel.StatusInProgress, active.Status)
	assert.Equal(t, parent, active.Relations.ParentID)
	assert.Equal(t, []string{dependency}, active.Relations.DependencyIDs)

	// Epics reject task-only flags without activating.
	otherEpic := f.createOpenTask("Rejected flags", "--type", "epic", "--parent", parent)
	for _, flag := range [][]string{{"--repo-root"}, {"--interactive=false"}, {"--agent", "impl"}, {"--pipeline", "standard"}} {
		_, _, err := f.execute(append([]string{"task", "start", otherEpic}, flag...)...)
		require.ErrorContains(t, err, "apply only to tasks, not epics")
		_, untouchedEpic := f.loadFinalTask(otherEpic)
		assert.Equal(t, taskmodel.StatusOpen, untouchedEpic.Status)
	}

	ordinary := f.createOpenTask("Implementation")
	startOut, startErr := f.mustExecute("task", "start", ordinary)
	assert.Empty(t, startErr)
	assert.Contains(t, startOut, "Task "+ordinary+" started")
	startedState, untouched := f.loadFinalTask(ordinary)
	assert.Equal(t, taskmodel.StatusOpen, untouched.Status)
	require.NotNil(t, startedState.Work)
	require.Len(t, startedState.Work.Workflows, 1)
	assert.Empty(t, startedState.Work.Workflows[0].Phases)
}

func TestIntegrationWorkflowTaskStartHonorsParentDependencyAndIdempotency(t *testing.T) {
	for _, tt := range []struct {
		name      string
		tasks     []taskmodel.Task
		getErrors map[string]error
		forbidGet []string
		wantOut   string
		wantErr   string
		wantCall  []string
	}{

		{name: "closed epic", tasks: []taskmodel.Task{ownershipAuthoringEpic("op-epic", taskmodel.StatusClosed)}, wantErr: "cannot be started"},
		{name: "incomplete dependency identifiers", tasks: []taskmodel.Task{
			func() taskmodel.Task {
				epic := ownershipAuthoringEpic("op-epic", taskmodel.StatusOpen)
				epic.Relations.BlockedByCount = 2
				epic.Relations.DependencyIDs = []string{"op-dependency"}
				return epic
			}(),
			ownershipAuthoringTask("op-dependency", "Prerequisite", taskmodel.StatusClosed, taskmodel.IssueTypeTask),
		}, wantErr: "source reports 2 blockers but only 1 identifiers"},
		{
			name: "parent not active",
			tasks: []taskmodel.Task{
				func() taskmodel.Task {
					epic := ownershipAuthoringEpic("op-epic", taskmodel.StatusOpen)
					epic.Relations.ParentID = "op-parent"
					return epic
				}(),
				ownershipAuthoringEpic("op-parent", taskmodel.StatusOpen),
			},
			wantErr: "parent epic op-parent must be in progress",
		},
		{
			name: "dependency remains active",
			tasks: []taskmodel.Task{
				func() taskmodel.Task {
					epic := ownershipAuthoringEpic("op-epic", taskmodel.StatusOpen)
					epic.Relations.DependencyIDs = []string{"op-dependency"}
					return epic
				}(),
				ownershipAuthoringTask("op-dependency", "Prerequisite", taskmodel.StatusInProgress, taskmodel.IssueTypeTask),
			},
			wantErr: "blocking dependencies are not closed: op-dependency",
		},
		{
			name: "reuses local source-provided dependency row",
			tasks: []taskmodel.Task{
				func() taskmodel.Task {
					epic := ownershipAuthoringEpic("op-epic", taskmodel.StatusOpen)
					epic.Relations.DependencyIDs = []string{"op-dependency"}
					epic.RelatedItems = []taskmodel.Task{
						ownershipAuthoringTask("op-dependency", "Prerequisite", taskmodel.StatusClosed, taskmodel.IssueTypeTask),
					}
					return epic
				}(),
			},
			getErrors: map[string]error{"op-dependency": errors.New("unexpected local dependency read")},
			forbidGet: []string{"op-dependency"},
			wantOut:   "Epic op-epic started.\n",
			wantCall:  []string{"op-epic"},
		},
		{
			name:     "already in progress",
			tasks:    []taskmodel.Task{ownershipAuthoringEpic("op-epic", taskmodel.StatusInProgress)},
			wantOut:  "Epic op-epic is already in progress.\n",
			wantCall: nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			backend := newOwnershipAuthoringBackend(tt.tasks...)
			backend.getErrors = tt.getErrors
			setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)

			stdout, stderr, err := fixture.execute("task", "start", "op-epic")
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Empty(t, stdout)
				assert.Empty(t, stderr)
				assert.Empty(t, backend.started)
				return
			}
			require.NoError(t, err)
			assert.Empty(t, stderr)
			assert.Equal(t, tt.wantOut, stdout)
			assert.Equal(t, tt.wantCall, backend.started)
			for _, forbidden := range tt.forbidGet {
				assert.NotContains(t, backend.getCalls, forbidden)
			}
		})
	}
}

func TestIntegrationWorkflowTaskCloseRequiresVerifiedClosedChildrenAndIsIdempotent(t *testing.T) {
	for _, tt := range []struct {
		name     string
		tasks    []taskmodel.Task
		wantOut  string
		wantErr  string
		wantCall []string
	}{

		{name: "open epic", tasks: []taskmodel.Task{ownershipAuthoringEpic("op-epic", taskmodel.StatusOpen)}, wantErr: "can only be closed when in progress"}, {
			name: "closes fully completed epic",
			tasks: []taskmodel.Task{
				func() taskmodel.Task {
					epic := ownershipAuthoringEpic("op-epic", taskmodel.StatusInProgress)
					epic.Relations.ChildCount = 2
					return epic
				}(),
				func() taskmodel.Task {
					child := ownershipAuthoringTask("op-child-a", "Child A", taskmodel.StatusClosed, taskmodel.IssueTypeTask)
					child.Relations.ParentID = "op-epic"
					return child
				}(),
				func() taskmodel.Task {
					child := ownershipAuthoringEpic("op-child-b", taskmodel.StatusClosed)
					child.Relations.ParentID = "op-epic"
					return child
				}(),
			},
			wantOut:  "Epic op-epic closed.\n",
			wantCall: []string{"op-epic"},
		},
		{
			name: "reports active child ids",
			tasks: []taskmodel.Task{
				func() taskmodel.Task {
					epic := ownershipAuthoringEpic("op-epic", taskmodel.StatusInProgress)
					epic.Relations.ChildCount = 2
					return epic
				}(),
				func() taskmodel.Task {
					child := ownershipAuthoringTask("op-child-z", "Child Z", taskmodel.StatusOpen, taskmodel.IssueTypeTask)
					child.Relations.ParentID = "op-epic"
					return child
				}(),
				func() taskmodel.Task {
					child := ownershipAuthoringTask("op-child-a", "Child A", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)
					child.Relations.ParentID = "op-epic"
					return child
				}(),
			},
			wantErr: "direct child items are still active: op-child-a, op-child-z",
		},
		{
			name: "refuses incomplete child listing",
			tasks: []taskmodel.Task{
				func() taskmodel.Task {
					epic := ownershipAuthoringEpic("op-epic", taskmodel.StatusInProgress)
					epic.Relations.ChildCount = 2
					return epic
				}(),
				func() taskmodel.Task {
					child := ownershipAuthoringTask("op-child", "Child", taskmodel.StatusClosed, taskmodel.IssueTypeTask)
					child.Relations.ParentID = "op-epic"
					return child
				}(),
			},
			wantErr: "child information is incomplete",
		},
		{
			name:     "already closed",
			tasks:    []taskmodel.Task{ownershipAuthoringEpic("op-epic", taskmodel.StatusClosed)},
			wantOut:  "Epic op-epic is already closed.\n",
			wantCall: nil,
		},
		{
			name:    "ordinary task uses normal workflow guidance",
			tasks:   []taskmodel.Task{ownershipAuthoringTask("op-epic", "Not epic", taskmodel.StatusInProgress, taskmodel.IssueTypeTask)},
			wantErr: "use `orpheus task run op-epic` for the normal task workflow",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			backend := newOwnershipAuthoringBackend(tt.tasks...)
			setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)

			stdout, stderr, err := fixture.execute("task", "close", "op-epic")
			if tt.wantErr != "" {
				require.Error(t, err)
				if tt.name == "ordinary task uses normal workflow guidance" {
					assert.ErrorIs(t, err, workflow.ErrNotEpic)
				}
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Empty(t, stdout)
				assert.Empty(t, stderr)
				assert.Empty(t, backend.closed)
				return
			}
			require.NoError(t, err)
			assert.Empty(t, stderr)
			assert.Equal(t, tt.wantOut, stdout)
			assert.Equal(t, tt.wantCall, backend.closed)
		})
	}
}

func TestIntegrationWorkflowTaskEpicLifecycleFailuresAreSourceNeutral(t *testing.T) {
	for _, tt := range []struct {
		name      string
		command   string
		status    taskmodel.Status
		failure   string
		wantError string
	}{
		{name: "start", command: "start", status: taskmodel.StatusOpen, failure: "Beads update failed in /fixture/repos/alpha", wantError: "cannot start epic op-epic"},
		{name: "close", command: "close", status: taskmodel.StatusInProgress, failure: "bd close failed in /fixture/repos/alpha", wantError: "cannot close epic op-epic"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			backend := newOwnershipAuthoringBackend(ownershipAuthoringEpic("op-epic", tt.status))
			if tt.command == "start" {
				backend.startError = sourceNeutralFailure(tt.failure)
			} else {
				backend.closeError = sourceNeutralFailure(tt.failure)
			}
			setupOwnershipAuthoringWorkflow(t, fixture, ownershipAuthoringRepo(), backend)

			stdout, stderr, err := fixture.execute("task", tt.command, "op-epic")

			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantError)
			assert.Empty(t, stdout)
			assert.Empty(t, stderr)
			for _, forbidden := range []string{"Beads", "/fixture/repos/alpha", "bd update", "bd close"} {
				if strings.Contains(err.Error(), forbidden) {
					t.Fatalf("task %s error = %q, must not expose %q", tt.command, err, forbidden)
				}
			}
		})
	}
}
