//go:build integration

package cli_test

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/hea3ven/orpheus/internal/cli"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
)

type virtualGitCheckout struct {
	root               string
	remotes            []gitmeta.Remote
	currentBranch      string
	originHEADBranch   string
	rootError          error
	originHEADError    error
	currentBranchError error
}

func virtualCheckoutAt(root string) virtualGitCheckout {
	return virtualGitCheckout{
		root:             root,
		remotes:          []gitmeta.Remote{{Name: "origin", URL: "git@example.com:org/" + filepath.Base(root) + ".git"}},
		currentBranch:    "main",
		originHEADBranch: "main",
	}
}

func (c virtualGitCheckout) RepositoryRoot(_ context.Context, path string) (string, error) {
	if !c.contains(path) {
		return "", fmt.Errorf("%q: %w", path, gitmeta.ErrNotRepository)
	}
	if c.rootError != nil {
		return "", c.rootError
	}
	return c.root, nil
}

func (c virtualGitCheckout) contains(path string) bool {
	rel, err := filepath.Rel(c.root, path)
	return err == nil && filepath.IsLocal(rel)
}

func (c virtualGitCheckout) Remotes(context.Context, string) ([]gitmeta.Remote, error) {
	return c.remotes, nil
}

func (c virtualGitCheckout) CurrentBranch(context.Context, string) (string, error) {
	return c.currentBranch, c.currentBranchError
}

func (c virtualGitCheckout) OriginHEADBranch(context.Context, string) (string, error) {
	return c.originHEADBranch, c.originHEADError
}

func (f *workflowFixture) withVirtualCheckouts(checkouts ...virtualGitCheckout) {
	f.options.Dependencies.InspectGit = func(ctx context.Context, path string) (cli.Inspection, error) {
		for _, checkout := range checkouts {
			if checkout.contains(path) {
				return cli.InspectWithCommands(ctx, path, checkout)
			}
		}
		return cli.Inspection{}, fmt.Errorf("%q: %w", path, gitmeta.ErrNotRepository)
	}
	f.options.Dependencies.InitializeGig = func(string, string) error { return nil }
}

// withRegisteredGigRepos runs repo add and supplies a fresh task backend for each repo.
func (f *workflowFixture) withRegisteredGigRepos(roots ...string) map[string]*memoryTaskBackend {
	f.t.Helper()
	checkouts := make([]virtualGitCheckout, 0, len(roots))
	backends := make(map[string]*memoryTaskBackend, len(roots))
	for _, root := range roots {
		id := filepath.Base(root)
		checkouts = append(checkouts, virtualCheckoutAt(root))
		backend := newMemoryTaskBackend(nil)
		backend.prefix = id
		backends[id] = backend
	}
	f.withVirtualCheckouts(checkouts...)
	// Accept registration defaults without changing how later commands see the terminal.
	terminal := f.options.Dependencies.Terminal.InputIsTerminal
	f.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
	defer func() { f.options.Dependencies.Terminal.InputIsTerminal = terminal }()
	for _, root := range roots {
		f.mustExecute("repo", "add", root)
	}
	f.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		backend, ok := backends[source.Repository.ID]
		if source.Kind != "gig" || !ok {
			return nil, fmt.Errorf("no fake task backend for %s source in repository %q", source.Kind, source.Repository.ID)
		}
		return backend, nil
	}
	return backends
}
