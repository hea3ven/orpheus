package workflow

import (
	"context"
	"testing"

	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublicationFlowReplacementRequiresValidIntentAndPreservesReviewedEvidence(t *testing.T) {
	snapshot, err := testutil.DeliveredPRWork("alpha", "op-review", "/fixture/task", "orpheus/op-review", "https://example.test/pr/1")
	require.NoError(t, err)
	snapshot.Workflows[0].Phases = snapshot.Workflows[0].Phases[:4]
	p := snapshot.Workflows[0].Phases[3].(*work.PublicationPhase)
	testutil.UseNativeOutput(&snapshot)
	p.Input.Code.CodeIdentity = work.CodeIdentity{Commit: testutil.OutputCommit, Tree: testutil.OutputTree}
	p.Consent, p.Delivery = nil, nil
	snapshot.Workflows[0].Phases[2].(*work.ReviewPhase).Scope.Requirements = "Task intent\n\n\n\n"
	controller, store, _ := interactionController(t, snapshot)
	original, err := controller.Inspect(context.Background(), "op-review")
	require.NoError(t, err)
	require.NotNil(t, original.Pending)
	before, err := store.Load("alpha", "op-review")
	require.NoError(t, err)
	proposal := delivery.FlowAnswer{Flow: "direct-merge"}
	for _, invalid := range []struct {
		name    string
		change  func(*delivery.FlowAnswer)
		message string
	}{
		{"unknown flow", func(p *delivery.FlowAnswer) { p.Flow = "other" }, "integration_flow"},
		{"missing flow", func(p *delivery.FlowAnswer) { p.Flow = "" }, "explicit flow"},
		{"draft on direct merge", func(p *delivery.FlowAnswer) { p.PRDraft = new(true) }, "only to pull-request"},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			bad := proposal
			invalid.change(&bad)
			_, err := controller.Respond(context.Background(), original.Pending.ID, bad)
			require.ErrorContains(t, err, invalid.message)
			preserved, err := store.Load("alpha", "op-review")
			require.NoError(t, err)
			assert.Equal(t, before, preserved)
		})
	}
	changed, err := controller.Respond(context.Background(), original.Pending.ID, proposal)
	require.NoError(t, err)
	require.NotNil(t, changed.Pending)
	assert.NotEqual(t, original.Pending.ID.Owner, changed.Pending.ID.Owner)
	assert.Equal(t, original.Revision, changed.Revision)
	assert.Equal(t, original.Publication.Review, changed.Publication.Review)
	assert.Equal(t, original.PublicationContent, changed.PublicationContent)
	assert.False(t, changed.Publication.Consented)
	identical, err := controller.Respond(context.Background(), changed.Pending.ID, proposal)
	require.NoError(t, err)
	assert.Equal(t, changed.Pending.ID, identical.Pending.ID)
	_, err = controller.Respond(context.Background(), original.Pending.ID, delivery.ConsentAnswer{Evidence: "Stale grant"})
	require.ErrorIs(t, err, phaseexec.ErrStaleInput)
	retained, err := store.Load("alpha", "op-review")
	require.NoError(t, err)
	assert.Equal(t, before.Workflows[0].Phases[3], retained.Workflows[0].Phases[3], "replaced intent remains immutable history")
}
