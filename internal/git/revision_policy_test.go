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

const revisionFixtureDir = "/fixture/task"

// Observations only: policy about reuse, ownership and recovery stays in Git operations.
type observedRevisionCommands struct {
	gitmeta.RevisionCommands
	head           gitmeta.CheckoutIdentity
	refs, trees    map[string]string
	index          string
	dirty          bool
	operationError error
	entry          gitmeta.ReflogEntry
	parents        []string
}

func (g *observedRevisionCommands) DirectRef(_ context.Context, _, ref string) (string, error) {
	return g.refs[ref], nil
}
func (g *observedRevisionCommands) CreateRef(_ context.Context, _, ref, commit string) error {
	g.refs[ref] = commit
	return nil
}
func (g *observedRevisionCommands) CommitTree(_ context.Context, _, commit string) (string, error) {
	return g.trees[commit], nil
}
func (g *observedRevisionCommands) CheckoutIdentity(context.Context, string) (gitmeta.CheckoutIdentity, error) {
	return g.head, nil
}
func (g *observedRevisionCommands) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	return g.dirty, nil
}
func (*observedRevisionCommands) WorktreeRoot(_ context.Context, dir string) (string, error) {
	return dir, nil
}
func (*observedRevisionCommands) CheckRefFormat(context.Context, string, string) error { return nil }
func (g *observedRevisionCommands) CheckNoOperation(context.Context, string) error {
	return g.operationError
}
func (*observedRevisionCommands) StageAll(context.Context, string) error { return nil }
func (g *observedRevisionCommands) IndexTree(context.Context, string) (string, error) {
	return g.index, nil
}
func (g *observedRevisionCommands) CommitParents(context.Context, string, string) ([]string, error) {
	return g.parents, nil
}
func (g *observedRevisionCommands) LatestReflogEntry(context.Context, string, string) (gitmeta.ReflogEntry, error) {
	return g.entry, nil
}

func TestRevisionCaptureReusesAnUnchangedIndexAndKeepsTheRecordedOutput(t *testing.T) {
	commit, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	identity := gitmeta.CheckoutIdentity{Commit: commit, Ref: "refs/heads/task"}
	g := &observedRevisionCommands{head: identity, refs: map[string]string{}, trees: map[string]string{commit: tree}, index: tree}
	ops := gitmeta.NewRevisionOperations(g)
	req := gitmeta.RevisionCapture{Directory: revisionFixtureDir, Input: identity, Ref: "refs/orpheus/capture", Message: "Complete without further edits"}

	first, err := ops.CaptureRevision(t.Context(), req)

	require.NoError(t, err)
	assert.Equal(t, gitmeta.Revision{Commit: commit, Tree: tree, RetainedRef: req.Ref + "/output", Reused: true}, first)
	assert.Equal(t, map[string]string{req.Ref + "/input": commit, req.Ref + "/output": commit}, g.refs)
	g.head.Commit = strings.Repeat("c", 40)
	g.dirty = true
	retry, err := ops.CaptureRevision(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, first, retry, "a retry uses retained output, not later operator work")
}

func TestRevisionCaptureDoesNotAdoptUnknownOrUnfinishedWork(t *testing.T) {
	input, operator := strings.Repeat("a", 40), strings.Repeat("c", 40)
	const ref = "refs/orpheus/capture"
	wanted := gitmeta.CheckoutIdentity{Commit: input, Ref: "refs/heads/task"}
	unfinished := errors.New("native merge active")
	for _, tc := range []struct {
		name    string
		head    gitmeta.CheckoutIdentity
		opError error
		want    string
	}{
		{"ordinary operator commit with same subject", gitmeta.CheckoutIdentity{Commit: operator, Ref: wanted.Ref}, nil, "reflog does not identify this effort"},
		{"same input on another branch", gitmeta.CheckoutIdentity{Commit: input, Ref: "refs/heads/other"}, nil, "requires HEAD attached"},
		{"unfinished operation", wanted, unfinished, "native merge active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs := map[string]string{ref + "/input": input}
			g := &observedRevisionCommands{head: tc.head, refs: maps.Clone(refs), parents: []string{input}, entry: gitmeta.ReflogEntry{Commit: operator, Message: "commit: Complete task"}, operationError: tc.opError}
			ops := gitmeta.NewRevisionOperations(g)
			req := gitmeta.RevisionCapture{Directory: revisionFixtureDir, Input: wanted, Ref: ref, Message: "Complete task"}

			_, err := ops.CaptureRevision(t.Context(), req)

			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, refs, g.refs, "refusal must not bless the observed output")
			assert.Equal(t, tc.head, g.head)
		})
	}
}

func TestRevisionBaselineCanRetainExistingCommitDuringUnfinishedOperation(t *testing.T) {
	commit, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	const ref = "refs/orpheus/baseline"
	g := &observedRevisionCommands{
		head: gitmeta.CheckoutIdentity{Commit: commit, Ref: "refs/heads/task"},
		refs: map[string]string{}, trees: map[string]string{commit: tree},
		operationError: errors.New("native merge active"), dirty: true,
	}
	ops := gitmeta.NewRevisionOperations(g)

	saved, err := ops.PrepareBaseline(t.Context(), revisionFixtureDir, "task", ref, nil)

	require.NoError(t, err, "retaining an existing commit must not require a settled index")
	assert.Equal(t, gitmeta.Revision{Commit: commit, Tree: tree, RetainedRef: ref}, saved)
	assert.Equal(t, commit, g.refs[ref])
	verified, err := ops.PrepareBaseline(t.Context(), revisionFixtureDir, "task", ref, &saved)
	require.NoError(t, err)
	assert.Equal(t, saved, verified)
}

func TestRevisionVerificationDistinguishesRetentionFromCheckoutAdmission(t *testing.T) {
	commit, tree, later := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	const ref = "refs/orpheus/output"
	expected := gitmeta.CheckoutIdentity{Commit: commit, Ref: "refs/heads/task"}
	revision := gitmeta.Revision{Commit: commit, Tree: tree, RetainedRef: ref}
	g := &observedRevisionCommands{head: gitmeta.CheckoutIdentity{Commit: later, Ref: expected.Ref}, refs: map[string]string{ref: commit}, trees: map[string]string{commit: tree}}
	ops := gitmeta.NewRevisionOperations(g)
	ctx := t.Context()

	require.NoError(t, ops.VerifyRetainedRevision(ctx, revisionFixtureDir, revision))
	assert.ErrorIs(t, ops.VerifyRevision(ctx, revisionFixtureDir, expected, revision), gitmeta.ErrCheckoutIdentityMismatch)
	wrong := revision
	wrong.Tree = later
	assert.ErrorContains(t, ops.VerifyRetainedRevision(ctx, revisionFixtureDir, wrong), "tree differs")
	wrong = revision
	wrong.RetainedRef = expected.Ref
	assert.ErrorContains(t, ops.VerifyRetainedRevision(ctx, revisionFixtureDir, wrong), "owned retention ref")
	g.refs[ref] = later
	assert.ErrorContains(t, ops.VerifyRetainedRevision(ctx, revisionFixtureDir, revision), "retention ref no longer identifies")
}
