package taskstate_test

import (
	"github.com/hea3ven/orpheus/internal/workfixture"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	reviewphase "github.com/hea3ven/orpheus/internal/workflow/review"
	"path/filepath"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newPolicyStore(t *testing.T, initial work.State) (workfixture.Store, workstate.Store) {
	t.Helper()
	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config"), filepath.Join(root, "data"))
	require.NoError(t, err)
	raw := workstate.NewStore(paths)
	if initial.RepositoryID != "" {
		initial.Version = 0
		_, err = raw.Save(initial, 0)
		require.NoError(t, err)
	}
	at := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	return workfixture.NewStoreWithClock(paths, func() time.Time { at = at.Add(time.Second); return at }), raw
}

func TestReviewPolicyRetainsOpenThreadWithoutSelectingPublication(t *testing.T) {
	history := projectionHistory(t)
	history.Workflows[0].Phases = history.Workflows[0].Phases[:2]
	history.Workflows[0].ReviewContracts = nil
	store, raw := newPolicyStore(t, history)
	contract := work.ReviewContract{PipelineKey: "review", Slots: []work.ReviewSlot{{Kind: work.ReviewAgent, ConfigKey: "ai"}, {Kind: work.ReviewManual, ConfigKey: "approval"}}}
	attempt, err := store.SeedReview("repo", "task", reviewphase.Reservation{Pipeline: "review", Contract: contract, Scope: projectionScope(1)})
	require.NoError(t, err)
	execution := taskstate.AgentExecution{Agent: "reviewer", Harness: "pi", Command: "fixture-reviewer", StartedAt: attempt.StartedAt, Process: &work.RunningProcess{}}
	attempt, err = store.ObserveStep("repo", "task", attempt.Attempt, reviewphase.StepObservation{Address: attempt.Address, Kind: taskstate.ReviewStepKindAgentReview, Name: "ai", Execution: &execution, RequiresVerdict: true})
	require.NoError(t, err)
	actor := attempt.Steps[0].Address
	runner := phaseexec.Runner{Store: raw, RepositoryID: "repo", TaskID: "task"}
	var thread string
	_, err = runner.CommitHeld(t.Context(), reviewphase.AgentThreadChange(actor, reviewphase.ThreadOpen, "", "Optional improvement", &thread))
	require.NoError(t, err)
	_, err = runner.CommitHeld(t.Context(), reviewphase.VerdictChange(actor, work.VerdictApprove))
	require.NoError(t, err)
	exitAt := time.Now().UTC()
	_, err = runner.CommitHeld(t.Context(), reviewphase.ProcessChange(attempt.Attempt, "ai", reviewphase.ProcessObservation{Address: actor, Process: &work.ExitedProcess{At: exitAt, Code: new(0)}, CheckoutVerifiedAt: &exitAt}))
	require.NoError(t, err)
	pending, err := store.SeedManual(attempt.Address, "approval")
	require.NoError(t, err)
	_, err = store.SeedManualDecision(pending.Steps[1].Address, taskstate.ReviewStatusPassed)
	require.NoError(t, err)
	reviewedState, err := store.Load("repo", "task")
	require.NoError(t, err)
	phase := reviewedState.Work.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	assert.Equal(t, work.ReviewPassed, mustReviewOutcome(t, reviewedState.Work.ActiveWorkflow(), attempt.Address.Phase))
	assert.False(t, reviewedState.Work.ActiveWorkflow().Threads[0].Resolved())
	assert.Equal(t, "main", phase.Scope.Destination.Branch)
	assert.Equal(t, "destination", phase.Scope.Destination.Commit)
	assert.Len(t, reviewedState.Work.ActiveWorkflow().Phases, 3, "approval does not select or authorize publication")
	// Establish downstream history as fixture data: Delivery owns actual admission,
	// while this store contract refuses review callbacks after leaving their phase.
	snapshot, err := raw.Load("repo", "task")
	require.NoError(t, err)
	w := snapshot.ActiveWorkflow()
	output, err := w.Output(phase.Scope.Output)
	require.NoError(t, err)
	w.Phases = append(w.Phases, &work.PublicationPhase{Review: work.ReviewRef{Phase: attempt.Address.Phase}, Input: work.PublicationInput{Code: *output, Provenance: work.InputReviewed}, Destination: *phase.Scope.Destination, Comparison: work.PublicationComparison{Relationship: "reviewed"}, Target: &work.PullRequestTarget{}})
	_, err = raw.Save(snapshot, snapshot.Version)
	require.NoError(t, err)
	downstream, err := store.Load("repo", "task")
	require.NoError(t, err)
	_, err = runner.CommitHeld(t.Context(), reviewphase.AgentThreadChange(actor, reviewphase.ThreadReply, "T-01", "Late callback", &thread))
	require.Error(t, err)
	refused, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, downstream, refused)
}

func mustReviewOutcome(t *testing.T, w *work.Workflow, phase int) work.ReviewOutcome {
	t.Helper()
	outcome, err := w.ReviewOutcome(work.ReviewRef{Phase: phase})
	require.NoError(t, err)
	return outcome
}
