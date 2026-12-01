package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
)

// taskShowHistoryEvent is a public milestone, not a serialized work occurrence.
type taskShowHistoryEvent struct {
	At                  time.Time              `json:"at"`
	Kind                string                 `json:"kind"`
	Summary             string                 `json:"summary"`
	WorkflowIndex       int                    `json:"workflow_index"`
	Attempt             int                    `json:"attempt,omitempty"`
	Outcome             string                 `json:"outcome,omitempty"`
	Branch              string                 `json:"branch,omitempty"`
	Directory           string                 `json:"directory,omitempty"`
	Commit              string                 `json:"commit,omitempty"`
	PRURL               string                 `json:"pr_url,omitempty"`
	PRState             string                 `json:"pr_state,omitempty"`
	PushTarget          string                 `json:"push_target,omitempty"`
	Reason              string                 `json:"reason,omitempty"`
	InterruptionTrigger string                 `json:"interruption_trigger,omitempty"`
	Launch              *taskShowHistoryLaunch `json:"launch,omitempty"`
	BranchSync          *taskShowHistorySync   `json:"branch_sync,omitempty"`
	FindingNumber       int                    `json:"finding_number,omitempty"`
	ReviewStep          int                    `json:"review_step,omitempty"`
	FollowUpTaskID      string                 `json:"follow_up_task_id,omitempty"`
	BudgetExhausted     bool                   `json:"budget_exhausted,omitempty"`
	DecisionInterrupted bool                   `json:"decision_interrupted,omitempty"`
}

type taskShowHistoryLaunch struct {
	Mode             taskstate.AgentLaunchMode `json:"mode"`
	SourceRunAttempt int                       `json:"source_run_attempt,omitempty"`
	SourceSessionID  string                    `json:"source_session_id,omitempty"`
	FallbackReason   string                    `json:"fallback_reason,omitempty"`
}

type taskShowHistorySync struct {
	WorkflowIndex int    `json:"workflow_index"`
	PhaseIndex    int    `json:"phase_index"`
	SyncIndex     int    `json:"sync_index"`
	LocalHead     string `json:"local_head,omitempty"`
	RemoteHead    string `json:"remote_head,omitempty"`
	MergeSource   string `json:"merge_source,omitempty"`
}

func taskShowHistory(state taskstate.TaskState) []taskShowHistoryEvent {
	history := make([]taskShowHistoryEvent, 0, len(state.Events)+len(state.Reviews)*2)
	for _, event := range state.Events {
		history = append(history, taskShowEventFor(event, state.Runs))
	}
	for _, review := range state.Reviews {
		history = appendReviewHistory(history, review)
	}
	slices.SortStableFunc(history, func(a, b taskShowHistoryEvent) int { return a.At.Compare(b.At) })
	return history
}

func taskShowEventFor(event taskstate.Event, runs []taskstate.RunAttempt) taskShowHistoryEvent {
	entry := taskShowHistoryEvent{
		At: event.At.UTC(), Kind: string(event.Type), Summary: event.DisplayName(), WorkflowIndex: event.Address.Workflow,
		Attempt: event.Attempt, Outcome: string(event.Status), Branch: event.Branch, Directory: event.Worktree,
		Commit: event.Commit, PRURL: event.PRURL, PRState: event.ObservedPRState, PushTarget: event.PushTarget,
		Reason: firstNonEmpty(event.InterruptionReason, event.CloseReason, event.Error), InterruptionTrigger: event.InterruptionTrigger,
	}
	if event.Address.BranchSync != nil {
		entry.BranchSync = &taskShowHistorySync{WorkflowIndex: event.Address.Workflow, PhaseIndex: event.Address.Phase, SyncIndex: *event.Address.BranchSync}
	}
	switch event.Type {
	case taskstate.EventBranchSyncStarted:
		if sync := entry.BranchSync; sync != nil {
			checkpoint := event.Checkpoint
			sync.LocalHead, sync.RemoteHead, sync.MergeSource = checkpoint.LocalHead, checkpoint.RemoteHead, checkpoint.MergeSource
			entry.Summary += fmt.Sprintf(": local %s; remote %s; merge source %s", sync.LocalHead, sync.RemoteHead, sync.MergeSource)
		}
	case taskstate.EventBranchSyncCommitted, taskstate.EventBranchSyncPushed, taskstate.EventBranchSyncRolledBack:
		if sync := entry.BranchSync; sync != nil {
			entry.Summary = fmt.Sprintf("%s: %s at %s (workflow %d, phase %d, sync %d)", entry.Summary, entry.Branch, entry.Commit, sync.WorkflowIndex, sync.PhaseIndex, sync.SyncIndex)
		}
	case taskstate.EventRunInterrupted:
		entry.Summary = fmt.Sprintf("Run attempt %d interrupted (%s via %s)", event.Attempt, event.InterruptionReason, event.InterruptionTrigger)
	case taskstate.EventRunStarted:
		projectTaskShowLaunch(&entry, event, runs)
	}
	return entry
}

