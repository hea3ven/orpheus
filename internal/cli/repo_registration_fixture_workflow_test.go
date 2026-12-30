//go:build workflow

package cli_test

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
)

type virtualGitCheckout struct {
	root               string
	remotes            []gitmeta.Remote
	currentBranch      string
	originHEADBranch   string
	rootError          error
	remotesError       error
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

func (c virtualGitCheckout) contains(path string) bool {
	if c.root == "" {
		return false
	}
	rel, err := filepath.Rel(c.root, path)
	return err == nil && filepath.IsLocal(rel)
}

type virtualGitRepositories []virtualGitCheckout

func (r virtualGitRepositories) find(path string) (virtualGitCheckout, bool) {
	var matched virtualGitCheckout
	matchedLen := -1
	for _, checkout := range r {
		if !checkout.contains(path) {
			continue
		}
		if rootLen := len(filepath.Clean(checkout.root)); rootLen > matchedLen {
			matched = checkout
			matchedLen = rootLen
		}
	}
	return matched, matchedLen >= 0
}

func (r virtualGitRepositories) RepositoryRoot(_ context.Context, path string) (string, error) {
	checkout, ok := r.find(path)
	if !ok {
		return "", fmt.Errorf("%q: %w", path, gitmeta.ErrNotRepository)
	}
	if checkout.rootError != nil {
		return "", checkout.rootError
	}
	return checkout.root, nil
}

func (r virtualGitRepositories) Remotes(_ context.Context, root string) ([]gitmeta.Remote, error) {
	checkout, ok := r.find(root)
	if !ok {
		return nil, fmt.Errorf("%q: %w", root, gitmeta.ErrNotRepository)
	}
	if checkout.remotesError != nil {
		return nil, checkout.remotesError
	}
	return checkout.remotes, nil
}

func (r virtualGitRepositories) CurrentBranch(_ context.Context, root string) (string, error) {
	checkout, ok := r.find(root)
	if !ok {
		return "", fmt.Errorf("%q: %w", root, gitmeta.ErrNotRepository)
	}
	return checkout.currentBranch, checkout.currentBranchError
}

func (r virtualGitRepositories) OriginHEADBranch(_ context.Context, root string) (string, error) {
	checkout, ok := r.find(root)
	if !ok {
		return "", fmt.Errorf("%q: %w", root, gitmeta.ErrNotRepository)
	}
	return checkout.originHEADBranch, checkout.originHEADError
}

func (f *workflowFixture) withVirtualCheckouts(checkouts ...virtualGitCheckout) {
	f.options.Dependencies.RepositoryRegistrationGit = virtualGitRepositories(checkouts)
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
