package testutil

import (
	"context"

	"github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/work"
)

const OutputCommit = "1111111111111111111111111111111111111111"
const OutputTree = "2222222222222222222222222222222222222222"

// UseNativeOutput gives ReviewableWork native object IDs for revision checks.
func UseNativeOutput(s *work.State) {
	out := s.Workflows[0].Phases[1].(*work.ImplementationPhase).Output.(*work.CodeOutput)
	out.CodeIdentity = work.CodeIdentity{Commit: OutputCommit, Tree: OutputTree}
}

type RetainedCheckout struct {
	Branch    string
	Err       error
	Directory string
}

func (g *RetainedCheckout) DirectRef(_ context.Context, dir, ref string) (string, error) {
	g.Directory = dir
	if ref != "refs/orpheus/fixture-output" {
		return "", nil
	}
	return OutputCommit, g.Err
}

func (g *RetainedCheckout) CheckoutIdentity(context.Context, string) (git.CheckoutIdentity, error) {
	return git.CheckoutIdentity{Commit: OutputCommit, Ref: "refs/heads/" + g.Branch}, nil
}

func (g *RetainedCheckout) WorktreeRoot(_ context.Context, dir string) (string, error) {
	return dir, nil
}

func (g *RetainedCheckout) CommitTree(context.Context, string, string) (string, error) {
	return OutputTree, nil
}

func (g *RetainedCheckout) HasWorkingTreeChanges(context.Context, string) (bool, error) {
	return false, nil
}
