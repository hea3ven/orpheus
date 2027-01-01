//go:build workflow

package cli_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func anOpenTask(id string) taskmodel.Task {
	return taskmodel.Task{
		ID:        id,
		Title:     "Task " + id,
		Status:    taskmodel.StatusOpen,
		IssueType: taskmodel.IssueTypeTask,
	}
}

func anInProgressTask(id string) taskmodel.Task {
	item := anOpenTask(id)
	item.Status = taskmodel.StatusInProgress
	return item
}

func anInProgressEpic(id string) taskmodel.Task {
	item := anInProgressTask(id)
	item.IssueType = taskmodel.IssueTypeEpic
	return item
}

func anOpenChildTask(id, parentID string) taskmodel.Task {
	item := anOpenTask(id)
	item.Relations.ParentID = parentID
	return item
}

func aCompletion() implementation.CompleteOptions {
	return implementation.CompleteOptions{
		CommitSubject:        "feat: add search filters",
		CommitBody:           "Filter search results by repository.",
		PRDescription:        "## Search filters\n\nUsers can limit results to one repository.",
		TechnicalExplanation: "Apply the repository filter before paginating results.",
	}
}

func aRepairCompletion() implementation.CompleteOptions {
	return implementation.CompleteOptions{
		CommitSubject:        "fix: handle missing repositories",
		CommitBody:           "Return an empty result for unknown repositories.",
		TechnicalExplanation: "Validate the repository before querying.",
	}
}

func aBlockingFinding() taskstate.ReviewFinding {
	return taskstate.ReviewFinding{
		Type:            taskstate.FindingTypeBlocking,
		Step:            "correctness",
		Title:           "Handle unknown repositories",
		Description:     "An unknown repository must return an empty result.",
		SuggestedAction: "Return an empty result for unknown repositories.",
	}
}

func (f *taskWorkflowFixture) withFailingAgent(err error) {
	f.t.Helper()
	f.configureImplementer("recorder", agent.Profile{Command: "unused-agent"})
	f.agent.outcomes = []semanticAgentOutcome{{err: err}}
}

func (f *taskWorkflowFixture) withAgentExitingWithoutCompletion(launches int) {
	f.t.Helper()
	f.configureImplementer("recorder", agent.Profile{Command: "unused-agent"})
	f.agent.outcomes = make([]semanticAgentOutcome, launches)
	for i := range f.agent.outcomes {
		f.agent.outcomes[i].exitWithoutCompletion = true
	}
}

func (f *taskWorkflowFixture) withAbsentProcesses(pids ...int) {
	f.t.Helper()
	f.options.Dependencies.ProcessProbe = func(pid int) (agentexec.ProcessLiveness, error) {
		f.probedPIDs[pid]++
		if !slices.Contains(pids, pid) {
			return agentexec.ProcessUnknown, fmt.Errorf("unexpected process probe for PID %d", pid)
		}
		return agentexec.ProcessAbsent, nil
	}
}

type pidCheckpointFailure struct {
	pid            int
	launches       int
	returned       bool
	observedExitAt time.Time
}

func (f *taskWorkflowFixture) withPIDCheckpointFailure(taskID string, fault error) *pidCheckpointFailure {
	f.t.Helper()
	return f.withPIDCheckpointFailureOutput(taskID, fault, "", "")
}

func (f *taskWorkflowFixture) withPIDCheckpointFailureOutput(taskID string, fault error, stdout, stderr string) *pidCheckpointFailure {
	f.t.Helper()
	f.rejectWorkWrite(taskID, fault, isRunningPIDCheckpointWrite)
	failure := &pidCheckpointFailure{pid: 6666}
	f.options.Dependencies.AgentLauncher = progressTestLauncherFunc(func(_ context.Context, _ agentexec.Command, opts agentexec.LaunchOptions) error {
		failure.launches++
		defer func() { failure.returned = true }()
		require.NotNil(f.t, opts.OnStart)
		err := opts.OnStart(failure.pid)
		require.ErrorIs(f.t, err, fault)
		f.assertTaskOwnershipHeld(taskID)
		if stdout != "" {
			_, _ = fmt.Fprint(opts.Stdout, stdout)
		}
		if stderr != "" {
			_, _ = fmt.Fprint(opts.Stderr, stderr)
		}
		require.NotNil(f.t, opts.OnExit)
		failure.observedExitAt = time.Now().UTC()
		opts.OnExit(agentexec.ProcessExit{PID: failure.pid, Code: -1, At: failure.observedExitAt})
		return err
	})
	return failure
}

func (f *taskWorkflowFixture) assertTaskOwnershipHeld(taskID string) {
	f.t.Helper()
	_, _, err := f.executeContended("task", "edit", taskID, "--title", "must stay locked while terminating")
	var busy *state.LockAcquisitionError
	require.ErrorAs(f.t, err, &busy, "PID checkpoint failure must not release task ownership")
}

