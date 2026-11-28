//go:build integration

package cli_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/hea3ven/orpheus/internal/cli"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationWorkflowCrossRepositoryReadinessAgreesWithInitialDispatch(t *testing.T) {
	for _, scenario := range []string{"open", "in_progress", "closed", "missing", "unreadable", "unreadable detail", "unknown", "ambiguous"} {
		t.Run(scenario, func(t *testing.T) {
			dependencyID := "be-1"
			if scenario == "ambiguous" {
				dependencyID = "be-long-1"
			}
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			_, item := fixture.loadFinalTask(taskID)
			item.Relations = taskmodel.RelationSummary{Complete: true, DependencyIDs: []string{dependencyID}}
			// A consumer's embedded row is not authoritative for another repository.
			item.RelatedItems = []taskmodel.Task{aClosedTask(dependencyID)}
			fixture.backend.tasks[item.ID] = item
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			owner := newMemoryTaskBackend([]taskmodel.Task{taskWFTask(dependencyID, "Prerequisite", taskmodel.Status(scenario), taskmodel.IssueTypeEpic)})

			switch scenario {
			case "unreadable detail":
				owner.tasks[dependencyID] = aClosedTask(dependencyID)
			case "missing":
				delete(owner.tasks, dependencyID)
			}
			if scenario != "unknown" {
				registerExternalEligibilitySource(fixture, "beta", "be")
			}
			if scenario == "ambiguous" {
				registerExternalEligibilitySource(fixture, "gamma", "be-long")
			}
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				if source.Repository.ID == "alpha" {
					return crossRepositoryReadBackend{memoryTaskBackend: fixture.backend}, nil
				}
				if scenario == "unreadable" {
					return nil, errors.New("owner unavailable")
				}
				if scenario == "unreadable detail" {
					return crossRepositoryReadBackend{memoryTaskBackend: owner, getError: errors.New("reference detail unavailable")}, nil
				}
				return crossRepositoryReadBackend{memoryTaskBackend: owner}, nil
			}
			wantStatus := "needs_attention"
			if scenario == "open" || scenario == "in_progress" {
				wantStatus = "blocked"
			}
			if scenario == "closed" {
				wantStatus = "ready"
			}
			for _, args := range [][]string{
				{"status", "--full", "--json"},
				{"task", "list", "--repo", "alpha", "--json"},
				{"task", "list", "--repo", "alpha", "--query", item.ID, "--json"},
			} {
				stdout, _, err := fixture.execute(args...)
				if scenario == "unreadable" || scenario == "unreadable detail" {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				var rows []map[string]any
				require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
				found := false
				for _, row := range rows {
					if row["id"] == item.ID {
						assert.Equal(t, wantStatus, row["status"], "%v", args)
						found = true
					}
				}
				require.True(t, found, "consumer absent from %s", stdout)
				if args[0] == "task" {
					assert.Len(t, rows, 1, "remote context must not leak through output filters")
				}
			}
			stdout, _, err := fixture.execute("task", "show", item.ID, "--json")
			if scenario == "unreadable" || scenario == "unreadable detail" {
				require.Error(t, err)
				assert.Empty(t, stdout)
			} else {
				require.NoError(t, err)
				var shown map[string]any
				require.NoError(t, json.Unmarshal([]byte(stdout), &shown))
				assert.Equal(t, wantStatus, shown["status"])
				assert.Equal(t, []any{dependencyID}, shown["relationships"].(map[string]any)["dependencies"])
			}

			if scenario == "closed" {
				fixture.withAgentExitingWithoutCompletion(1)
			}
			_, _, err = fixture.execute("task", "run", item.ID)

			state, final := fixture.loadFinalTask(item.ID)
			if scenario == "closed" {
				require.NoError(t, err)
				assert.Len(t, state.Runs, 1)
				assert.Equal(t, taskmodel.StatusInProgress, final.Status)
			} else {
				require.Error(t, err)
				assert.Empty(t, state.Runs)
				assert.Empty(t, state.Events)
				assertInitialCheckoutUntouched(t, fixture, repo)
				assert.Equal(t, taskmodel.StatusOpen, final.Status)
			}
		})
	}
}

