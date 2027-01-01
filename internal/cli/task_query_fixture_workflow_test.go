//go:build workflow

package cli_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/stretchr/testify/require"
)

type taskWorkflowRepo struct {
	id            string
	name          string
	prefix        string
	defaultBranch string
	path          string
	aliases       map[string]string
}

func taskWorkflowRepoSpec(id, name, prefix string) taskWorkflowRepo {
	return taskWorkflowRepo{id: id, name: name, prefix: prefix, defaultBranch: "main", path: "/fixture/repos/" + id}
}

func registryStoreForWorkflow(t *testing.T, fixture *workflowFixture) registry.Store {
	t.Helper()
	return registry.NewStore(fixture.paths)
}

func registryRepoWithPath(id, name, path, prefix string) registry.Repo {
	return registry.Repo{ID: id, Name: name, Path: path, DefaultBranch: "main", BeadsMode: registry.BeadsModeLocal, BeadsPrefix: prefix}
}

func registryRepoWithoutTaskSource(id, name string) registry.Repo {
	return registry.Repo{ID: id, Name: name, Path: "/fixture/repos/" + id}
}

func saveTaskWorkflowRepos(t *testing.T, fixture *workflowFixture, repos ...taskWorkflowRepo) map[string]string {
	t.Helper()
	registryRepos := make([]registry.Repo, 0, len(repos))
	pathsByID := make(map[string]string, len(repos))
	for _, repo := range repos {
		if repo.defaultBranch == "" {
			repo.defaultBranch = "main"
		}
		if repo.path == "" {
			repo.path = "/fixture/repos/" + repo.id
		}
		registryRepos = append(registryRepos, registry.Repo{
			ID:                    repo.id,
			Name:                  repo.name,
			Path:                  repo.path,
			DefaultBranch:         repo.defaultBranch,
			BeadsMode:             registry.BeadsModeLocal,
			BeadsPrefix:           repo.prefix,
			ReviewPipelineAliases: repo.aliases,
		})
		pathsByID[repo.id] = repo.path
	}
	require.NoError(t, registry.NewStore(fixture.paths).Save(registry.Registry{Repos: registryRepos}))
	return pathsByID
}

func taskWFTask(id, title string, status taskmodel.Status, issueType taskmodel.IssueType, opts ...func(*taskmodel.Task)) taskmodel.Task {
	item := taskmodel.Task{ID: id, Title: title, Status: status, IssueType: issueType}
	for _, opt := range opts {
		opt(&item)
	}
	return item
}

func taskWFPriority(priority int) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) { item.Priority = priority }
}

func taskWFExternalRef(value string) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) { item.ExternalRef = value }
}

func taskWFDetails(description, design, acceptance string) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) {
		item.Description = description
		item.Design = design
		item.AcceptanceCriteria = acceptance
	}
}

func taskWFLabels(labels ...string) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) { item.Labels = append([]string{}, labels...) }
}

func taskWFMetadata(values map[string]string) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) { item.Metadata = taskmodel.Metadata(values).Clone() }
}

func taskWFParent(parentID string) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) { item.Relations.ParentID = parentID }
}

func taskWFBlocks(ids ...string) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) {
		item.Relations.DependencyIDs = append([]string{}, ids...)
		item.Relations.BlockedByCount = len(ids)
	}
}

func taskWFCreated(value string) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) { item.CreatedAt = taskWFTimePtr(value) }
}

func taskWFUpdated(value string) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) { item.UpdatedAt = taskWFTimePtr(value) }
}

func taskWFClosed(value string) func(*taskmodel.Task) {
	return func(item *taskmodel.Task) { item.ClosedAt = taskWFTimePtr(value) }
}

func taskWFTimePtr(value string) *time.Time {
	parsed := workflowTime(value)
	return &parsed
}

func (b workflowReadBackend) ListFiltered(_ context.Context, filter taskmodel.ListFilter) ([]taskmodel.Task, error) {
	b.reads.record(b.directory, "list_filtered", strings.TrimSpace(filter.ParentID))
	if b.result.err != nil {
		return nil, b.result.err
	}
	filter, err := filter.Normalized()
	if err != nil {
		return nil, err
	}
	items := make([]taskmodel.Task, 0, len(b.result.tasks))
	for _, item := range b.result.tasks {
		if filter.Matches(item) {
			items = append(items, item.Clone())
		}
	}
	return items, nil
}

func writeMismatchedTaskState(t *testing.T, fixture *workflowFixture, repoID, taskID string) {
	t.Helper()
	rel := filepath.Join("repos", repoID, "tasks", taskID+".yaml")
	require.NoError(t, fixture.paths.WriteDataYAML(rel, taskstate.TaskState{Work: &work.State{RepositoryID: "wrong", TaskID: taskID}}))
}

func seedWorkflowRun(t *testing.T, fixture *workflowFixture, repoID, taskID string) taskstate.RunAttempt {
	t.Helper()
	run, err := workfixture.NewStore(fixture.paths).SeedImplementation(repoID, taskID, implementation.Reservation{
		Context: &work.WorkContext{
			Directory:     "/fixture/work",
			TaskBranch:    "task-branch",
			CheckpointRef: "refs/orpheus/fixture-baseline",
			Baseline:      work.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"},
		},
		Agent: "recorder",
	})
	require.NoError(t, err)
	return run
}

func failTaskStateInventory(t *testing.T, fixture *workflowFixture, repoID, message string) {
	t.Helper()
	target := "repos/" + repoID + "/tasks"
	require.NoError(t, state.SetMemoryDataListError(fixture.paths, func(rel string) error {
		if rel == target {
			return errors.New(message)
		}
		return nil
	}))
}

// recordStatsRun supplies one historical execution to the stats reader. No live agent is needed.
func (f *workflowFixture) recordStatsRun(repo, id, harness, model string, start, end time.Time, facts taskstate.RecordRunUsageOptions) {
	f.t.Helper()
	store := workfixture.NewStoreWithClock(f.paths, func() time.Time { return start })
	args := []string{"--model", model}
	if harness == "codex" {
		args = append([]string{"exec"}, args...)
	}
	run, err := store.SeedImplementation("alpha", id, implementation.Reservation{
		Context: &work.WorkContext{Directory: repo, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: work.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Profile: harness + "-profile", Harness: harness, Model: model, Command: harness, Args: args, Branch: "main", Worktree: repo,
	})
	require.NoError(f.t, err)
	_, err = store.SupplementUsage(run.Address, facts)
	require.NoError(f.t, err)
	_, err = store.ObserveProcess(run.Address, &work.ExitedProcess{Code: fixtureExitCode(0), At: end}, 0)
	require.NoError(f.t, err)
}

func setupTaskShowReviewWorkflowRepo(t *testing.T, fixture *workflowFixture, taskID string, status taskmodel.Status) string {
	t.Helper()

	repos := saveTaskWorkflowRepos(t, fixture, taskWorkflowRepoSpec("alpha", "Alpha Repo", "op"))
	repoPath := repos["alpha"]
	withWorkflowSources(t, fixture, map[string]taskSourceResult{repoPath: {tasks: []taskmodel.Task{
		taskWFTask(taskID, "Ready for review show", status, taskmodel.IssueTypeTask, taskWFPriority(1), taskWFMetadata(map[string]string{taskmodel.MetadataBranch: "main", taskmodel.MetadataWorktree: repoPath})),
	}}})
	return repoPath
}
