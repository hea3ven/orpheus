package taskstate_test

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInterruptedImplementationProjectsTerminalAuditFacts(t *testing.T) {
	stopped := &work.InterruptedProcess{At: projectionAt(2), Reason: "supervisor_and_child_pids_absent", Trigger: "doctor_fix"}
	run := &work.ImplementationPhase{Execution: work.AgentExecution{
		StartedAt: projectionAt(1), SupervisorPID: 123, ChildPID: 456, Process: stopped,
	}}
	history := work.State{RepositoryID: "repo", TaskID: "task", Workflows: []work.Workflow{{Phases: []work.Phase{projectionPreparation(), run}}}}

	view, err := taskstate.Project(history)

	require.NoError(t, err)
	require.Len(t, view.Runs, 1)
	interrupted := view.Runs[0]
	assert.Equal(t, taskstate.RunStatusInterrupted, interrupted.Status)
	assert.Equal(t, &stopped.At, interrupted.Execution.FinishedAt)
	assert.Equal(t, 123, interrupted.Execution.SupervisorPID)
	assert.Equal(t, 456, interrupted.Execution.ChildPID)
	assertInterruptionEvent(t, view, taskstate.EventRunInterrupted, work.AttemptRef{RepositoryID: "repo", TaskID: "task", Phase: 1}, stopped)
}

func TestInterruptedReviewPreservesProcessAuditAndOnlyExcludesTheInterruptedStepFindings(t *testing.T) {
	history := testutil.ReviewableWork("repo", "task", "/fixture/work", "task-branch")
	w := history.ActiveWorkflow()
	w.ReviewContracts = []work.ReviewContract{{PipelineKey: "ai", Slots: []work.ReviewSlot{
		{Kind: work.ReviewAgent, ConfigKey: "first"}, {Kind: work.ReviewAgent, ConfigKey: "second"},
	}}}
	stopped := &work.InterruptedProcess{At: projectionAt(5), Reason: "supervisor_and_child_pids_absent", Trigger: "doctor_fix"}
	first := &work.AgentReviewStep{Slot: 0,
		Execution: work.AgentExecution{StartedAt: projectionAt(1), Process: &work.ExitedProcess{At: projectionAt(2), Code: new(0)}},
		Report:    &work.ReviewReport{Findings: []work.Finding{{Classification: work.FindingBlocking, Title: "first finding", Description: "Authoritative report"}}},
	}
	second := &work.AgentReviewStep{Slot: 1,
		Execution: work.AgentExecution{StartedAt: projectionAt(3), SupervisorPID: 123, ChildPID: 456, Process: stopped},
		Report:    &work.ReviewReport{Findings: []work.Finding{{Classification: work.FindingBlocking, Title: "second finding", Description: "Interrupted audit report"}}},
	}
	w.Phases = append(w.Phases, &work.ReviewPhase{StartedAt: projectionAt(1), Scope: projectionScope(1), Steps: []work.ReviewStep{first, second}})

	view, err := taskstate.Project(history)

	require.NoError(t, err)
	require.Len(t, view.Reviews, 1)
	r := view.Reviews[0]
	assert.Equal(t, taskstate.ReviewStatusFailed, r.Status)
	assert.Equal(t, &stopped.At, r.FinishedAt)
	require.Len(t, r.Steps, 2)
	execution := r.Steps[1].Execution
	require.NotNil(t, execution)
	assert.Equal(t, 123, execution.SupervisorPID)
	assert.Equal(t, 456, execution.ChildPID)
	assert.Equal(t, taskstate.RunStatusInterrupted, execution.Status)
	assert.Equal(t, stopped, execution.Process)
	assert.Equal(t, &stopped.At, execution.FinishedAt)
	assert.Equal(t, stopped.Reason, execution.InterruptionReason)
	assert.Equal(t, stopped.Trigger, execution.InterruptionTrigger)
	require.Len(t, r.Findings, 2)
	assert.Equal(t, "first finding", r.Findings[0].Title)
	assert.Equal(t, "second finding", r.Findings[1].Title)
	assert.False(t, taskstate.AuditOnlyReviewFinding(r, r.Findings[0]))
	assert.True(t, taskstate.AuditOnlyReviewFinding(r, r.Findings[1]))
	assert.Equal(t, []int{0}, taskstate.UntargetedBlockingFindingIndexes(r))
	assertInterruptionEvent(t, view, taskstate.EventReviewInterrupted, work.AttemptRef{RepositoryID: "repo", TaskID: "task", Phase: 2, Step: new(1)}, stopped)
}

func assertInterruptionEvent(t *testing.T, view taskstate.TaskState, kind taskstate.EventType, owner work.AttemptRef, stopped *work.InterruptedProcess) {
	t.Helper()
	var events []taskstate.Event
	for _, event := range view.Events {
		if event.Type == kind {
			events = append(events, event)
		}
	}
	require.Len(t, events, 1)
	assert.Equal(t, owner, events[0].Address)
	assert.Equal(t, stopped.At, events[0].At)
	assert.Equal(t, stopped.Reason, events[0].InterruptionReason)
	assert.Equal(t, stopped.Trigger, events[0].InterruptionTrigger)
}
