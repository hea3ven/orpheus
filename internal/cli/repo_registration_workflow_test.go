//go:build workflow

package cli_test

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowRegistrationSelectsManagedSourceAndPrefix(t *testing.T) {
	for _, source := range []string{"gig", "beads"} {
		sourcePrefix := map[string]string{"gig": "9.team-", "beads": "Team_9"}[source]
		for _, selection := range []struct {
			name, flag, input, prefix string
			interactive               bool
		}{
			{name: "noninteractive default", prefix: "alpha"},
			{name: "noninteractive flag", flag: "team-platform", prefix: "team-platform"},
			{name: "source-compatible characters", flag: sourcePrefix, prefix: sourcePrefix},
			{name: "interactive selection", interactive: true, input: "team-platform\n", prefix: "team-platform"},
			{name: "interactive default", interactive: true, input: "\n", prefix: "alpha"},
			{name: "interactive flag skips prefix prompt", interactive: true, flag: "team-platform", prefix: "team-platform"},
		} {
			t.Run(source+"/"+selection.name, func(t *testing.T) {
				repo := aGitRepository("alpha")
				fixture := newCommandWorkflow(t).withRepoDiscovery(repo)
				if source == "gig" {
					// Default Gig registration must ignore even an existing local Beads store.
					fixture.withLocalBeads(repo, "local")
				}
				fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return selection.interactive }
				args := []string{"repo", "add", repo.path}
				if source == "beads" || selection.flag != "" {
					args = append(args, "--task-source", source)
				}
				if selection.flag != "" {
					args = append(args, "--prefix", selection.flag)
				}
				// One queued stream also protects the wizard against losing buffered answers.
				input := "\n\n" + selection.input + "capitalized\n[OPS] {{summary}}\n"
				added, stderr, err := fixture.executeWithInput(input, args...)
				require.NoError(t, err, "stderr: %s", stderr)
				want := repo.registeredWithManagedBeads()
				want.BeadsPrefix = selection.prefix
				if source == "gig" {
					want.TaskSource, want.TaskMode, want.TaskPrefix = "gig", "managed", selection.prefix
					want.BeadsMode, want.BeadsPrefix = "", ""
					assert.Empty(t, fixture.beadsInspections)
					assert.Empty(t, fixture.beadsStores)
					assert.Equal(t, map[string]string{fixture.dataRoot + "/repos/alpha/gig": selection.prefix}, fixture.gigStores)
				} else {
					assert.Equal(t, map[string]string{fixture.dataRoot + "/repos/alpha/beads": selection.prefix}, fixture.beadsStores)
					assert.Empty(t, fixture.gigStores)
				}
				if selection.interactive {
					want.SummaryGuidanceStyle, want.TitleTemplate = "capitalized", "[OPS] {{summary}}"
					assert.Equal(t, selection.flag == "", strings.Contains(stderr, "Task prefix [alpha]:"))
				} else {
					assert.Empty(t, stderr)
				}
				assert.Equal(t, []registry.Repo{want}, fixture.loadFinalRegistry().Repos)
				assertRepoAdded(t, added, want)
				listed, stderr, err := fixture.execute("repo", "list")
				require.NoError(t, err, "stderr: %s", stderr)
				assertRepoListed(t, listed, want)
				if source == "gig" {
					_, _, err = fixture.execute("repo", "beads-dir", selection.prefix)
					assert.ErrorContains(t, err, "applies only to Beads")
				}

				backend := newMemoryTaskBackend(nil)
				backend.prefix = selection.prefix
				backend.nextID = 8
				wantDir := filepath.Join(fixture.dataRoot, "repos", "alpha", source)
				fixture.options.Dependencies.TaskBackendFactory = func(config taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
					if config.Kind != source || config.BackendDir != wantDir || config.Repository.TaskIDPrefix != selection.prefix {
						return nil, fmt.Errorf("no fixture %s source with prefix %q at %q", config.Kind, config.Repository.TaskIDPrefix, config.BackendDir)
					}
					return backend, nil
				}
				created, stderr, err := fixture.execute("task", "create", "--repo", selection.prefix, "--title", "Selected prefix", "--description", "Description", "--acceptance", "Acceptance")
				require.NoError(t, err, "stderr: %s", stderr)
				assert.Contains(t, created, "Created task "+selection.prefix+"-9")
				shown, stderr, err := fixture.execute("task", "show", selection.prefix+"-9")
				require.NoError(t, err, "stderr: %s", stderr)
				assert.Contains(t, shown, "Selected prefix")
			})
		}
	}
}