func isRunningPIDCheckpointWrite(w *work.Workflow) bool {
	exec := latestAgentExecution(w)
	if exec == nil {
		return false
	}
	_, stillRunning := exec.Process.(*work.RunningProcess)
	return stillRunning && exec.ChildPID > 0
}

func latestAgentExecution(w *work.Workflow) *work.AgentExecution {
	switch p := w.LastPhase().(type) {
	case *work.ImplementationPhase:
		return &p.Execution
	case *work.ReviewPhase:
		if len(p.Steps) == 0 {
			return nil
		}
		step, ok := p.Steps[len(p.Steps)-1].(*work.AgentReviewStep)
		if !ok {
			return nil
		}
		return &step.Execution
	case *work.PublicationPhase:
		sync := p.LatestSync()
		if sync == nil {
			return nil
		}
		return sync.Execution
	case *work.ExternalReviewPhase:
		if len(p.BranchSyncs) == 0 {
			return nil
		}
		sync := p.BranchSyncs[len(p.BranchSyncs)-1]
		if sync.ConflictResolution == nil {
			return nil
		}
		return &sync.ConflictResolution.Execution
	default:
		return nil
	}
}

func (f *taskWorkflowFixture) onlyAgentLaunch() semanticAgentLaunch {
	f.t.Helper()
	require.Len(f.t, f.agent.launches, 1, "agent launches")
	return f.agent.launches[0]
}

func assertCompletionRecorded(t *testing.T, want implementation.CompleteOptions, got *taskstate.Completion) {
	t.Helper()
	require.NotNil(t, got, "recorded completion")
	assert.Equal(t, want.CommitSubject, got.CommitSubject)
	assert.Equal(t, want.CommitBody, got.CommitBody)
	assert.Equal(t, want.TechnicalExplanation, got.TechnicalExplanation)
	assert.False(t, got.CompletedAt.IsZero(), "completion timestamp")
}

func assertWaitingForManualReview(t *testing.T, localState taskstate.TaskState) {
	t.Helper()
	latest, ok := taskstate.LatestReview(localState)
	require.True(t, ok, "review for %s", localState.TaskID)
	assert.Equal(t, taskstate.ReviewStatusWaitingForManual, latest.Status)
	assert.Equal(t, "local-review", latest.Step)
}

func assertTaskNotPublished(t *testing.T, localState taskstate.TaskState, item taskmodel.Task) {
	t.Helper()
	assert.Nil(t, localState.Finalization, "finalization for %s", item.ID)
	assert.False(t, item.OrpheusMetadata().HasPRURL, "PR metadata for %s", item.ID)
}

func assertEventTypes(t *testing.T, events []taskstate.Event, want ...taskstate.EventType) {
	t.Helper()
	got := make([]taskstate.EventType, len(events))
	for i, event := range events {
		got[i] = event.Type
	}
	assert.Equal(t, want, got, "event order")
}

func assertPersistedTaskTarget(t *testing.T, localState taskstate.TaskState, item taskmodel.Task, branch, worktree string) {
	t.Helper()
	assert.Equal(t, branch, localState.GitFacts.Branch)
	assert.Equal(t, worktree, localState.GitFacts.Worktree)
	assert.Equal(t, worktree, localState.WorkDirectory.Path)
	metadata := item.OrpheusMetadata()
	assert.Equal(t, branch, metadata.Branch)
	assert.Equal(t, worktree, metadata.Worktree)
}

func (f *taskWorkflowFixture) assertRepairContextContainsFinding(finding taskstate.ReviewFinding) {
	f.t.Helper()
	require.Len(f.t, f.agent.contexts, 2, "implementation and repair contexts")
	assert.Contains(f.t, f.agent.contexts[1], finding.Title)
}

func assertBootstrapPromptOmitsTaskDetails(t *testing.T, prompt, taskTitle string) {
	t.Helper()
	assert.Contains(t, prompt, "You are an agent dispatched by Orpheus.")
	assert.Contains(t, prompt, "Run `orpheus agent context` now")
	assert.Contains(t, prompt, "task instructions and execution contract")
	for _, hidden := range []string{taskTitle, "Task:", "Repository:", "Summary:", "Beads", "bd", "Supplemental instructions:"} {
		assert.NotContains(t, prompt, hidden)
	}
}

func aClosedTask(id string) taskmodel.Task {
	item := anOpenTask(id)
	item.Status = taskmodel.StatusClosed
	return item
}

func anOpenEpic(id string) taskmodel.Task {
	item := anOpenTask(id)
	item.IssueType = taskmodel.IssueTypeEpic
	return item
}

func extractPhaseHeadings(stderr string) []string {
	var headings []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "◆ ") {
			headings = append(headings, line)
		}
	}
	return headings
}

func extractStepHeadings(stderr string) []string {
	var headings []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "  ◇ ") {
			headings = append(headings, line)
		}
	}
	return headings
}
