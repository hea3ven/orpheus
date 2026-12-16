package delivery_test

import (
	"context"
	"maps"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const revisionFixtureDir = "/fixture/task"

type publicationInputCommands struct {
	*testutil.RevisionCommands
	base, patch string
	checkpoint  string
}

func (g publicationInputCommands) MergeBase(context.Context, string, string, string) (string, error) {
	return g.base, nil
}

func (g publicationInputCommands) PublicationDiff(context.Context, string, string, string) (string, error) {
	return g.patch, nil
}

func (g publicationInputCommands) Contains(_ context.Context, _, tip, base string) (bool, error) {
	return tip == g.Head.Commit && base == g.checkpoint, nil
}

func TestPublicationInputRetainsObservedTipAndDescribesItsReviewGap(t *testing.T) {
	original, changed, ancestor := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	reviewedTree, changedTree := strings.Repeat("d", 40), strings.Repeat("e", 40)
	const reviewedRef = "refs/orpheus/reviewed"
	const inputRef = "refs/orpheus/publication"
	reviewed := revisions.Record{Commit: original, Tree: reviewedTree, RetainedRef: reviewedRef}
	for _, tc := range []struct {
		name, tip, tree, base, patch, relationship, changes string
	}{
		{"unchanged", original, reviewedTree, "", "", "reviewed", ""},
		{"added", changed, changedTree, original, "operator patch", "additional commits after review", "operator patch"},
		{"amended", changed, changedTree, ancestor, "replacement patch", "amended or rewritten history", "replacement patch"},
		{"identity-only amendment", changed, reviewedTree, ancestor, "", "amended or rewritten history", "No tree differences; commit identity changed."},
		{"unrelated", changed, changedTree, "", "unrelated patch", "unrelated history", "unrelated patch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := gitmeta.CheckoutIdentity{Commit: tc.tip, Ref: "refs/heads/task"}
			g := &testutil.RevisionCommands{Head: head, Refs: map[string]string{reviewedRef: original}, Trees: map[string]string{original: reviewedTree, changed: tc.tree}}
			ops := publicationInputCommands{RevisionCommands: g, base: tc.base, patch: tc.patch}
			req := delivery.PublicationInputRequest{Directory: revisionFixtureDir, Branch: "task", Ref: inputRef, Reviewed: reviewed}
			want := reviewed
			refs := maps.Clone(g.Refs)
			if tc.tip != original {
				want = revisions.Record{Commit: tc.tip, Tree: tc.tree, RetainedRef: inputRef + "/" + tc.tip}
				refs[want.RetainedRef] = tc.tip
			}

			for range 2 {
				selected, err := delivery.ObservePublicationInput(t.Context(), ops, req)
				require.NoError(t, err)
				assert.Equal(t, delivery.PublicationInputObservation{Revision: want, Relationship: tc.relationship, Changes: tc.changes}, selected)
				assert.Equal(t, refs, g.Refs)
				assert.Equal(t, head, g.Head)
			}

			g.Dirty = true
			g.Head.Commit = ancestor
			_, err := delivery.ObservePublicationInput(t.Context(), ops, req)
			require.ErrorContains(t, err, "uncommitted changes")
			assert.Equal(t, refs, g.Refs, "a dirty checkout must not retain a different tip")
			assert.Equal(t, ancestor, g.Head.Commit)
		})
	}
}

func TestPublicationInputRecoveryRequiresTheAcceptedTaskTipAndVerifiedDelivery(t *testing.T) {
	accepted, destination, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	const reviewedRef = "refs/orpheus/reviewed"
	const deliveryRef = "refs/orpheus/publication/delivery"
	reviewed := revisions.Record{Commit: accepted, Tree: strings.Repeat("d", 40), RetainedRef: reviewedRef}
	heads := gitmeta.CheckoutIdentity{Commit: accepted, Ref: "refs/heads/main"}
	g := &testutil.RevisionCommands{Head: heads, Refs: map[string]string{reviewedRef: accepted, "refs/heads/task": accepted}, Trees: map[string]string{accepted: reviewed.Tree}}
	ops := publicationInputCommands{RevisionCommands: g, checkpoint: destination}
	req := delivery.PublicationInputRequest{Directory: revisionFixtureDir, Branch: "task", Destination: "main", Ref: "refs/orpheus/publication", Reviewed: reviewed}

	_, err := delivery.ObservePublicationInput(t.Context(), ops, req)
	require.ErrorContains(t, err, "requires HEAD attached to owned task branch")
	req.Accepted, req.AcceptedDestination, req.DeliveryRef = &reviewed, destination, deliveryRef
	pending, err := delivery.ObservePublicationInput(t.Context(), ops, req)
	require.NoError(t, err)
	assert.False(t, pending.Recovering, "the accepted task tip is not evidence of delivery")
	g.Refs[deliveryRef] = other
	_, err = delivery.ObservePublicationInput(t.Context(), ops, req)
	require.ErrorContains(t, err, "differs from the synchronized task commit")
	g.Refs[deliveryRef] = accepted
	observed, err := delivery.ObservePublicationInput(t.Context(), ops, req)
	require.NoError(t, err)
	assert.Equal(t, delivery.PublicationInputObservation{Recovering: true, Revision: reviewed, Relationship: "reviewed"}, observed)
	g.Refs["refs/heads/task"] = other
	_, err = delivery.ObservePublicationInput(t.Context(), ops, req)
	require.ErrorContains(t, err, "requires HEAD attached to owned task branch")
	assert.Equal(t, heads, g.Head)
}