func TestIntegrationWorkflowRepoAddStoresDiscoveredRootForNestedPath(t *testing.T) {
	const root = "/fixture/repos/alpha"
	const remote = "git@example.com:org/alpha.git"
	checkout := virtualGitCheckout{
		root:             root,
		remotes:          []gitmeta.Remote{{Name: "upstream", URL: "git@example.com:org/upstream.git"}, {Name: "origin", URL: remote}},
		currentBranch:    "feature",
		originHEADBranch: "trunk",
	}
	fixture := newCommandWorkflow(t)
	fixture.withVirtualCheckouts(checkout)
	nested := filepath.Join(root, "nested", "dir")

	added, _ := fixture.mustExecute("repo", "add", nested)
	listed, _ := fixture.mustExecute("repo", "list")

	want := registry.Repo{ID: "alpha", Name: "alpha", Path: root, Remote: remote, DefaultBranch: "trunk",
		TaskSource: "gig", TaskMode: "managed", TaskPrefix: "alpha"}
	assert.Equal(t, []registry.Repo{want}, fixture.loadFinalRegistry().Repos)
	assertRepoAdded(t, added, want)
	assertRepoListed(t, listed, want)
	assert.NotContains(t, added, nested)
	assert.NotContains(t, listed, nested)
}

func TestIntegrationWorkflowRepoAddWarnsWhenRemoteIsMissing(t *testing.T) {
	repo := aGitRepository("alpha")
	repo.remote = ""
	fixture := newCommandWorkflow(t).withRepoDiscovery(repo)

	stdout, stderr, err := fixture.execute("repo", "add", "--task-source", "beads", repo.path)
	require.NoError(t, err)
	listed, listStderr, err := fixture.execute("repo", "list")
	require.NoError(t, err)

	assert.Contains(t, stderr, "No Git remote detected")
	assert.Contains(t, stderr, "using current branch \"main\"")
	assertRepoAdded(t, stdout, repo.registeredWithManagedBeads())
	assertRepoListed(t, listed, repo.registeredWithManagedBeads())
	assert.Empty(t, listStderr)
	final := fixture.loadFinalRegistry()
	assert.Equal(t, []registry.Repo{repo.registeredWithManagedBeads()}, final.Repos)
}

func TestIntegrationWorkflowRepoAddChoosesDefaultFromAvailableGitObservations(t *testing.T) {
	const root = "/fixture/repos/alpha"
	defaultRemote := virtualCheckoutAt(root).remotes[0].URL
	for _, scenario := range []struct {
		name, current, originHEAD, wantBranch, wantRemote string
		remotes                                           []gitmeta.Remote
		originHEADError, currentBranchError               error
	}{
		{name: "missing origin HEAD", current: "feature", wantBranch: "feature", wantRemote: defaultRemote},
		{name: "malformed origin HEAD", current: "main", originHEADError: errors.New("origin/HEAD cannot be read as a symbolic ref"), wantBranch: "main", wantRemote: defaultRemote},
		{name: "detached checkout", originHEAD: "trunk", currentBranchError: errors.New("HEAD is detached"), wantBranch: "trunk", wantRemote: defaultRemote},
		{
			name:       "first non-origin remote fallback",
			remotes:    []gitmeta.Remote{{Name: "upstream", URL: "git@example.com:org/upstream.git"}, {Name: "fork", URL: "git@example.com:me/fork.git"}},
			current:    "main",
			originHEAD: "main",
			wantBranch: "main",
			wantRemote: "git@example.com:org/upstream.git",
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			checkout := virtualCheckoutAt(root)
			if scenario.remotes != nil {
				checkout.remotes = scenario.remotes
			}
			checkout.currentBranch, checkout.originHEADBranch = scenario.current, scenario.originHEAD
			checkout.originHEADError, checkout.currentBranchError = scenario.originHEADError, scenario.currentBranchError
			fixture := newCommandWorkflow(t)
			fixture.withVirtualCheckouts(checkout)

			fixture.mustExecute("repo", "add", root)

			repos := fixture.loadFinalRegistry().Repos
			require.Len(t, repos, 1)
			assert.Equal(t, scenario.wantBranch, repos[0].DefaultBranch)
			assert.Equal(t, scenario.wantRemote, repos[0].Remote)
		})
	}
}

