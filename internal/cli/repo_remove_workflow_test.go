//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type repositoryRemovalGit struct {
	cleanupIdentity
	fixture       *workflowFixture
	worktrees     map[string]tasktarget.ClosedTaskWorktreeOutcome
	unsafe        map[string]string
	fail          map[string]string
	removed       []string
	discoverError error
	discoveries   int
}

func (g *repositoryRemovalGit) ReadDir(string) ([]fs.DirEntry, error) { return nil, nil }
func (g *repositoryRemovalGit) PathMode(path string) (fs.FileMode, error) {
	id := filepath.Base(path)
	if reason := g.unsafe[id]; reason != "" {
		return 0, errors.New(reason)
	}
	if g.worktrees[id] != tasktarget.ClosedTaskWorktreeEligible {
		return 0, fs.ErrNotExist
	}
	return fs.ModeDir, nil
}

func (g *repositoryRemovalGit) Worktrees(context.Context, string) ([]gitmeta.Worktree, error) {
	g.fixture.assertMutationLockHeld()
	g.discoveries++
	if g.discoverError != nil {
		return nil, g.discoverError
	}
	var result []gitmeta.Worktree
	for id, st := range g.worktrees {
		if st == tasktarget.ClosedTaskWorktreeAbsent {
			continue
		}
		path, err := g.fixture.paths.DataPath("repos/alpha/worktrees/" + id)
		require.NoError(g.fixture.t, err)
		result = append(result, gitmeta.Worktree{Path: path, Branch: "orpheus/" + id})
	}
	return result, nil
}

func (g *repositoryRemovalGit) RemoveWorktree(_ context.Context, _, path string) error {
	g.fixture.assertMutationLockHeld()
	id := filepath.Base(path)
	if reason := g.fail[id]; reason != "" {
		return errors.New(reason)
	}
	g.removed = append(g.removed, id)
	g.worktrees[id] = tasktarget.ClosedTaskWorktreeAbsent
	return nil
}

func newRepositoryRemovalFixture(t *testing.T, repo registry.Repo) (*workflowFixture, *repositoryRemovalGit, *ownershipAuthoringBackend) {
	t.Helper()
	f := newCommandWorkflow(t)
	beta := repositoryRemovalNeighbor()
	if strings.HasPrefix(repo.Path, f.dataRoot+"/") {
		// A checkout under the owned data tree is a malformed persisted registration.
		f.withRegisteredRepos(repo, beta)
	} else {
		alphaGit := gitRepositoryFixture{name: repo.ID, path: repo.Path, defaultBranch: repo.DefaultBranch}
		betaGit := gitRepositoryFixture{name: beta.ID, path: beta.Path, defaultBranch: beta.DefaultBranch}
		discovery := f.withRepoDiscovery(alphaGit, betaGit)
		discovery.withLocalBeads(betaGit, beta.Prefix())
		if repo.Source() == "beads" && repo.StorageMode() == "local" {
			discovery.withLocalBeads(alphaGit, repo.Prefix())
		}
		f.mustExecute("repo", "add", "--task-source", repo.Source(), "--prefix", repo.Prefix(), repo.Path)
		f.mustExecute("repo", "add", "--task-source", "beads", beta.Path)
	}
	backend := newOwnershipAuthoringBackend(anOpenTask("a-open"), aClosedTask("a-closed"))
	g := &repositoryRemovalGit{fixture: f, worktrees: map[string]tasktarget.ClosedTaskWorktreeOutcome{
		"a-open": tasktarget.ClosedTaskWorktreeEligible, "a-closed": tasktarget.ClosedTaskWorktreeEligible, "a-orphan": tasktarget.ClosedTaskWorktreeEligible,
	}, unsafe: make(map[string]string), fail: make(map[string]string)}
	f.options.Dependencies.TaskBackendFactory = func(source task.RepositorySource) (task.ReadBackend, error) {
		f.assertMutationLockHeld()
		if source.Repository.ID == repo.ID {
			if repo.StorageMode() == "local" {
				assert.Equal(t, repo.Path, source.BackendDir)
			}
			return backend, nil
		}
		return newOwnershipAuthoringBackend(anOpenTask("beta-work")), nil
	}
	f.options.Dependencies.RepositoryRemovalGit = g
	f.options.Dependencies.ProcessProbe = func(int) (agentexec.ProcessLiveness, error) {
		t.Fatal("removal must not probe processes")
		return "", nil
	}
	for _, rel := range []string{"repos/alpha/tasks/a-open.yaml", "repos/alpha/" + repo.Source() + "/owned.yaml", "repos/alpha/sessions/a-open/session.yaml", "repos/beta/tasks/beta-work.yaml", "repos/beta/sessions/beta-work/keep.yaml", "repos/alphabet/tasks/keep.yaml", "repos/alphabet/sessions/keep/keep.yaml"} {
		if rel == "repos/alpha/tasks/a-open.yaml" {
			require.NoError(t, f.paths.WriteDataYAML(rel, taskstate.TaskState{Work: &workmodel.State{RepositoryID: "alpha", TaskID: "a-open", Version: 1}}))
		} else {
			require.NoError(t, f.paths.WriteDataYAML(rel, map[string]string{"keep": rel}))
		}
	}
	_, err := f.paths.EnsureDataDir("repos/alpha/sessions/a-closed")
	require.NoError(t, err)
	return f, g, backend
}

