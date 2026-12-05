package review_test

import (
	"context"
	"errors"
	"testing"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewContinuationReceiptFailurePreservesTheStartedContractAndAssessment(t *testing.T) {
	paths, current, owner := manualSubmissionFixture(t)
	require.NoError(t, testutil.WriteConfigYAML(paths, review.ConfigFile, map[string]any{"reviews": map[string]any{"pipelines": map[string]any{
		"quality": map[string]any{"steps": []map[string]any{
			{"kind": "agent_review", "name": "changed-earlier", "agent": "missing-earlier-profile"},
			{"kind": "manual", "name": "assessment"},
			{"kind": "manual", "name": "new-later"},
		}},
	}}}))
	injected := errors.New("contract receipt unavailable")
	store := &manualSaveStore{Store: workstate.NewStore(paths), failure: injected}
	runner := phaseexec.Runner{Paths: paths, Store: store, RepositoryID: "repo", TaskID: "task"}
	ctx := context.Background()
	initial, err := runner.Load(ctx)
	require.NoError(t, err)
	continueReview := func() error {
		op := review.Continue(paths, owner, nil, func(review.AdmissionMode) error { return nil }, func(review.AdmissionMode) {})
		var err error
		current, err = runner.Execute(ctx, current, op)
		return err
	}

	require.ErrorIs(t, continueReview(), injected)
	assert.Equal(t, 1, store.saves)
	assert.Equal(t, work.State{}, current)
	afterFailure, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, initial, afterFailure, "no partial forward contract or assessment edits survive a failed save")

	store.failure = nil
	current = afterFailure
	require.NoError(t, continueReview())
	assert.Equal(t, 2, store.saves, "retry records only the new forward contract")
	assert.Equal(t, initial.Version+1, current.Version)
	w := current.ActiveWorkflow()
	require.Len(t, w.ReviewContracts, 2)
	assert.Equal(t, initial.ActiveWorkflow().ReviewContracts[0], w.ReviewContracts[0])
	assert.Equal(t, work.ReviewContract{PipelineKey: "quality", Slots: []work.ReviewSlot{{Kind: work.ReviewManual, ConfigKey: "prior"}, {Kind: work.ReviewManual, ConfigKey: "assessment"}, {Kind: work.ReviewManual, ConfigKey: "new-later"}}}, w.ReviewContracts[1])
	p := w.LastPhase().(*work.ReviewPhase)
	prior := initial.ActiveWorkflow().LastPhase().(*work.ReviewPhase)
	assert.Equal(t, 1, p.Contract)
	assert.Equal(t, prior.Scope, p.Scope)
	assert.Equal(t, prior.StartedAt, p.StartedAt)
	assert.Equal(t, prior.Steps, p.Steps)
	after, err := store.Load("repo", "task")
	require.NoError(t, err)
	assert.Equal(t, current, after)
}
