//go:build integration

package cli_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/hea3ven/orpheus/internal/workfixture"
	"io"
	"log/slog"
	"path/filepath"
	"slices"

	"github.com/hea3ven/orpheus/internal/agent"
	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/registry"
	taskmodel "github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const taskWorkflowRepoRoot = "/fixture/task-workflow/repos/alpha"

type taskWorkflowFixture struct {
	*workflowFixture
	taskStore  workfixture.Store
	backend    *memoryTaskBackend
	agent      *semanticAgentLauncher
	probedPIDs map[int]int
}

func (base *workflowFixture) withTaskRunner() *taskWorkflowFixture {
	base.t.Helper()
	fixture := &taskWorkflowFixture{
		workflowFixture: base,
		taskStore:       workfixture.NewStore(base.paths),
		probedPIDs:      make(map[int]int),
	}
	launcher := &semanticAgentLauncher{options: &fixture.options, nextPID: 4242}
	fixture.agent = launcher
	fixture.options.Dependencies.Terminal.InputIsTerminal = func(io.Reader) bool { return true }
	fixture.options.Dependencies.Terminal.AssessReview = scriptedAssessment
	fixture.options.Dependencies.AgentLauncher = launcher
	fixture.options.Dependencies.CaptureUsage = func(agent.UsageCaptureOptions) taskstate.RecordRunUsageOptions {
		return taskstate.RecordRunUsageOptions{UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureUnknown, Reason: "not supplied by scenario"}}
	}
	fixture.options.Dependencies.ProcessProbe = func(pid int) (agentexec.ProcessLiveness, error) {
		return agentexec.ProcessUnknown, fmt.Errorf("unexpected process probe for PID %d", pid)
	}
	fixture.options.Dependencies.ReviewEffects.CaptureCandidate = func(context.Context, string, review.CommittedCandidate, *slog.Logger, ...slog.Attr) (review.CandidateCheck, error) {
		return nil, errors.New("unexpected review candidate inspection")
	}
	base.t.Cleanup(func() {
		assert.Empty(base.t, launcher.outcomes, "all scripted agent outcomes must be consumed")
	})

	return fixture
}

// withOpenTask registers Alpha and creates a task through the CLI on a fresh fixture.
func (f *taskWorkflowFixture) withOpenTask() string {
	f.t.Helper()
	f.backend = f.withRegisteredGigRepos(taskWorkflowRepoRoot)["alpha"]
	return f.createOpenTask("An open task")
}

func (f *taskWorkflowFixture) createOpenTask(title string, options ...string) string {
	f.t.Helper()
	before := f.loadFinalTaskIDs()
	args := []string{"task", "create", "--repo", "alpha", "--title", title,
		"--description", "Make the requested change.", "--acceptance", "The change is ready for review."}
	f.mustExecute(append(args, options...)...)
	after := f.loadFinalTaskIDs()
	require.Len(f.t, after, len(before)+1, "task create adds one task")
	for _, id := range after {
		if !slices.Contains(before, id) {
			return id
		}
	}
	f.t.Fatal("task create did not add a task ID")
	return ""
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

func (f *taskWorkflowFixture) withBackendTarget(id, branch, dir string) {
	f.t.Helper()
	item := f.backend.tasks[id]
	item.Metadata = taskmodel.Metadata{taskmodel.MetadataBranch: branch, taskmodel.MetadataWorktree: dir}
	f.backend.tasks[id] = item
}

func taskWorkflowRepository() registry.Repo {
	return registry.Repo{ID: "alpha", Name: "Alpha Repo", Path: taskWorkflowRepoRoot, DefaultBranch: "main", BeadsMode: registry.BeadsModeLocal, BeadsPrefix: "op"}
}