func repositoryRemovalNeighbor() registry.Repo {
	repo := aRegisteredRepo("beta")
	repo.TaskSource = "beads"
	return repo
}

func removableRepository() registry.Repo {
	repo := aRegisteredRepo("alpha")
	repo.BeadsPrefix = "a"
	return repo
}

func assertRemovalLockReleased(t *testing.T, f *workflowFixture) {
	t.Helper()
	require.NoError(t, state.WithGlobalMutationLock(f.paths, "after removal", func() error { return nil }))
}

func assertRemovalDataRetained(t *testing.T, f *workflowFixture, repo registry.Repo) {
	t.Helper()
	assert.Len(t, f.loadFinalRegistry().Repos, 2)
	var taskDocument taskstate.TaskState
	require.NoError(t, f.paths.ReadDataYAML("repos/alpha/tasks/a-open.yaml", &taskDocument))
	require.NotNil(t, taskDocument.Work)
	assert.Equal(t, "alpha", taskDocument.Work.RepositoryID)
	var owned map[string]string
	rel := "repos/alpha/" + repo.Source() + "/owned.yaml"
	require.NoError(t, f.paths.ReadDataYAML(rel, &owned))
	assert.Equal(t, map[string]string{"keep": rel}, owned)

	assertRemovalLockReleased(t, f)
}