func projectTaskShowLaunch(entry *taskShowHistoryEvent, event taskstate.Event, runs []taskstate.RunAttempt) {
	for _, run := range runs {
		if !run.Address.Equal(event.Address) || run.Attempt != event.Attempt || run.Execution.Launch == nil {
			continue
		}
		launch := run.Execution.Launch
		entry.Launch = &taskShowHistoryLaunch{Mode: launch.Mode, SourceRunAttempt: launch.SourceRunAttempt, FallbackReason: strings.TrimSpace(launch.FallbackReason)}
		entry.Summary = fmt.Sprintf("Run attempt %d started (%s)", run.Attempt, launch.Mode)
		if launch.Mode == taskstate.AgentLaunchResumed && launch.SourceSession != nil {
			entry.Launch.SourceSessionID = launch.SourceSession.ID
			entry.Summary += fmt.Sprintf(" from run attempt %d session %s", launch.SourceRunAttempt, formatTaskStatsField(launch.SourceSession.ID))
		} else if entry.Launch.FallbackReason != "" {
			entry.Summary += "; resume fallback: " + entry.Launch.FallbackReason
		}
		return
	}
}

func appendReviewHistory(history []taskShowHistoryEvent, review taskstate.ReviewAttempt) []taskShowHistoryEvent {
	if !review.StartedAt.IsZero() {
		history = append(history, taskShowHistoryEvent{
			At: review.StartedAt.UTC(), Kind: "review_started", WorkflowIndex: review.Address.Workflow, Attempt: review.Attempt,
			Summary: fmt.Sprintf("Review attempt %d started", review.Attempt),
		})
	}
	history = appendReviewFollowUpHistory(history, review)
	if review.Status == taskstate.ReviewStatusRunning || review.FinishedAt == nil || review.FinishedAt.IsZero() {
		return history
	}
	summary := fmt.Sprintf("Review attempt %d %s", review.Attempt, review.Status)
	if review.AutonomousBudgetExhausted {
		summary += " (autonomous review budget exhausted)"
	}
	if review.AutomatedBlockerDecisionInterrupted {
		summary += " (automated blocker decision interrupted)"
	}
	return append(history, taskShowHistoryEvent{
		At: review.FinishedAt.UTC(), Kind: "review_finished", WorkflowIndex: review.Address.Workflow, Attempt: review.Attempt,
		Outcome: string(review.Status), Summary: summary,
		BudgetExhausted: review.AutonomousBudgetExhausted, DecisionInterrupted: review.AutomatedBlockerDecisionInterrupted,
	})
}

func appendReviewFollowUpHistory(history []taskShowHistoryEvent, review taskstate.ReviewAttempt) []taskShowHistoryEvent {
	for _, entry := range reviewReadFindingEntries(review) {
		receipt := entry.createdTask()
		if receipt == nil || receipt.RecordedAt == nil {
			continue
		}
		origin := fmt.Sprintf("finding %d", receipt.Finding)
		if receipt.Finding == 0 {
			origin = fmt.Sprintf("audit-only report in step %d", receipt.Step)
		}
		history = append(history, taskShowHistoryEvent{
			At: *receipt.RecordedAt, Kind: "review_follow_up_created", WorkflowIndex: review.Address.Workflow, Attempt: review.Attempt,
			FindingNumber: receipt.Finding, ReviewStep: receipt.Step, FollowUpTaskID: receipt.TaskID,
			Summary: fmt.Sprintf("Review attempt %d %s (workflow %d) created follow-up task %s", review.Attempt, origin, review.Address.Workflow+1, receipt.TaskID),
		})
	}
	return history
}

func renderTaskShowHistory(output io.Writer, history []taskShowHistoryEvent) error {
	if _, err := fmt.Fprintln(output, "History:"); err != nil {
		return err
	}
	if len(history) == 0 {
		_, err := fmt.Fprintln(output, "  - No recorded events.")
		return err
	}
	for _, event := range history {
		if _, err := fmt.Fprintf(output, "  %s %s\n", event.At.Format(time.RFC3339), event.Summary); err != nil {
			return err
		}
	}
	return nil
}
