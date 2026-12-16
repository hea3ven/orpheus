package delivery_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/workflow/delivery"
	"github.com/hea3ven/orpheus/internal/workflow/revision"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recoveryCheckout struct {
	testutil.RevisionCommands
	target, changes string
	inspected       bool
}

var errMissingCommit = errors.New("not a commit")

func (g *recoveryCheckout) RefCommit(_ context.Context, _, id string) (string, error) {
	if id != g.target {
		return "", errMissingCommit
	}
	return id, nil
}

func (g *recoveryCheckout) CheckoutChanges(context.Context, string, string) (string, string, string, error) {
	g.inspected = true
	return "?? scratch.txt", g.changes, "staged edits", nil
}

func (g *recoveryCheckout) ResetHard(_ context.Context, _, commit string) error {
	g.Head.Commit = commit
	return nil
}

func (g *recoveryCheckout) CleanFiles(context.Context, string) error {
	g.changes = ""
	return nil
}

func TestDirectRecoveryRequiresSavedCommitAndUnchangedDisclosure(t *testing.T) {
	ctx := t.Context()
	target := strings.Repeat("a", 40)
	req := delivery.PublicCommitRequest{Directory: "/fixture/repo", Branch: "main", Input: revision.Record{Commit: target}}
	head := gitmeta.CheckoutIdentity{Commit: strings.Repeat("b", 40), Ref: "refs/heads/task"}
	g := &recoveryCheckout{RevisionCommands: testutil.RevisionCommands{Head: head}, changes: "operator edits"}
	_, err := delivery.InspectPublicationRecovery(ctx, g, req)
	require.ErrorIs(t, err, errMissingCommit)
	assert.False(t, g.inspected, "unavailable targets cannot be disclosed")

	g.target = target
	disclosure, err := delivery.InspectPublicationRecovery(ctx, g, req)
	require.NoError(t, err)
	assert.Equal(t, head, disclosure.Head)
	for _, want := range []string{target, "target branch main", "scratch.txt", "operator edits", "staged edits"} {
		assert.Contains(t, disclosure.Changes, want)
	}
	require.ErrorContains(t, delivery.RestorePublicationInput(ctx, g, req, disclosure), "target branch to be checked out")
	assert.Equal(t, head, g.Head)
	assert.Equal(t, "operator edits", g.changes)

	g.Head.Ref = "refs/heads/main"
	disclosure, err = delivery.InspectPublicationRecovery(ctx, g, req)
	require.NoError(t, err)
	g.target = ""
	require.ErrorIs(t, delivery.RestorePublicationInput(ctx, g, req, disclosure), errMissingCommit)
	assert.Equal(t, head.Commit, g.Head.Commit)
	assert.Equal(t, "operator edits", g.changes)
	g.target = target
	g.changes = "manual progress"
	require.ErrorContains(t, delivery.RestorePublicationInput(ctx, g, req, disclosure), "changed")
	assert.Equal(t, head.Commit, g.Head.Commit)
	assert.Equal(t, "manual progress", g.changes)
}
