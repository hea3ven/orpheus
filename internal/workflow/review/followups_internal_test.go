package review

import (
	"testing"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/stretchr/testify/require"
)

// Even if handed an older snapshot after creation, the phase cannot report
// that the original finding owns the new task. Normal CLI execution instead
// stops at the failed save and never selects this next operation.
func TestFollowUpCannotReportAnUncommittedReceipt(t *testing.T) {
	s := testutil.ReviewableWork("repo", "task", "/fixture/task", "main")
	w := s.ActiveWorkflow()
	at := w.Phases[1].(*work.ImplementationPhase).Execution.Process.(*work.ExitedProcess).At
	w.ReviewContracts = []work.ReviewContract{{PipelineKey: "manual", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "inspect"}}}}
	step := &work.ManualReviewStep{Decision: &work.ApprovedReview{At: at}, Findings: []work.Finding{{
		Title: "Separate work", Description: "Track separately", Classification: work.FindingSeparateTask,
		Proposal: &work.FollowUpProposal{Title: "Cleanup", Description: "Extract helper", AcceptanceCriteria: "Helper tested"},
	}}}
	w.Phases = append(w.Phases, &work.ReviewPhase{StartedAt: at, Steps: []work.ReviewStep{step}, Scope: work.ReviewScope{
		Requirements: "Task requirements", Output: work.OutputRef{Phase: 1}, Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "destination"},
	}})
	ref := work.FindingRef{Phase: 2, Step: 0, Finding: 0}
	phase := FollowUps{created: &followUpCreation{candidate: SeparateTaskCandidate{Finding: taskstate.ReviewFinding{Address: &ref}}, task: task.Task{ID: "created"}}}
	_, err := phase.Next(s, work.AttemptRef{RepositoryID: "repo", TaskID: "task", Phase: 2})
	require.ErrorContains(t, err, "receipt was not committed")
}
