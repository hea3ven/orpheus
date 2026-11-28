package git_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Input selection must not use any of the packaging or push effects.
type publicationDeliveryCommands interface {
	ResetSoft(context.Context, string, string) error
	CommitPublicationIndex(context.Context, string, string) error
	ReadPublicHead(context.Context, string, string) (string, error)
	PushNewPublicBranch(context.Context, string, string, string) error
	TrackPublicBranch(context.Context, string, string, string) error
}

type publicationInputCommands struct {
	publicationDeliveryCommands
	*observedRevisionCommands
	base, patch  string
	verifyResult func(destination string, source, result gitmeta.Revision) error
}

func (g publicationInputCommands) MergeBase(context.Context, string, string, string) (string, error) {
	return g.base, nil
}
func (g publicationInputCommands) PublicationDiff(context.Context, string, string, string) (string, error) {
	return g.patch, nil
}
func (g publicationInputCommands) VerifyDirectPublicationResult(_ context.Context, _, destination string, source, result gitmeta.Revision) error {
	return g.verifyResult(destination, source, result)
}

func TestPublicationInputRetainsObservedTipAndDescribesItsReviewGap(t *testing.T) {
	original, changed, ancestor := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	reviewedTree, changedTree := strings.Repeat("d", 40), strings.Repeat("e", 40)
	const reviewedRef = "refs/orpheus/reviewed"
	const inputRef = "refs/orpheus/publication"
	reviewed := gitmeta.Revision{Commit: original, Tree: reviewedTree, RetainedRef: reviewedRef}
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
			g := &observedRevisionCommands{head: head, refs: map[string]string{reviewedRef: original}, trees: map[string]string{original: reviewedTree, changed: tc.tree}}
			ops := gitmeta.NewPublicationOperations(publicationInputCommands{observedRevisionCommands: g, base: tc.base, patch: tc.patch})
			req := gitmeta.PublicationInputRequest{Directory: revisionFixtureDir, Branch: "task", Ref: inputRef, Reviewed: reviewed}
			want := reviewed
			refs := maps.Clone(g.refs)
			if tc.tip != original {
				want = gitmeta.Revision{Commit: tc.tip, Tree: tc.tree, RetainedRef: inputRef + "/" + tc.tip}
				refs[want.RetainedRef] = tc.tip
			}

			for range 2 {
				selected, err := ops.ObservePublicationInput(t.Context(), req)
				require.NoError(t, err)
				assert.Equal(t, gitmeta.PublicationInputObservation{Revision: want, Relationship: tc.relationship, Changes: tc.changes}, selected)
				assert.Equal(t, refs, g.refs)
				assert.Equal(t, head, g.head)
			}

			g.dirty = true
			g.head.Commit = ancestor
			_, err := ops.ObservePublicationInput(t.Context(), req)
			require.ErrorContains(t, err, "uncommitted changes")
			assert.Equal(t, refs, g.refs, "a dirty checkout must not retain a different tip")
			assert.Equal(t, ancestor, g.head.Commit)
		})
	}
}

func TestPublicationInputRecoveryRequiresTheAcceptedTaskTipAndVerifiedDelivery(t *testing.T) {
	accepted, destination, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	const reviewedRef = "refs/orpheus/reviewed"
	const deliveryRef = "refs/orpheus/publication/delivery"
	reviewed := gitmeta.Revision{Commit: accepted, Tree: strings.Repeat("d", 40), RetainedRef: reviewedRef}
	heads := gitmeta.CheckoutIdentity{Commit: accepted, Ref: "refs/heads/main"}
	g := &observedRevisionCommands{head: heads, refs: map[string]string{reviewedRef: accepted, "refs/heads/task": accepted}, trees: map[string]string{accepted: reviewed.Tree}}
	unverified := errors.New("native result differs from the synchronized task commit")
	ops := gitmeta.NewPublicationOperations(publicationInputCommands{observedRevisionCommands: g, verifyResult: func(checkpoint string, source, result gitmeta.Revision) error {
		assert.Equal(t, destination, checkpoint)
		assert.Equal(t, reviewed, source)
		if result.Commit != accepted || result.Tree != reviewed.Tree {
			return unverified
		}
		return nil
	}})
	req := gitmeta.PublicationInputRequest{Directory: revisionFixtureDir, Branch: "task", Destination: "main", Ref: "refs/orpheus/publication", Reviewed: reviewed}

	_, err := ops.ObservePublicationInput(t.Context(), req)
	require.ErrorContains(t, err, "requires HEAD attached to owned task branch")
	req.Accepted, req.AcceptedDestination, req.DeliveryRef = &reviewed, destination, deliveryRef
	pending, err := ops.ObservePublicationInput(t.Context(), req)
	require.NoError(t, err)
	assert.False(t, pending.Recovering, "the accepted task tip is not evidence of delivery")
	g.refs[deliveryRef] = other
	_, err = ops.ObservePublicationInput(t.Context(), req)
	require.ErrorIs(t, err, unverified)
	g.refs[deliveryRef] = accepted
	observed, err := ops.ObservePublicationInput(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, gitmeta.PublicationInputObservation{Recovering: true, Revision: reviewed, Relationship: "reviewed"}, observed)
	g.refs["refs/heads/task"] = other
	_, err = ops.ObservePublicationInput(t.Context(), req)
	require.ErrorContains(t, err, "requires HEAD attached to owned task branch")
	assert.Equal(t, heads, g.head)
}