func TestIntegrationWorkflowRepositoryRemovalDeletesOwnedDataAndAllowsFreshRegistration(t *testing.T) {
	for _, kind := range []string{"gig", "managed beads", "local beads"} {
		t.Run(kind, func(t *testing.T) {
			repo := removableRepository()
			token := repo.ID
			switch kind {
			case "gig":
				repo.TaskSource, repo.TaskMode, repo.TaskPrefix, repo.BeadsMode, repo.BeadsPrefix = "gig", "managed", "a", "", ""
			case "managed beads":
				repo.BeadsMode, token = registry.BeadsModeManaged, repo.Name
			case "local beads":
				token = repo.Prefix()
			}
			f, g, backend := newRepositoryRemovalFixture(t, repo)
			// Stale running facts do not introduce an active-execution gate.
			store := workfixture.NewStore(f.paths)
			run, err := store.SeedImplementation(repo.ID, "a-open", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repo.Path, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "pi", Branch: "main", Worktree: repo.Path})
			require.NoError(t, err)
			_, err = seedFixtureUsage(store, repo.ID, "a-open", run.Attempt, taskstate.RecordRunUsageOptions{
				Usage:        &taskstate.AgentUsage{InputTokens: 100, OutputTokens: 40, TotalTokens: 140},
				UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured},
			})
			require.NoError(t, err)
			history := readerDeliveredHistory(t, repo.ID, "a-closed", repo.Path, "orpheus/a-closed", workflowTime("2026-07-07T10:00:00Z"))
			saveReaderHistory(t, f, history)
			stdout, _, err := f.execute("__complete", "repo", "remove", "a")
			require.NoError(t, err)
			assert.Contains(t, stdout, "alpha\talpha")
			assert.Zero(t, g.discoveries, "completion is read-only")

			stdout, _, err = f.execute("repo", "remove", token)

			require.NoError(t, err)
			assert.Contains(t, stdout, "Removed repository")
			assert.ElementsMatch(t, []string{"a-open", "a-closed", "a-orphan"}, g.removed)
			assert.Equal(t, []registry.Repo{repositoryRemovalNeighbor()}, f.loadFinalRegistry().Repos)
			for _, rel := range []string{"repos/alpha/tasks/a-open.yaml", "repos/alpha/tasks/a-closed.yaml", "repos/alpha/" + repo.Source() + "/owned.yaml", "repos/alpha/sessions/a-open/session.yaml"} {
				var value any
				assert.ErrorIs(t, f.paths.ReadDataYAML(rel, &value), os.ErrNotExist)
			}
			_, err = f.paths.ListDataFiles("repos/alpha/sessions/a-closed")
			assert.ErrorIs(t, err, os.ErrNotExist)
			for _, rel := range []string{"repos/beta/tasks/beta-work.yaml", "repos/beta/sessions/beta-work/keep.yaml", "repos/alphabet/tasks/keep.yaml", "repos/alphabet/sessions/keep/keep.yaml"} {
				var value map[string]string
				require.NoError(t, f.paths.ReadDataYAML(rel, &value))
				assert.Equal(t, map[string]string{"keep": rel}, value)
			}
			assert.Zero(t, backend.mutationCount(), "task-source tasks and relationships are not rewritten")
			assertRemovalLockReleased(t, f)

			discovery := f.withRepoDiscovery(gitRepositoryFixture{name: "alpha", path: repo.Path, defaultBranch: "main"})
			_, _, err = discovery.execute("repo", "add", repo.Path, "--prefix", "fresh")
			require.NoError(t, err)
			reg := f.loadFinalRegistry()
			require.Len(t, reg.Repos, 2)
			assert.Equal(t, "fresh", reg.Repos[1].Prefix())
		})
	}
}

func TestIntegrationWorkflowRepositoryRemovalRefusesBeforeCleanupAndReleasesLock(t *testing.T) {
	for _, scenario := range []string{"unknown", "locked", "references", "read failure", "discovery failure", "unsafe", "checkout in data"} {
		t.Run(scenario, func(t *testing.T) {
			repo := removableRepository()
			if scenario == "checkout in data" {
				repo.Path = commandWorkflowRoot(t) + "/data" + "/repos/alpha/checkout"
			}
			f, g, backend := newRepositoryRemovalFixture(t, repo)
			token := repo.ID
			failure := errors.New("source or discovery unavailable")
			var release func()
			execute := f.execute
			switch scenario {
			case "unknown":
				token = "missing"
			case "locked":
				release = holdMutationLock(t, f.paths)
				execute = f.executeContended
			case "references":
				backend.tasks["a-open"] = task.Task{ID: "a-open", Relations: task.RelationSummary{Complete: true, DependencyIDs: []string{"beta-work"}}}
			case "read failure":
				backend.listError = failure
			case "discovery failure":
				g.discoverError = failure
			case "unsafe":
				g.unsafe["a-orphan"] = "foreign worktree"
			}
			stdout, _, err := execute("repo", "remove", token)
			require.Error(t, err)
			assert.Empty(t, stdout)
			assert.Empty(t, g.removed)
			if scenario == "read failure" || scenario == "discovery failure" {
				assert.ErrorIs(t, err, failure)
			}
			if scenario == "unknown" || scenario == "locked" {
				assert.Zero(t, backend.listCalls)
				assert.Zero(t, g.discoveries)
			}
			if release != nil {
				release()
			}
			assertRemovalDataRetained(t, f, repo)
			if scenario == "references" {
				assert.ErrorContains(t, err, "alpha/a-open depends on beta/beta-work")
				assert.ErrorContains(t, err, "remove these relationships before deleting")
				assert.Zero(t, backend.mutationCount())
			}
		})
	}
}

