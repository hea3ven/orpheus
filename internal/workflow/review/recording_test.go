package review_test

import (
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewerChildPIDPreservesIndependentThreadWrite(t *testing.T) {
	paths, err := state.NewPaths(filepath.Join(testutil.CanonicalTempDir(t), "config"), filepath.Join(testutil.CanonicalTempDir(t), "data"))
	require.NoError(t, err)
	store := workfixture.NewStore(paths)
	snapshot := testutil.ReviewableWork("review-eval", "eval-1", "/fixture/work", "task-branch")
	_, err = workstate.NewStore(paths).Save(snapshot, 0)
	require.NoError(t, err)
	attempt, err := store.SeedReview("review-eval", "eval-1", review.Reservation{Pipeline: "evaluation", Contract: work.ReviewContract{PipelineKey: "evaluation", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "ai-review"}}}, Scope: work.ReviewScope{Requirements: "Fixture task requirements", Destination: &work.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}, Output: work.OutputRef{Phase: 1}}})
	require.NoError(t, err)
	execution := taskstate.AgentExecution{Purpose: taskstate.AgentExecutionPurposeReview, Status: taskstate.RunStatusRunning, Agent: "reviewer", StartedAt: attempt.StartedAt, SupervisorPID: 10}
	startedReview, err := store.ObserveStep("review-eval", "eval-1", attempt.Attempt, review.StepObservation{Address: attempt.Address, Kind: taskstate.ReviewStepKindAgentReview, Name: "ai-review", Execution: &execution})
	require.NoError(t, err)
	actor := startedReview.Steps[len(startedReview.Steps)-1].Address
	workflows := workstate.NewStore(paths)
	parent, err := workflows.Acquire(t.Context(), "review-eval", "eval-1", "task run")
	require.NoError(t, err)
	recorder := phaseexec.Runner{Paths: paths, Store: parent, RepositoryID: "review-eval", TaskID: "eval-1"}
	require.NoError(t, review.RecordChildPID(recorder, actor, 4242))
	require.NoError(t, parent.Close())

	child, err := workflows.Acquire(t.Context(), "review-eval", "eval-1", "agent thread open")
	require.NoError(t, err)
	writer := recorder
	writer.Store = child
	var thread string
	_, err = writer.CommitHeld(t.Context(), review.AgentThreadChange(actor, review.ThreadOpen, "", "Immediate\n\nMultiline comment", &thread))
	require.NoError(t, err)
	require.NoError(t, child.Close())
	require.NoError(t, parent.Resume())
	defer func() { require.NoError(t, parent.Close()) }()
	loaded, err := store.Load("review-eval", "eval-1")
	require.NoError(t, err)
	latest, ok := taskstate.LatestReview(loaded)
	require.True(t, ok)
	assert.Equal(t, 4242, latest.Steps[0].Execution.ChildPID)
	threads := loaded.Work.ActiveWorkflow().Threads
	require.Len(t, threads, 1)
	assert.Equal(t, "Immediate\n\nMultiline comment", threads[0].Comments[0].Body)
	assert.Equal(t, work.ThreadActor{Phase: 2, Step: new(0)}, threads[0].Comments[0].By)

	// The same reporter loses write authority once recovery records the interruption.
	interrupted, err := recorder.Commit(t.Context(), review.InterruptionChange(actor, "supervisor_and_child_pids_absent", "doctor_fix"))
	require.NoError(t, err)
	_, err = recorder.Commit(t.Context(), review.AgentThreadChange(actor, review.ThreadReply, "T-01", "After recovery", &thread))
	require.ErrorContains(t, err, "does not own the active last work")
	after, err := workflows.Load("review-eval", "eval-1")
	require.NoError(t, err)
	assert.Equal(t, interrupted, after)
	assert.Equal(t, "Immediate\n\nMultiline comment", interrupted.ActiveWorkflow().Threads[0].Comments[0].Body)
}
