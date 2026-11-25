//go:build integration

package cli_test

import (
	"context"
	"errors"
	"fmt"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workfixture"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/registry"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	taskWorkflowConfigRoot = "/fixture/task-workflow/xdg-config/orpheus"
	taskWorkflowDataRoot   = "/fixture/task-workflow/xdg-data/orpheus"
	taskWorkflowRepoRoot   = "/fixture/task-workflow/repos/alpha"
)

type taskWorkflowFixture struct {
	*workflowFixture
	taskStore          workfixture.Store
	backend            *memoryTaskBackend
	git                *memoryDispatchGit
	agent              *semanticAgentLauncher
	probedPIDs         map[int]int
	initialTasks       map[string]taskmodel.Task
	reviewPipelineRuns int
}

func newTaskWorkflowFixture(t *testing.T, tasks ...taskmodel.Task) *taskWorkflowFixture {
	t.Helper()
	fixture := newUnregisteredTaskWorkflowFixture(t, tasks...)
	fixture.withRegisteredRepos(taskWorkflowRepository())
	return fixture
}

func newUnregisteredTaskWorkflowFixture(t *testing.T, tasks ...taskmodel.Task) *taskWorkflowFixture {
	t.Helper()
	base := newWorkflowFixture(t, taskWorkflowConfigRoot, taskWorkflowDataRoot)
	base.mustRemainOffDisk(taskWorkflowRepoRoot)
	backend := newMemoryTaskBackend(tasks)
	git := newMemoryDispatchGit()
	fixture := &taskWorkflowFixture{
		workflowFixture: base,
		taskStore:       workfixture.NewStore(base.paths),
		backend:         backend,
		git:             git,
		probedPIDs:      make(map[int]int),
		initialTasks:    make(map[string]taskmodel.Task, len(tasks)),
	}
	for _, item := range tasks {
		fixture.initialTasks[item.ID] = item.Clone()
	}
	launcher := &semanticAgentLauncher{options: &fixture.options, nextPID: 4242}
	fixture.agent = launcher
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
	fixture.options.Dependencies.TaskBackendFactory = func(taskmodel.RepositorySource) (taskmodel.ReadBackend, error) { return backend, nil }
	fixture.options.Dependencies.DispatchGit = git
	fixture.options.Dependencies.OutputGit = git
	fixture.options.Dependencies.FinalizationGit = git
	fixture.options.Dependencies.AgentGit = git
	fixture.options.Dependencies.ReviewCandidateGit = git
	fixture.options.Dependencies.AgentLauncher = launcher
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "not supplied by scenario"}}
	}
	fixture.options.Dependencies.ProcessProbe = func(pid int) (agentexec.ProcessLiveness, error) {
		return agentexec.ProcessUnknown, fmt.Errorf("unexpected process probe for PID %d", pid)
	}
	fixture.options.Dependencies.ReviewPipeline = func(review.PipelineRunOptions) (review.PipelineOutcome, error) {
		return review.PipelineOutcome{}, errors.New("unexpected review pipeline invocation")
	}
	t.Cleanup(func() {
		assert.Empty(t, launcher.outcomes, "all scripted agent outcomes must be consumed")
	})

	return fixture
}

// withOpenTask registers Alpha and creates a task through the CLI on a fresh fixture.
func (f *taskWorkflowFixture) withOpenTask() string {
	f.t.Helper()
	f.backend = f.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	f.mustExecute("task", "create", "--repo", "alpha", "--title", "An open task",
		"--description", "Make the requested change.", "--acceptance", "The change is ready for review.")
	tasks, err := f.backend.List(f.t.Context())
	require.NoError(f.t, err)
	require.Len(f.t, tasks, 1, "task create must provide one task to run")
	return tasks[0].ID
}

func (f *taskWorkflowFixture) expectedTarget(taskID string) (string, string) {
	f.t.Helper()
	worktree, err := f.paths.DataPath(filepath.Join("repos", "alpha", "worktrees", taskID))
	require.NoError(f.t, err, "resolve expected worktree")
	return "orpheus/" + taskID, worktree
}