func TestIntegrationWorkflowRepoAddPromptsWithDetectedAndUnavailableGitObservations(t *testing.T) {
	const root = "/fixture/repos/alpha"
	remoteErr := errors.New("git config unreadable")
	branchErr := errors.New("HEAD is detached")
	for _, scenario := range []struct {
		name, input, wantRemote, wantBranch string
		checkout                            virtualGitCheckout
		wantStderr                          []string
	}{
		{
			name: "detected non-origin remote and current branch override",
			checkout: virtualGitCheckout{
				root:          root,
				remotes:       []gitmeta.Remote{{Name: "upstream", URL: "git@example.com:org/upstream.git"}},
				currentBranch: "develop",
			},
			input:      "git@example.com:org/custom.git\ntrunk\n\n\n\n",
			wantRemote: "git@example.com:org/custom.git",
			wantBranch: "trunk",
			wantStderr: []string{
				"  repository path: " + root,
				"  git remote: git@example.com:org/upstream.git (upstream)",
				"  default branch: develop (from current branch)",
				"Git remote [git@example.com:org/upstream.git]:",
				"Default branch [develop]:",
			},
		},
		{
			name: "unavailable remote and default branch allow manual entry",
			checkout: virtualGitCheckout{
				root:               root,
				remotesError:       remoteErr,
				originHEADError:    errors.New("origin/HEAD missing"),
				currentBranchError: branchErr,
			},
			input:      "\nrelease\n\n\n\n",
			wantRemote: "",
			wantBranch: "release",
			wantStderr: []string{
				"  repository path: " + root,
				"  git remote: not detected (git config unreadable)",
				"  default branch: not detected (no git default branch candidate found:",
				"Git remote (optional):",
				"Default branch:",
			},
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newCommandWorkflow(t)
			fixture.withVirtualCheckouts(scenario.checkout)
			fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }

			_, stderr, err := fixture.executeWithInput(scenario.input, "repo", "add", root)
			require.NoError(t, err, "stderr: %s", stderr)
			for _, line := range scenario.wantStderr {
				assert.Contains(t, stderr, line)
			}
			repos := fixture.loadFinalRegistry().Repos
			require.Len(t, repos, 1)
			assert.Equal(t, scenario.wantRemote, repos[0].Remote)
			assert.Equal(t, scenario.wantBranch, repos[0].DefaultBranch)
		})
	}
}

func TestIntegrationWorkflowRepoAddRejectsGitInspectionFailureWithoutRegistration(t *testing.T) {
	rootErr := errors.New("not a git worktree")
	remoteErr := errors.New("git config unreadable")
	branchErr := errors.New("HEAD is detached")
	for _, scenario := range []struct {
		name      string
		mutate    func(*virtualGitCheckout)
		wantErr   error
		wantError string
	}{
		{
			name: "repository root failure",
			mutate: func(c *virtualGitCheckout) {
				c.rootError = rootErr
			},
			wantErr: rootErr,
		},
		{
			name: "remote observation failure",
			mutate: func(c *virtualGitCheckout) {
				c.remotesError = remoteErr
			},
			wantErr:   remoteErr,
			wantError: "detect git remote:",
		},
		{
			name: "no default branch candidate",
			mutate: func(c *virtualGitCheckout) {
				c.originHEADBranch = ""
				c.originHEADError = errors.New("origin/HEAD missing")
				c.currentBranch = ""
				c.currentBranchError = branchErr
			},
			wantErr:   branchErr,
			wantError: "detect git default branch:",
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			repo := aGitRepository("alpha")
			fixture := newCommandWorkflow(t).withRepoDiscovery(repo)
			checkout := virtualCheckoutAt(repo.path)
			scenario.mutate(&checkout)
			fixture.withVirtualCheckouts(checkout)

			stdout, _, err := fixture.execute("repo", "add", "--task-source", "beads", repo.path)

			assert.ErrorIs(t, err, scenario.wantErr)
			if scenario.wantError != "" {
				assert.ErrorContains(t, err, scenario.wantError)
			}
			assert.Empty(t, stdout)
			assert.Empty(t, fixture.loadFinalRegistry().Repos)
			assert.Empty(t, fixture.beadsInspections)
			assert.Empty(t, fixture.beadsStores)
		})
	}
}

