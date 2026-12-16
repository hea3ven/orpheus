package workflow

import (
	"context"

	"github.com/hea3ven/orpheus/internal/testutil"
)

type candidateReadinessGit struct {
	*testutil.RetainedCheckout
}

func (g *candidateReadinessGit) DiffStat(_ context.Context, dir, _, _ string) (string, error) {
	g.Directory = dir
	return "", g.Err
}

func (g *candidateReadinessGit) ObserveRemoteBranch(context.Context, string, string) (string, error) {
	return "initial-commit", nil
}

func (g *candidateReadinessGit) CreateRef(context.Context, string, string, string) error {
	panic("unexpected retention")
}

func (g *candidateReadinessGit) MergeBase(context.Context, string, string, string) (string, error) {
	panic("unexpected history comparison")
}

func (g *candidateReadinessGit) CommitSummaries(context.Context, string, string, string) ([]string, error) {
	panic("unexpected commit summaries")
}