func TestIntegrationWorkflowCrossRepositoryParentReadinessAgreesWithDispatch(t *testing.T) {
	for _, scenario := range []string{"open", "in_progress", "closed", "missing", "unreadable", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newCommandWorkflow(t).withTaskRunner()
			taskID := fixture.withOpenTask()
			_, item := fixture.loadFinalTask(taskID)
			// Model a relationship imported from another task source.
			item.Relations.ParentID = "be-parent"
			fixture.backend.tasks[item.ID] = item
			repo := fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
			parent := taskWFTask("be-parent", "Parent", taskmodel.Status(scenario), taskmodel.IssueTypeEpic)
			beta := newMemoryTaskBackend([]taskmodel.Task{parent})
			if scenario == "missing" {
				delete(beta.tasks, parent.ID)
			}
			if scenario != "unknown" {
				registerExternalEligibilitySource(fixture, "beta", "be")
			}
			fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
				if source.Repository.ID == "alpha" {
					return crossRepositoryReadBackend{memoryTaskBackend: fixture.backend}, nil
				}
				if scenario == "unreadable" {
					return nil, errors.New("parent unavailable")
				}
				return crossRepositoryReadBackend{memoryTaskBackend: beta}, nil
			}
			want := "needs_attention"
			if scenario == "open" {
				want = "blocked"
			}
			if scenario == "in_progress" {
				want = "ready"
			}

			stdout, _, err := fixture.execute("task", "list", "--repo", "alpha", "--query", item.ID, "--json")
			if scenario == "unreadable" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			var rows []map[string]any
			require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
			require.Len(t, rows, 1)
			assert.Equal(t, want, rows[0]["status"])
			if scenario == "in_progress" {
				fixture.withAgentExitingWithoutCompletion(1)
			}
			_, _, err = fixture.execute("task", "run", item.ID)
			state, final := fixture.loadFinalTask(item.ID)
			if scenario == "in_progress" {
				require.NoError(t, err)
				assert.Len(t, state.Runs, 1)
				assert.Equal(t, taskmodel.StatusInProgress, final.Status)
			} else {
				require.Error(t, err)
				assert.Empty(t, state.Runs)
				assert.Empty(t, state.Events)
				assertInitialCheckoutUntouched(t, fixture, repo)
			}
		})
	}
}

func TestIntegrationWorkflowCrossRepositoryParentFailureDoesNotPreventInProgressRetry(t *testing.T) {
	fixture := newCommandWorkflow(t).withTaskRunner()
	fixture.backend = fixture.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	fixture.withMemoryWorktreeRepo(taskWorkflowRepoRoot, nil)
	beta := newMemoryTaskBackend([]taskmodel.Task{taskWFTask("be-parent", "Parent", taskmodel.StatusInProgress, taskmodel.IssueTypeEpic)})
	registerExternalEligibilitySource(fixture, "beta", "be")
	unavailable := false
	fixture.options.Dependencies.TaskBackendFactory = func(source taskmodel.RepositorySource) (taskmodel.ReadBackend, error) {
		if source.Repository.ID == "alpha" {
			return crossRepositoryReadBackend{memoryTaskBackend: fixture.backend}, nil
		}
		if unavailable {
			return nil, errors.New("parent unavailable")
		}
		return crossRepositoryReadBackend{memoryTaskBackend: beta}, nil
	}
	taskID := fixture.createOpenTask("Child", "--parent", "be-parent")
	failure := errors.New("implementation failed")
	fixture.withFailingAgent(failure)
	_, _, err := fixture.execute("task", "run", taskID)
	require.ErrorIs(t, err, failure)
	before, _ := fixture.loadFinalTask(taskID)
	unavailable = true
	fixture.withAgentExitingWithoutCompletion(1)

	_, _, err = fixture.execute("task", "run", taskID)

	require.NoError(t, err)
	after, final := fixture.loadFinalTask(taskID)
	require.Len(t, after.Runs, 2)
	assert.Equal(t, before.Runs[0], after.Runs[0])
	assert.Equal(t, taskmodel.StatusInProgress, final.Status)
}

// registerExternalEligibilitySource installs the source's repository through the CLI.
// The caller controls which external task facts are readable from that source.
func registerExternalEligibilitySource(f *taskWorkflowFixture, name, prefix string) {
	f.t.Helper()
	repo := aGitRepository(name)
	f.withRepoDiscovery(repo)
	terminal := f.options.Dependencies.Terminal
	f.options.Dependencies.Terminal = cli.TerminalCapabilities{}
	defer func() { f.options.Dependencies.Terminal = terminal }()
	f.mustExecute("repo", "add", "--task-source", "beads", "--prefix", prefix, repo.path)
}
