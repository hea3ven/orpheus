package revision

import (
	"context"

	"github.com/hea3ven/orpheus/internal/work"
)

type Remote interface {
	ObserveRemoteBranch(ctx context.Context, dir, branch string) (string, error)
}

func ObserveDestination(ctx context.Context, git Remote, dir, branch string) (work.Destination, error) {
	commit, err := git.ObserveRemoteBranch(ctx, dir, branch)
	if err != nil {
		return work.Destination{}, err
	}
	return work.Destination{Remote: "origin", Branch: branch, Commit: commit}, nil
}