func TestIntegrationWorkflowRepositoryRemovalRetainsRecordsOnPartialWorktreeFailureAndRetries(t *testing.T) {
	repo := removableRepository()
	f, g, _ := newRepositoryRemovalFixture(t, repo)
	g.fail["a-open"], g.fail["a-orphan"] = "contains modified files", "Git registration requires repair"

	stdout, _, err := f.execute("repo", "remove", repo.ID)

	require.Error(t, err)
	assert.Empty(t, stdout)
	assert.Equal(t, []string{"a-closed"}, g.removed)
	for _, text := range []string{"a-open", "modified files", "a-orphan", "Git registration", "retry", "retained"} {
		assert.ErrorContains(t, err, text)
	}
	assertRemovalDataRetained(t, f, repo)
	clear(g.fail)
	stdout, _, err = f.execute("repo", "remove", repo.ID)
	require.NoError(t, err)
	assert.Contains(t, stdout, "Removed repository")
	assert.ElementsMatch(t, []string{"a-closed", "a-open", "a-orphan"}, g.removed)
	assert.Equal(t, []registry.Repo{repositoryRemovalNeighbor()}, f.loadFinalRegistry().Repos)
	assertRemovalLockReleased(t, f)
}

func TestIntegrationWorkflowRepositoryRemovalReportsDataAndRegistryPersistenceRecovery(t *testing.T) {
	for _, stage := range []string{"data", "registry local", "registry managed"} {
		t.Run(stage, func(t *testing.T) {
			repo := removableRepository()
			if stage == "registry managed" {
				repo.BeadsMode = registry.BeadsModeManaged
			}
			f, g, backend := newRepositoryRemovalFixture(t, repo)
			failure := errors.New("storage denied")
			if stage == "data" {
				require.NoError(t, state.SetMemoryDataRemoveError(f.paths, func(string) error { return failure }))
			} else {
				require.NoError(t, state.SetMemoryDataWriteError(f.paths, func(rel string, _ []byte) error {
					if rel == "registry.yaml" {
						return failure
					}
					return nil
				}))
			}
			stdout, _, err := f.execute("repo", "remove", repo.ID)
			require.ErrorIs(t, err, failure)
			assert.Empty(t, stdout)
			assert.Len(t, g.removed, 3)
			assert.Len(t, f.loadFinalRegistry().Repos, 2)
			assert.ErrorContains(t, err, "registration")
			assert.ErrorContains(t, err, "retry")
			if stage == "data" {
				assertRemovalDataRetained(t, f, repo)
			} else {
				var value any
				assert.ErrorIs(t, f.paths.ReadDataYAML("repos/alpha/tasks/a-open.yaml", &value), os.ErrNotExist)
			}
			assertRemovalLockReleased(t, f)
			require.NoError(t, state.SetMemoryDataRemoveError(f.paths, nil))
			require.NoError(t, state.SetMemoryDataWriteError(f.paths, nil))
			if stage == "registry managed" {
				assert.ErrorContains(t, err, "manually remove only this entry")
				backend.listError = os.ErrNotExist
				_, _, err = f.execute("repo", "remove", repo.ID)
				require.ErrorIs(t, err, os.ErrNotExist)
				assert.ErrorContains(t, err, "cannot complete cross-repository relationship check")
				assert.Len(t, f.loadFinalRegistry().Repos, 2)
				return
			}
			_, _, err = f.execute("repo", "remove", repo.ID)
			require.NoError(t, err, "local Beads remains readable after data deletion")
			assert.Equal(t, []registry.Repo{repositoryRemovalNeighbor()}, f.loadFinalRegistry().Repos)
		})
	}
}