func TestIntegrationWorkflowRepoAddRejectsInvalidRegistrationBeforeInitialization(t *testing.T) {
	for _, source := range []string{"gig", "beads"} {
		type registrationFailure struct {
			name, prefix, conflict, wantError string
			interactive                       bool
		}
		cases := []registrationFailure{
			{name: "path", prefix: "chosen", conflict: "path", wantError: "duplicate repo path"},
			{name: "identity", prefix: "chosen", conflict: "identity", wantError: `duplicate repo id "alpha"`},
			{name: "default prefix collision", conflict: "prefix", wantError: `duplicate task prefix "alpha"`},
			{name: "selected prefix collision", prefix: "occupied", conflict: "prefix", wantError: `duplicate task prefix "occupied"`},
			{name: "prefix collides with id", prefix: "beta", wantError: `repo task prefix "beta" collides with repo[0] id`},
			{name: "prefix collides with name", prefix: "Beta", wantError: `repo task prefix "Beta" collides with repo[0] name`},
			{name: "empty flag", wantError: "--prefix must not be empty"},
			{name: "blank flag", prefix: " \t", wantError: "--prefix must not be empty"},
			{name: "whitespace", prefix: "two words", wantError: "task prefix"},
			{name: "unicode whitespace", prefix: "two\u00a0words", wantError: "task prefix"},
			{name: "control character", prefix: "op\x00", wantError: "task prefix"},
			{name: "forward slash", prefix: "bad/prefix", wantError: "task prefix"},
			{name: "backslash", prefix: `bad\prefix`, wantError: "task prefix"},
			{name: "leading hyphen", prefix: "-bad", wantError: "task prefix"},
			{name: "invalid prompt answer", interactive: true, prefix: "bad/prefix", wantError: "task prefix"},
			{name: "prompt prefix collision", interactive: true, prefix: "occupied", conflict: "prefix", wantError: `duplicate task prefix "occupied"`},
		}
		if source == "beads" {
			for _, prefix := range []string{"9team", "team.name", "team-", "team!", strings.Repeat("a", 65)} {
				cases = append(cases, registrationFailure{name: "invalid Beads prefix " + prefix, prefix: prefix, wantError: "invalid Beads task prefix"})
			}
			cases = append(cases, registrationFailure{name: "local prefix mismatch", prefix: "other", conflict: "local", wantError: `--prefix "other" conflicts with existing repo-local Beads prefix "op"`})
		}
		for _, test := range cases {
			t.Run(source+"/"+test.name, func(t *testing.T) {
				repo := aGitRepository("alpha")
				other := aGitRepository("beta")
				if test.conflict == "identity" {
					other = aGitRepository("alpha")
					other.path = "/fixture/other/alpha"
				}
				fixture := newCommandWorkflow(t).withRepoDiscovery(repo, other)
				existing := aRegisteredRepo("beta")
				existing.Name, existing.BeadsPrefix = "Beta", "busy"
				switch test.conflict {
				case "path":
					existing.Path = repo.path
				case "prefix":
					existing.BeadsPrefix = "alpha"
					if test.prefix != "" {
						existing.BeadsPrefix = test.prefix
					}
				case "local":
					fixture.withLocalBeads(repo, "op")
				}
				if test.conflict == "path" || test.name == "prefix collides with name" {
					// repo add derives ID and name from the root; these imported registry rows cannot be produced by it.
					fixture.withRegisteredRepos(existing)
				} else {
					fixture.mustExecute("repo", "add", other.path, "--prefix", existing.BeadsPrefix)
				}
				before := fixture.loadFinalRegistry()
				stores := maps.Clone(fixture.gigStores)
				fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return test.interactive }
				args := []string{"repo", "add", "--task-source", source, repo.path}
				if !test.interactive && test.name != "default prefix collision" {
					args = append(args, "--prefix", test.prefix)
				}

				stdout, _, err := fixture.executeWithInput("\n\n"+test.prefix+"\n\n\n", args...)

				assert.ErrorContains(t, err, test.wantError)
				assert.Empty(t, stdout)
				assert.Empty(t, fixture.beadsStores)
				assert.Equal(t, stores, fixture.gigStores)
				assert.Equal(t, before, fixture.loadFinalRegistry())
			})
		}
	}
}

