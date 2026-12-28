package review

import (
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAutonomousRepairStreakCountsCompletedLoopsSinceLastManualAssessment(t *testing.T) {
	for _, tc := range []struct {
		name       string
		assessment work.ManualAssessment
		newWork    bool
		wantStreak int
	}{
		{name: "duplicate review of one repair is not another loop", wantStreak: 3},
		{name: "abort does not reset a spent streak", assessment: &work.AbortedReview{At: repairHistoryTime(85), Reason: "Operator stopped"}, wantStreak: 4},
		{name: "approval resets a spent streak", assessment: &work.ApprovedReview{At: repairHistoryTime(85)}, wantStreak: 0},
		{name: "requested changes reset a spent streak", assessment: &work.RequestedChanges{At: repairHistoryTime(85), Targets: []work.FindingRef{{Phase: 10, Step: 0, Finding: 0}}}, wantStreak: 0},
		{name: "previous workflows do not spend this workflow's budget", newWork: true, wantStreak: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := testutil.ReviewableWork("repo", "task", "/fixture/repo", "orpheus/task")
			w := snapshot.ActiveWorkflow()
			w.ReviewContracts = []work.ReviewContract{
				{PipelineKey: "automated", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "reviewer"}}},
				{PipelineKey: "automated", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "reviewer"}, {Kind: work.ReviewManual, ConfigKey: "assessment", RepairAssessment: true}}},
			}
			blockedReview(w, 1, 10)
			loops := 3
			if tc.assessment != nil || tc.newWork {
				loops = 4
			}
			for i := 1; i <= loops; i++ {
				appendCompletedRepair(w, 20*i)
				blockedReview(w, len(w.Phases)-1, 20*i+5)
			}
			output := len(w.Phases) - 2
			switch {
			case tc.newWork:
				next := testutil.ReviewableWork("repo", "task", "/fixture/repo", "orpheus/task").Workflows[0]
				next.ReviewContracts = w.ReviewContracts[:1]
				blockedReview(&next, 1, 100)
				snapshot.Workflows = append(snapshot.Workflows, next)
			case tc.assessment != nil:
				last := w.LastPhase().(*work.ReviewPhase)
				last.Contract = 1
				last.Steps = append(last.Steps, &work.ManualReviewStep{Slot: 1, Decision: tc.assessment})
				if _, aborted := tc.assessment.(*work.AbortedReview); aborted {
					blockedReview(w, output, 100)
				}
			default:
				blockedReview(w, output, 100)
			}

			view, err := taskstate.Project(snapshot)
			require.NoError(t, err)
			assert.Equal(t, tc.wantStreak, autonomousRepairStreak(view))
		})
	}
}

func blockedReview(w *work.Workflow, output, second int) {
	w.Phases = append(w.Phases, &work.ReviewPhase{
		StartedAt: repairHistoryTime(second),
		Scope: work.ReviewScope{Requirements: "Check the change", Output: work.OutputRef{Phase: output},
			Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "destination"}},
		Steps: []work.ReviewStep{&work.AgentReviewStep{
			Execution: work.AgentExecution{StartedAt: repairHistoryTime(second), Process: &work.ExitedProcess{At: repairHistoryTime(second), Code: new(0)}},
			Report: &work.ReviewReport{Findings: []work.Finding{{
				Title: "Blocker", Description: "Repair required", Classification: work.FindingBlocking,
				Dispositions: []work.FindingDisposition{&work.RepairRequired{At: repairHistoryTime(second)}},
			}}},
		}},
	})
}

func appendCompletedRepair(w *work.Workflow, second int) {
	w.Phases = append(w.Phases, &work.ImplementationPhase{
		TargetFindings: []work.FindingRef{{Phase: len(w.Phases) - 1, Step: 0, Finding: 0}},
		Execution:      work.AgentExecution{StartedAt: repairHistoryTime(second), Process: &work.ExitedProcess{At: repairHistoryTime(second + 2), Code: new(0)}},
		Completion:     &work.Completion{CommitSubject: "fix: repair", CommitBody: "Repair the blocker", CompletedAt: repairHistoryTime(second + 1)},
		Input:          &work.OutputRef{Phase: 1},
		Output:         &work.ReusedOutput{Input: work.OutputRef{Phase: 1}},
	})
}

func repairHistoryTime(second int) time.Time {
	return time.Date(2026, 1, 1, 0, 0, second, 0, time.UTC)
}