func TestIntegrationWorkflowRepositoryRemovalChecksAllDirectionsAndRelationshipCompleteness(t *testing.T) {
	t.Run("refuses cross-repository dependencies and epic membership in both directions", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			relations task.RelationSummary
			want      []string
		}{
			{"outgoing dependency", task.RelationSummary{DependencyIDs: []string{"beta-2"}}, []string{"alpha/a-closed depends on beta/beta-2"}},
			{"incoming dependency", task.RelationSummary{DependentIDs: []string{"beta-2"}}, []string{"beta/beta-2 depends on alpha/a-closed"}},
			{"outgoing epic membership", task.RelationSummary{ParentID: "beta-2"}, []string{"alpha/a-closed belongs to epic beta/beta-2"}},
			{"incoming epic membership", task.RelationSummary{ChildIDs: []string{"beta-2"}}, []string{"beta/beta-2 belongs to epic alpha/a-closed"}},
		} {
			for _, target := range []string{"alpha", "beta"} {
				t.Run(tc.name+"/remove "+target, func(t *testing.T) {
					repo := removableRepository()
					f, g, alphaBackend := newRepositoryRemovalFixture(t, repo)
					relations := tc.relations
					relations.Complete = true
					alphaBackend.tasks["a-closed"] = task.Task{ID: "a-closed", Status: task.StatusClosed, Relations: relations}

					stdout, _, err := f.execute("repo", "remove", target)

					require.Error(t, err)
					assert.Empty(t, stdout)
					assert.Empty(t, g.removed)
					for _, want := range tc.want {
						assert.ErrorContains(t, err, want)
					}
					assert.ErrorContains(t, err, "remove these relationships before deleting the repository")
					assertRemovalDataRetained(t, f, repo)
					for _, rel := range []string{"repos/beta/tasks/beta-work.yaml", "repos/beta/sessions/beta-work/keep.yaml"} {
						var preserved map[string]string
						require.NoError(t, f.paths.ReadDataYAML(rel, &preserved))
						assert.Equal(t, map[string]string{"keep": rel}, preserved)
					}
				})
			}
		}
	})

	t.Run("completes partial list relationships via detail read and fails closed on unreadable or unknown relationships", func(t *testing.T) {
		failure := errors.New("relationship read unavailable")
		for _, scenario := range []string{"partial inventory completes", "factory failure", "detail failure", "incomplete detail", "unknown relationship"} {
			t.Run(scenario, func(t *testing.T) {
				repo := removableRepository()
				f, g, _ := newRepositoryRemovalFixture(t, repo)
				localItem := task.Task{ID: "a-open", Relations: task.RelationSummary{Complete: true, ParentID: "a-epic", DependencyIDs: []string{"a-closed"}}}
				listedItem := localItem
				detailItem := localItem
				var getErr error
				switch scenario {
				case "partial inventory completes":
					listedItem.Relations.Complete = false
				case "detail failure":
					listedItem.Relations.Complete = false
					getErr = failure
				case "incomplete detail":
					listedItem.Relations.Complete = false
					detailItem.Relations.Complete = false
				case "unknown relationship":
					listedItem.Relations.ParentID = "unknown-2"
				}
				f.options.Dependencies.TaskBackendFactory = func(source task.RepositorySource) (task.ReadBackend, error) {
					if source.Repository.ID == "beta" {
						return newOwnershipAuthoringBackend(), nil
					}
					if scenario == "factory failure" {
						return nil, failure
					}
					return removalDetailBackend{listed: []task.Task{listedItem}, detail: detailItem, getErr: getErr}, nil
				}

				_, _, err := f.execute("repo", "remove", repo.ID)

				if scenario == "partial inventory completes" {
					require.NoError(t, err)
					assert.ElementsMatch(t, []string{"a-open", "a-closed", "a-orphan"}, g.removed)
					return
				}
				require.ErrorContains(t, err, "cannot complete cross-repository relationship check")
				assert.ErrorContains(t, err, "repair task-source reads before retrying")
				if scenario == "factory failure" || scenario == "detail failure" {
					assert.ErrorIs(t, err, failure)
				}
				assert.Empty(t, g.removed)
				assertRemovalDataRetained(t, f, repo)
			})
		}
	})
}

type removalDetailBackend struct {
	listed []task.Task
	detail task.Task
	getErr error
}

func (b removalDetailBackend) List(context.Context) ([]task.Task, error) { return b.listed, nil }
func (b removalDetailBackend) Get(context.Context, string) (task.Task, error) {
	return b.detail, b.getErr
}