func TestIntegrationWorkflowRepoAddInitializationFailureLeavesRegistryUnchanged(t *testing.T) {
	repo, existing := aGitRepository("alpha"), aGitRepository("beta")
	fixture := newCommandWorkflow(t).withRepoDiscovery(repo, existing)
	fixture.mustExecute("repo", "add", existing.path)
	before := fixture.loadFinalRegistry()
	initErr := errors.New("directory already exists and is not empty")
	fixture.initialize = func(dir, prefix string) error {
		assert.Equal(t, fixture.dataRoot+"/repos/alpha/beads", dir)
		assert.Equal(t, "alpha", prefix)
		return initErr
	}

	stdout, _, err := fixture.execute("repo", "add", "--task-source", "beads", repo.path)

	assert.ErrorIs(t, err, initErr)
	assert.Empty(t, stdout)
	assert.Equal(t, before, fixture.loadFinalRegistry())
	assert.Empty(t, fixture.beadsStores)
}

func TestIntegrationWorkflowRepoRegistersAndListsLocalAndManagedRepositories(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "stored prefix", true: "matching flag"}[explicit], func(t *testing.T) {
			local := aGitRepository("localrepo")
			managed := aGitRepository("managedrepo")
			gig := aGitRepository("app")
			gig.remote, gig.defaultBranch = "", "trunk"
			fixture := newCommandWorkflow(t).withRepoDiscovery(local, managed, gig)
			fixture.withLocalBeads(local, "op")
			wantLocal := local.registeredWithManagedBeads()
			wantLocal.BeadsMode, wantLocal.BeadsPrefix = registry.BeadsModeLocal, "op"
			wantManaged := managed.registeredWithManagedBeads()
			wantGig := registry.Repo{ID: "app", Name: "app", Path: "/fixture/repos/app", DefaultBranch: "trunk",
				TaskSource: "gig", TaskMode: "managed", TaskPrefix: "app-tasks"}

			empty, stderr := fixture.mustExecute("repo", "list", "--json")
			assert.JSONEq(t, `[]`, empty)
			assert.Empty(t, stderr)

			fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
			args := []string{"repo", "add", "--task-source", "beads", local.path}
			if explicit {
				args = append(args, "--prefix", "op")
			}
			// Reject an invalid answer without registering the repo; retry using
			// either inherited defaults or an authored publication policy.
			out, _, err := fixture.executeWithInput("\n\ninformal\n", args...)
			require.ErrorContains(t, err, `summary_guidance_style "informal" is invalid`)
			assert.Empty(t, out)
			assert.Empty(t, fixture.loadFinalRegistry().Repos)
			policyAnswers := "\n\n"
			if explicit {
				wantLocal.SummaryGuidance = "Use sentence-case summaries without a type prefix."
				wantLocal.TitleTemplate = "[{{external_ref}}] {{summary}}"
				policyAnswers = "custom\n" + wantLocal.SummaryGuidance + "\n" + wantLocal.TitleTemplate + "\n"
			}
			localOutput, stderr, err := fixture.executeWithInput("\n\n"+policyAnswers, args...)
			require.NoError(t, err, "stderr: %s", stderr)
			assert.NotContains(t, stderr, "Task prefix")
			assert.Contains(t, stderr, "Summary guidance style")
			assert.Contains(t, stderr, "Publication title template")
			assert.Equal(t, explicit, strings.Contains(stderr, "Custom summary guidance:"))
			fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return false }
			managedOutput, stderr, err := fixture.execute("repo", "add", "--task-source", "beads", managed.path)
			require.NoError(t, err, "stderr: %s", stderr)
			assert.Empty(t, stderr)
			fixture.mustExecute("repo", "add", gig.path, "--prefix", "app-tasks")
			assertRepoAdded(t, localOutput, wantLocal)
			assertRepoAdded(t, managedOutput, wantManaged)
			assert.Equal(t, map[string]string{fixture.dataRoot + "/repos/managedrepo/beads": "managedrepo"}, fixture.beadsStores)

			delete(fixture.localBeads, local.path)
			fixture.beadsInspections = nil
			fixture.initialize = func(path, _ string) error {
				t.Errorf("repo list requested task source initialization at %q", path)
				return os.ErrNotExist
			}
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				t.Errorf("repo list requested a task backend for %q", source.Repository.ID)
				return nil, os.ErrNotExist
			}
			listed, stderr := fixture.mustExecute("repo", "list")
			assert.Empty(t, stderr)
			assertRepoListed(t, listed, wantLocal)
			assertRepoListed(t, listed, wantManaged)
			assertRepoListed(t, listed, wantGig)
			structured, stderr := fixture.mustExecute("repo", "list", "--json")
			assert.Empty(t, stderr)
			assert.JSONEq(t, `[
				{"id":"localrepo","name":"localrepo","path":"/fixture/repos/localrepo","remote":"git@example.com:org/localrepo.git",
				 "default_branch":"main","task_source":{"kind":"beads","mode":"local","prefix":"op"}},
				{"id":"managedrepo","name":"managedrepo","path":"/fixture/repos/managedrepo","remote":"git@example.com:org/managedrepo.git",
				 "default_branch":"main","task_source":{"kind":"beads","mode":"managed","prefix":"managedrepo"}},
				{"id":"app","name":"app","path":"/fixture/repos/app","remote":"",
				 "default_branch":"trunk","task_source":{"kind":"gig","mode":"managed","prefix":"app-tasks"}}
			]`, structured)
			assert.Empty(t, fixture.beadsInspections, "discovery must not inspect local Beads storage")
			assert.Equal(t, []registry.Repo{wantLocal, wantManaged, wantGig}, fixture.loadFinalRegistry().Repos)
			for _, lookup := range []struct{ token, dir string }{
				{"localrepo", local.path}, {"op", local.path}, {"managedrepo", fixture.dataRoot + "/repos/managedrepo/beads"},
			} {
				stdout, stderr, err := fixture.execute("repo", "beads-dir", lookup.token)
				require.NoError(t, err)
				assert.Equal(t, lookup.dir+"\n", stdout)
				assert.Empty(t, stderr)
			}
		})
	}
}

