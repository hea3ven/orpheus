package cli

import (
	"context"
	"errors"
	"fmt"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
)

// DefaultBranchSource describes the local metadata used to select a default branch candidate.
type DefaultBranchSource string

const (
	// DefaultBranchSourceOriginHEAD means refs/remotes/origin/HEAD selected the branch.
	DefaultBranchSourceOriginHEAD DefaultBranchSource = "origin/HEAD"

	// DefaultBranchSourceCurrentBranch means the current local branch was used as a fallback.
	DefaultBranchSourceCurrentBranch DefaultBranchSource = "current branch"
)

// Inspection is the result of local-only Git repository inspection.
type Inspection struct {
	Root string // Canonical absolute worktree root.

	Remotes             []gitmeta.Remote
	RemoteCandidate     string
	RemoteCandidateName string
	RemoteErr           error

	DefaultBranchCandidate string
	DefaultBranchSource    DefaultBranchSource
	DefaultBranchErr       error
	CurrentBranch          string
}

// InspectionCommands reads Git facts without selecting registration defaults.
type InspectionCommands interface {
	// RepositoryRoot returns the canonical absolute root containing path.
	RepositoryRoot(ctx context.Context, path string) (string, error)
	Remotes(ctx context.Context, root string) ([]gitmeta.Remote, error)
	CurrentBranch(ctx context.Context, root string) (string, error)
	OriginHEADBranch(ctx context.Context, root string) (string, error)
}

// InspectWithCommands selects repository defaults from the supplied Git observations.
func InspectWithCommands(ctx context.Context, inputPath string, commands InspectionCommands) (Inspection, error) {
	root, err := commands.RepositoryRoot(ctx, inputPath)
	if err != nil {
		return Inspection{}, err
	}

	inspection := Inspection{Root: root}

	remotes, err := commands.Remotes(ctx, root)
	switch {
	case err != nil:
		inspection.RemoteErr = err
	case len(remotes) == 0:
		inspection.RemoteErr = gitmeta.ErrNoRemote
	default:
		inspection.Remotes = remotes
		candidate := chooseRemoteCandidate(remotes)
		inspection.RemoteCandidate = candidate.URL
		inspection.RemoteCandidateName = candidate.Name
	}

	currentBranch, currentBranchErr := commands.CurrentBranch(ctx, root)
	if currentBranchErr == nil {
		inspection.CurrentBranch = currentBranch
	}

	originHEAD, originErr := commands.OriginHEADBranch(ctx, root)
	branch, source, err := chooseDefaultBranch(currentBranch, currentBranchErr, originHEAD, originErr)
	if err != nil {
		inspection.DefaultBranchErr = err
	} else {
		inspection.DefaultBranchCandidate = branch
		inspection.DefaultBranchSource = source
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

func chooseDefaultBranch(current string, currentErr error, originHEAD string, originErr error) (string, DefaultBranchSource, error) {
	if originErr == nil && originHEAD != "" {
		return originHEAD, DefaultBranchSourceOriginHEAD, nil
	}

	if currentErr == nil && current != "" {
		return current, DefaultBranchSourceCurrentBranch, nil
	}

	if currentErr != nil {
		return "", "", fmt.Errorf("%w: origin/HEAD is missing and current branch could not be read: %w", errNoDefaultBranch, currentErr)
	}
	return "", "", fmt.Errorf("%w: origin/HEAD is missing and current branch is empty", errNoDefaultBranch)
}
