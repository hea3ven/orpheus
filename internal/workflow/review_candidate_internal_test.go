package workflow

import (
	"context"
	gitmeta "github.com/hea3ven/orpheus/internal/git"

	"github.com/hea3ven/orpheus/internal/testutil"
)

type candidateReadinessGit struct {
	*testutil.RetainedCheckout
}

func (g *candidateReadinessGit) DiffFiles(context.Context, string, string, string) ([]gitmeta.DiffFile, error) {
	panic("unexpected diff")
}
func (g *candidateReadinessGit) CommitSubject(context.Context, string, string) (string, error) {
	panic("unexpected subject")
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