func TestIntegrationWorkflowRepoAddRejectsDuplicateLocalBeadsPrefix(t *testing.T) {
	first := aGitRepository("alpha")
	second := aGitRepository("beta")
	fixture := newCommandWorkflow(t).withRepoDiscovery(first, second)
	fixture.withLocalBeads(first, "op")
	fixture.withLocalBeads(second, "op")
	_, stderr, err := fixture.execute("repo", "add", "--task-source", "beads", first.path)
	require.NoError(t, err, "stderr: %s", stderr)
	before := fixture.loadFinalRegistry()

	stdout, _, err := fixture.execute("repo", "add", "--task-source", "beads", second.path)

	assert.ErrorContains(t, err, "duplicate task prefix \"op\"")
	assert.Empty(t, stdout)
	assert.Equal(t, before, fixture.loadFinalRegistry())
	assert.Empty(t, fixture.beadsStores)
}

func TestIntegrationWorkflowRepoAddHoldsMutationLockDuringInitializationAndReleasesIt(t *testing.T) {
	repo := aGitRepository("alpha")
	fixture := newCommandWorkflow(t).withRepoDiscovery(repo)
	initialized := false
	fixture.initialize = func(string, string) error {
		fixture.assertMutationLockHeld()
		initialized = true
		return nil
	}

	_, stderr, err := fixture.execute("repo", "add", "--task-source", "beads", repo.path)

	require.NoError(t, err, "stderr: %s", stderr)
	assert.True(t, initialized)
	assert.NoError(t, state.WithGlobalMutationLock(fixture.paths, "next registration", func() error { return nil }))
}