func (f *taskWorkflowFixture) loadFinalTask(taskID string) (taskstate.TaskState, taskmodel.Task) {
	f.t.Helper()
	localState, err := f.taskStore.Load("alpha", taskID)
	require.NoError(f.t, err, "load task state for %s", taskID)
	item, err := f.backend.Get(context.Background(), taskID)
	require.NoError(f.t, err, "load task %s", taskID)
	return localState, item
}

func (f *taskWorkflowFixture) loadFinalTaskIDs() []string {
	f.t.Helper()
	items, err := f.backend.List(context.Background())
	require.NoError(f.t, err, "list final tasks")
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	return ids
}

func (f *taskWorkflowFixture) withRealReviewPipeline() {
	f.t.Helper()
	f.options.Dependencies.ReviewEffects.CaptureCandidate = func(context.Context, string, review.CommittedCandidate, *slog.Logger, ...slog.Attr) (review.CandidateCheck, error) {
		return func() error { return nil }, nil
	}
	f.options.Dependencies.ReviewStatus = func(context.Context, string) (string, error) {
		return "?? reviewed.txt\n", nil
	}
	f.options.Dependencies.ReviewPipeline = func(opts review.PipelineRunOptions) (review.PipelineOutcome, error) {
		f.reviewPipelineRuns++
		return review.RunPipeline(opts)
	}
}

func (f *taskWorkflowFixture) configureImplementer(name string, profile agent.Profile) {
	f.t.Helper()
	f.configureAgentProfiles(agent.AgentDefaults{Implementer: name}, map[string]agent.Profile{name: profile})
}

func (f *taskWorkflowFixture) configureAgentProfiles(defaults agent.AgentDefaults, profiles map[string]agent.Profile) {
	f.t.Helper()
	configured := make(map[string]any, len(profiles))
	for name, profile := range profiles {
		configured[name] = map[string]any{
			"command": profile.Command, "args": profile.Args, "interactive": profile.Interactive,
			"harness": profile.Harness, "model": profile.Model, "thinking": profile.Thinking, "prompt_append": profile.PromptAppend,
		}
	}
	f.config["agents"] = map[string]any{
		"defaults": defaults,
		"profiles": configured,
	}
	f.saveConfig()
}

func (f *taskWorkflowFixture) configureReviewPipeline(name string, steps []review.Step) {
	f.t.Helper()
	f.config["reviews"] = map[string]any{
		"default_pipeline": name,
		"pipelines":        map[string]any{name: map[string]any{"steps": steps}},
	}
	f.saveConfig()
}

func (f *taskWorkflowFixture) seedRunningAttempt(taskID string, supervisorPID, childPID int) {
	f.t.Helper()
	branch, worktree := f.expectedTarget(taskID)
	item := f.backend.tasks[taskID]
	item.Metadata = taskmodel.Metadata{taskmodel.MetadataBranch: branch, taskmodel.MetadataWorktree: worktree}
	f.backend.tasks[taskID] = item
	setup, err := f.git.SetupTaskWorktree(context.Background(), gitmeta.TaskWorktreeOptions{
		RepoID: "alpha", RepoName: "Alpha Repo", RepoPath: taskWorkflowRepoRoot,
		DefaultBranch: "main", TaskID: taskID, Branch: branch, Paths: f.paths,
	})
	require.NoError(f.t, err, "seed worktree")
	_, err = f.git.PrepareBaseline(context.Background(), worktree, branch, "refs/orpheus/fixture-baseline", nil)
	require.NoError(f.t, err)

	run, err := f.taskStore.SeedImplementation("alpha", taskID, implementation.Reservation{Context: &workmodel.WorkContext{Directory: worktree, TaskBranch: branch, CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: setup.StartingCommit, Tree: "initial-tree"}},
		Agent: "recorder", Branch: branch, Worktree: worktree, WorkDirectory: worktree, SupervisorPID: supervisorPID,
		BaselineCommit: setup.StartingCommit,
	})
	require.NoError(f.t, err, "seed running attempt")
	_, err = seedFixtureChildPID(f.taskStore, "alpha", taskID, run.Attempt, childPID)
	require.NoError(f.t, err, "seed child PID")
}

func taskWorkflowRepository() registry.Repo {
	return registry.Repo{ID: "alpha", Name: "Alpha Repo", Path: taskWorkflowRepoRoot, DefaultBranch: "main", BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "op"}
}
