//go:build integration

package cli_test

import (
	"log/slog"
	"path/filepath"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/tasksource/beads"
	"github.com/stretchr/testify/assert"
)

type gitRepositoryFixture struct {
	name          string
	path          string
	remote        string
	defaultBranch string
}

func aGitRepository(name string) gitRepositoryFixture {
	path := filepath.Join("/fixture/repos", name)
	return gitRepositoryFixture{
		name: name, path: path,
		remote: "git@example.com:org/" + name + ".git", defaultBranch: "main",
	}
}

func (r gitRepositoryFixture) registeredWithManagedBeads() registry.Repo {
	return registry.Repo{
		ID: r.name, Name: r.name, Path: r.path,
		Remote: r.remote, DefaultBranch: r.defaultBranch,
		TaskSource: "beads", BeadsMode: registry.BeadsModeManaged, BeadsPrefix: r.name,
	}
}

type repoWorkflowFixture struct {
	*workflowFixture
	beadsInspections []string
	beadsStores      map[string]string
	gigStores        map[string]string
	localBeads       map[string]beads.LocalInspection
	initialize       func(string, string) error
}

func (base *workflowFixture) withRepoDiscovery(repos ...gitRepositoryFixture) *repoWorkflowFixture {
	base.t.Helper()
	f := &repoWorkflowFixture{
		workflowFixture: base,
		localBeads:      make(map[string]beads.LocalInspection),
		beadsStores:     make(map[string]string),
		gigStores:       make(map[string]string),
	}
	checkouts := make([]virtualGitCheckout, 0, len(repos))
	for _, repo := range repos {
		checkout := virtualGitCheckout{root: repo.path, currentBranch: repo.defaultBranch}
		if repo.remote != "" {
			checkout.remotes = []gitmeta.Remote{{Name: "origin", URL: repo.remote}}
			checkout.originHEADBranch = repo.defaultBranch
		}
		checkouts = append(checkouts, checkout)
	}
	f.withVirtualCheckouts(checkouts...)
	f.options.Dependencies.InspectLocalBeads = func(path string, _ ...slog.Attr) (beads.LocalInspection, error) {
		f.beadsInspections = append(f.beadsInspections, path)
		result, ok := f.localBeads[path]
		if !ok {
			return beads.LocalInspection{}, beads.ErrNoLocal
		}
		return result, nil
	}
	f.options.Dependencies.InitializeBeads = func(path, prefix string, _ ...slog.Attr) error {
		return f.initializeStore(f.beadsStores, path, prefix)
	}
	f.options.Dependencies.InitializeGig = func(path, prefix string) error {
		return f.initializeStore(f.gigStores, path, prefix)
	}
	return f
}

func (f *repoWorkflowFixture) initializeStore(stores map[string]string, path, prefix string) error {
	if f.initialize != nil {
		if err := f.initialize(path, prefix); err != nil {
			return err
		}
	}
	stores[path] = prefix
	return nil
}

func (f *repoWorkflowFixture) withLocalBeads(repo gitRepositoryFixture, prefix string) {
	f.t.Helper()
	f.localBeads[repo.path] = beads.LocalInspection{Prefix: prefix}
}

func assertRepoAdded(t *testing.T, output string, want registry.Repo) {
	t.Helper()
	is := assert.New(t)
	is.Contains(output, "Added repo "+want.ID)
	is.Contains(output, want.Path)
	is.Contains(output, want.Remote)
	is.Contains(output, want.DefaultBranch)
	is.Contains(output, want.Source())
	is.Contains(output, want.StorageMode())
	is.Contains(output, want.Prefix())
}

func assertRepoListed(t *testing.T, output string, want registry.Repo) {
	t.Helper()
	is := assert.New(t)
	for _, header := range []string{"ID", "NAME", "PATH", "REMOTE", "DEFAULT_BRANCH", "TASK_SOURCE", "MODE", "PREFIX"} {
		is.Contains(output, header)
	}
	is.Contains(output, want.ID)
	is.Contains(output, want.Name)
	is.Contains(output, want.Path)
	is.Contains(output, want.Remote)
	is.Contains(output, want.DefaultBranch)
	is.Contains(output, want.Source())
	is.Contains(output, want.StorageMode())
	is.Contains(output, want.Prefix())
}