func TestIntegrationWorkflowRepoAddHeldMutationLockPreventsInitializationAndRegistration(t *testing.T) {
	repo := aGitRepository("alpha")
	fixture := newCommandWorkflow(t).withRepoDiscovery(repo)
	holdMutationLock(t, fixture.paths)

	stdout, _, err := fixture.executeContended("repo", "add", "--task-source", "beads", repo.path)

	var lockErr *state.LockAcquisitionError
	require.ErrorAs(t, err, &lockErr)
	assert.Equal(t, "repo add", lockErr.Operation)
	assert.Equal(t, fixture.dataRoot+"/locks/mutation.lock", lockErr.Path)
	assert.Empty(t, stdout)
	assert.Empty(t, fixture.beadsStores)
	assert.Empty(t, fixture.loadFinalRegistry().Repos)
}

func TestIntegrationWorkflowRepoRegistrationSelectsStatusBackendAndMaintenanceOwnership(t *testing.T) {
	for _, mode := range []string{"local", "managed"} {
		t.Run(mode, func(t *testing.T) {
			repo := aGitRepository("alpha")
			fixture := newCommandWorkflow(t).withRepoDiscovery(repo)
			wantDir := repo.path
			if mode == "local" {
				fixture.withLocalBeads(repo, "alpha")
			} else {
				wantDir = fixture.dataRoot + "/repos/alpha/beads"
			}
			item := anOpenTask("alpha-visible")
			backend := newMemoryTaskBackend([]taskmodel.Task{item})
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				if source.Kind != "beads" || source.Repository.ID != "alpha" || source.Repository.Path != repo.path ||
					source.BackendDir != wantDir || source.MaintenanceOwned != (mode == "managed") {
					return nil, fmt.Errorf("no fixture backend for %+v", source)
				}
				return backend, nil
			}

			_, addStderr, err := fixture.execute("repo", "add", "--task-source", "beads", repo.path)
			require.NoError(t, err, "stderr: %s", addStderr)
			stdout, stderr, err := fixture.execute("status", "--no-truncate")

			require.NoError(t, err)
			assert.Empty(t, stderr)
			assert.Contains(t, stdout, item.ID)
			assert.Contains(t, stdout, item.Title)
		})
	}
}

func TestIntegrationWorkflowGigRegistrationFailureDoesNotPersistSource(t *testing.T) {
	for _, source := range []string{"gig", "unknown"} {
		t.Run(source, func(t *testing.T) {
			repo := aGitRepository("alpha")
			legacy := aGitRepository("legacy")
			fixture := newCommandWorkflow(t).withRepoDiscovery(repo, legacy)
			fixture.mustExecute("repo", "add", "--task-source", "beads", legacy.path)
			before := fixture.loadFinalRegistry()
			initErr := errors.New("gig initialization failed")
			fixture.options.Dependencies.InitializeGig = func(string, string) error { return initErr }
			stdout, _, err := fixture.execute("repo", "add", repo.path, "--task-source", source)
			require.Error(t, err)
			if source == "gig" {
				assert.ErrorIs(t, err, initErr)
			} else {
				assert.ErrorContains(t, err, "unsupported task source")
			}
			assert.Empty(t, stdout)
			assert.Equal(t, before, fixture.loadFinalRegistry())
			assert.Equal(t, []string{legacy.path}, fixture.beadsInspections, "only the Beads registration uses local discovery")
		})
	}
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
