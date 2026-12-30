package cli

import (
	"context"
	"errors"
	"fmt"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

// defaultBranchSource describes the local metadata used to select a default branch candidate.
type defaultBranchSource string

const (
	// defaultBranchSourceOriginHEAD means refs/remotes/origin/HEAD selected the branch.
	defaultBranchSourceOriginHEAD defaultBranchSource = "origin/HEAD"

	// defaultBranchSourceCurrentBranch means the current local branch was used as a fallback.
	defaultBranchSourceCurrentBranch defaultBranchSource = "current branch"
)

// repositoryInspection is the result of local-only Git repository inspection.
type repositoryInspection struct {
	root string // Canonical absolute worktree root.

	remoteCandidate     string
	remoteCandidateName string
	remoteErr           error

	defaultBranchCandidate string
	defaultBranchSource    defaultBranchSource
	defaultBranchErr       error
}

// RepositoryRegistrationGit reads local Git observations needed to register a repository.
type RepositoryRegistrationGit interface {
	// RepositoryRoot returns the canonical absolute root containing path.
	RepositoryRoot(ctx context.Context, path string) (string, error)
	Remotes(ctx context.Context, root string) ([]gitmeta.Remote, error)
	CurrentBranch(ctx context.Context, root string) (string, error)
	OriginHEADBranch(ctx context.Context, root string) (string, error)
}

func inspectRepository(ctx context.Context, inputPath string, git RepositoryRegistrationGit) (repositoryInspection, error) {
	root, err := git.RepositoryRoot(ctx, inputPath)
	if err != nil {
		return repositoryInspection{}, err
	}

	inspection := repositoryInspection{root: root}

	remotes, err := git.Remotes(ctx, root)
	switch {
	case err != nil:
		inspection.remoteErr = err
	case len(remotes) == 0:
		inspection.remoteErr = gitmeta.ErrNoRemote
	default:
		candidate := chooseRemoteCandidate(remotes)
		inspection.remoteCandidate = candidate.URL
		inspection.remoteCandidateName = candidate.Name
	}

	currentBranch, currentBranchErr := git.CurrentBranch(ctx, root)
	originHEAD, originErr := git.OriginHEADBranch(ctx, root)
	branch, source, err := chooseDefaultBranch(currentBranch, currentBranchErr, originHEAD, originErr)
	if err != nil {
		inspection.defaultBranchErr = err
	} else {
		inspection.defaultBranchCandidate = branch
		inspection.defaultBranchSource = source
	}

	return inspection, nil
}

func chooseRemoteCandidate(remotes []gitmeta.Remote) gitmeta.Remote {
	for _, remote := range remotes {
		if remote.Name == "origin" {
			return remote
		}
	}
	return remotes[0]
}

var errNoDefaultBranch = errors.New("no git default branch candidate found")

func chooseDefaultBranch(current string, currentErr error, originHEAD string, originErr error) (string, defaultBranchSource, error) {
	if originErr == nil && originHEAD != "" {
		return originHEAD, defaultBranchSourceOriginHEAD, nil
	}

	if currentErr == nil && current != "" {
		return current, defaultBranchSourceCurrentBranch, nil
	}

	if currentErr != nil {
		return "", "", fmt.Errorf("%w: origin/HEAD is missing and current branch could not be read: %w", errNoDefaultBranch, currentErr)
	}
	return "", "", fmt.Errorf("%w: origin/HEAD is missing and current branch is empty", errNoDefaultBranch)
}
