package revision_test

import (
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const revisionFixtureDir = "/fixture/task"

func TestRevisionVerificationDistinguishesRetentionFromCheckoutAdmission(t *testing.T) {
	commit, tree, later := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	const ref = "refs/orpheus/output"
	expected := gitmeta.CheckoutIdentity{Commit: commit, Ref: "refs/heads/task"}
	revision := revisions.Record{Commit: commit, Tree: tree, RetainedRef: ref}
	g := &testutil.RevisionCommands{Head: gitmeta.CheckoutIdentity{Commit: later, Ref: expected.Ref}, Refs: map[string]string{ref: commit}, Trees: map[string]string{commit: tree}}

	ctx := t.Context()

	require.NoError(t, revisions.VerifyRetainedRevision(ctx, g, revisionFixtureDir, revision))
	assert.ErrorIs(t, revisions.VerifyRevision(ctx, g, revisionFixtureDir, expected, revision), revisions.ErrCheckoutIdentityMismatch)
	wrong := revision
	wrong.Tree = later
	assert.ErrorContains(t, revisions.VerifyRetainedRevision(ctx, g, revisionFixtureDir, wrong), "tree differs")
	wrong = revision
	wrong.RetainedRef = expected.Ref
	assert.ErrorContains(t, revisions.VerifyRetainedRevision(ctx, g, revisionFixtureDir, wrong), "owned retention ref")
	g.Refs[ref] = later
	assert.ErrorContains(t, revisions.VerifyRetainedRevision(ctx, g, revisionFixtureDir, revision), "retention ref no longer identifies")
}
