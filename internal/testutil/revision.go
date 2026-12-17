package testutil

import (
	"context"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

// RevisionCommands supplies native facts to the revision consumers without
// implementing any of their selection, recovery or retention policies.
type RevisionCommands struct {
	Head           gitmeta.CheckoutIdentity
	Refs, Trees    map[string]string
	Index          string
	Dirty          bool
	OperationError error
	Entry          gitmeta.ReflogEntry
	Parents        []string
}

func (g *RevisionCommands) DirectRef(_ context.Context, _, ref string) (string, error) {
	return g.Refs[ref], nil
}

func (g *RevisionCommands) CreateRef(_ context.Context, _, ref, commit string) error {
	g.Refs[ref] = commit
	return nil
}

func (g *RevisionCommands) CommitTree(_ context.Context, _, commit string) (string, error) {
	return g.Trees[commit], nil
}

func (g *RevisionCommands) CheckoutIdentity(context.Context, string) (gitmeta.CheckoutIdentity, error) {
	return g.Head, nil
}

func (g *RevisionCommands) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	return g.Dirty, nil
}

func (*RevisionCommands) WorktreeRoot(_ context.Context, dir string) (string, error) {
	return dir, nil
}

func (*RevisionCommands) CheckRefFormat(context.Context, string, string) error { return nil }
func (g *RevisionCommands) CheckNoOperation(context.Context, string) error {
	return g.OperationError
}

func (*RevisionCommands) StageAll(context.Context, string) error { return nil }
func (g *RevisionCommands) IndexTree(context.Context, string) (string, error) {
	return g.Index, nil
}

func (g *RevisionCommands) CommitParents(context.Context, string, string) ([]string, error) {
	return g.Parents, nil
}

func (g *RevisionCommands) LatestReflogEntry(context.Context, string, string) (gitmeta.ReflogEntry, error) {
	return g.Entry, nil
}

func (*RevisionCommands) CommitIndex(context.Context, string, gitmeta.CheckoutIdentity, string, string) (string, error) {
	panic("unexpected index commit")
}
