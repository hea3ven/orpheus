package implementation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hea3ven/orpheus/internal/agent"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDispatchResolveCommandResumesOnlyReviewFollowUps(t *testing.T) {
	workdir := testutil.CanonicalTempDir(t)
	sessionPath := filepath.Join(testutil.CanonicalTempDir(t), "session.jsonl")
	content := `{"type":"session","version":3,"id":"session-1","timestamp":"2026-07-07T10:00:00Z","cwd":"` + workdir + `"}
{"type":"message","id":"assistant","timestamp":"2026-07-07T10:00:01Z","message":{"role":"assistant","usage":{"input":10,"output":5,"totalTokens":15}}}
`
	if err := os.WriteFile(sessionPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write session: %v", err)
	}
	store := fakeDispatchRunStore{state: taskstate.TaskState{Runs: []taskstate.RunAttempt{{
		Attempt: 1,
		Status:  taskstate.RunStatusSucceeded,
		Completion: &taskstate.Completion{
			CommitSubject: "implemented",
		},
		Execution: taskstate.AgentExecution{
			Purpose: taskstate.AgentExecutionPurposeImplementation,
			Profile: "implementer",
			Harness: "pi",
			Session: &taskstate.AgentSession{ID: "session-1", LogPath: sessionPath},
		},
	}}}}
	paths := newDispatchTestPaths(t)
	require.NoError(t, testutil.WriteConfigYAML(paths, agent.ConfigFile, map[string]any{
		"agents": map[string]any{
			"defaults": map[string]any{"implementer": "implementer"},
			"profiles": map[string]any{"implementer": map[string]any{"harness": "pi", "model": "gpt-5", "interactive": true}},
		},
	}))
	service := Dispatch{Paths: paths, history: store.state}
	plan := dispatchStartPlan{expected: gitmeta.TaskWorktreeSetupResult{WorktreePath: workdir}}
	opts := DispatchStartOptions{TaskID: "op-1", Source: task.RepositorySource{Repository: task.Repository{ID: "alpha"}}}

	initial, err := service.resolveCommandPhase(context.Background(), opts, plan)
	require.NoError(t, err)
	fresh := initial.Execution()
	assert.Nil(t, fresh.Launch, "implementations must ignore even usable prior sessions")
	assert.Equal(t, "implementer", fresh.Profile)

	plan.followUp = &dispatchFollowUpPlan{reviewAttempt: 1, findingIndexes: []int{0}}
	resumed, err := service.resolveCommandPhase(context.Background(), opts, plan)
	require.NoError(t, err)
	execution := resumed.Execution()
	require.NotNil(t, execution.Launch)
	assert.Equal(t, taskstate.AgentLaunchResumed, execution.Launch.Mode)
	assert.Equal(t, 1, execution.Launch.SourceRunAttempt)
	require.Len(t, execution.Args, 5)
	assert.Equal(t, []string{"--session", sessionPath, "--model", "gpt-5"}, execution.Args[:4])
	assert.True(t, execution.Interactive, "resumption must preserve attached launch behavior")
}

func TestDispatchPrepareFollowUpResumeUsesActiveCodexHome(t *testing.T) {
	workdir := testutil.CanonicalTempDir(t)
	sourceHome := testutil.CanonicalTempDir(t)
	sessionPath := filepath.Join(sourceHome, "sessions", "source.jsonl")
	if err := os.MkdirAll(filepath.Dir(sessionPath), 0o755); err != nil {
		t.Fatalf("create source sessions: %v", err)
	}
	content := `{"timestamp":"2026-07-07T10:00:00Z","type":"session_meta","payload":{"session_id":"session-1","id":"session-1","timestamp":"2026-07-07T10:00:00Z","cwd":"` + workdir + `","model":"gpt-5"}}
{"timestamp":"2026-07-07T10:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}}
`
	if err := os.WriteFile(sessionPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write source session: %v", err)
	}
	store := fakeDispatchRunStore{state: taskstate.TaskState{Runs: []taskstate.RunAttempt{{
		Attempt: 1, Status: taskstate.RunStatusSucceeded, Completion: &taskstate.Completion{CommitSubject: "implemented"},
		Execution: taskstate.AgentExecution{
			Purpose: taskstate.AgentExecutionPurposeImplementation, Profile: "implementer", Harness: "codex",
			Session: &taskstate.AgentSession{ID: "session-1", LogPath: sessionPath},
		},
	}}}}
	service := Dispatch{Paths: newDispatchTestPaths(t), history: store.state}
	plan := dispatchStartPlan{expected: gitmeta.TaskWorktreeSetupResult{WorktreePath: workdir}, followUp: &dispatchFollowUpPlan{reviewAttempt: 1}}
	opts := DispatchStartOptions{TaskID: "op-1", Source: task.RepositorySource{Repository: task.Repository{ID: "alpha"}}}
	activeHome := testutil.CanonicalTempDir(t)
	if err := os.MkdirAll(filepath.Join(activeHome, "sessions"), 0o755); err != nil {
		t.Fatalf("create active sessions: %v", err)
	}
	t.Setenv("CODEX_HOME", activeHome)

	for _, nonInteractive := range []bool{false, true} {
		name := "interactive"
		if nonInteractive {
			name = "exec"
		}
		t.Run(name, func(t *testing.T) {
			require.NoError(t, testutil.WriteConfigYAML(service.Paths, agent.ConfigFile, map[string]any{
				"agents": map[string]any{
					"defaults": map[string]any{"implementer": "implementer"},
					"profiles": map[string]any{"implementer": map[string]any{"harness": "codex", "model": "gpt-5", "interactive": !nonInteractive}},
				},
			}))
			prepared, err := service.resolveCommandPhase(context.Background(), opts, plan)
			require.NoError(t, err)
			execution := prepared.Execution()
			require.NotNil(t, execution.Launch)
			assert.Equal(t, taskstate.AgentLaunchFresh, execution.Launch.Mode)
			assert.NotContains(t, execution.Args, "resume")
			assert.Contains(t, execution.Launch.FallbackReason, "active Codex sessions root")
		})
	}
}

type repairEligibilityStore struct{ fakeDispatchRunStore }

type repairEligibilityBackend struct {
	fakeDispatchBackend
	writes int
}

func (b *repairEligibilityBackend) MarkInProgress(context.Context, string, string, string) error {
	b.writes++
	return errors.New("unexpected task mutation")
}

func TestDispatchValidateStartRejectsMissingTemplateValueBeforeSetup(t *testing.T) {
	paths := newDispatchTestPaths(t)
	repo := task.Repository{ID: "alpha", Name: "Alpha", Path: filepath.Join(testutil.CanonicalTempDir(t), "repo"), DefaultBranch: "main", BranchTemplate: "feature/{{external_ref}}"}
	taskItem := task.Task{ID: "op-1", Title: "Missing reference", Status: task.StatusOpen}
	service := Dispatch{Paths: paths, history: taskstate.TaskState{}}

	_, err := service.validateStart(context.Background(), DispatchStartOptions{
		TaskID: taskItem.ID, Source: task.RepositorySource{Repository: repo}, Backend: fakeDispatchBackend{taskItem: taskItem},
	})
	if err == nil || !strings.Contains(err.Error(), "external reference") {
		t.Fatalf("validate start error = %v, want missing external reference", err)
	}
}

func TestDispatchStartRejectsInvalidBranchTemplatesBeforeEffects(t *testing.T) {
	for _, template := range []string{"HEAD", "feature//{{task_id}}", "feature/{{external_ref}}"} {
		t.Run(template, func(t *testing.T) {
			repo := task.Repository{ID: "alpha", Name: "Alpha", Path: "/fixture/repo", DefaultBranch: "main", BranchTemplate: template}
			item := task.Task{ID: "op-1", Status: task.StatusOpen}
			store := &repairEligibilityStore{}
			backend := &repairEligibilityBackend{fakeDispatchBackend: fakeDispatchBackend{taskItem: item}}
			service := Dispatch{Paths: newDispatchTestPaths(t), history: store.state}
			_, err := service.validateStart(context.Background(), DispatchStartOptions{TaskID: item.ID, Source: task.RepositorySource{Repository: repo}, Backend: backend})

			if err == nil {
				t.Fatal("invalid template accepted")
			}
			want := "invalid Git ref syntax"
			if strings.Contains(template, "external_ref") {
				want = "external reference"
			}
			if template == "feature//{{task_id}}" {
				want = "empty path component"
			}
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("dispatch error = %v, want %q", err, want)
			}
			assert.Zero(t, backend.writes)
		})
	}
}

func TestDispatchValidateStartRejectsDefaultBranchTemplateForAllDispatchModes(t *testing.T) {
	paths := newDispatchTestPaths(t)
	tests := []struct {
		name         string
		template     string
		taskItem     task.Task
		repoRootMode bool
	}{
		{
			name:     "worktree literal",
			template: "main",
			taskItem: task.Task{ID: "op-1", Status: task.StatusOpen},
		},
		{
			name:         "repo root task title",
			template:     "{{task_title}}",
			taskItem:     task.Task{ID: "op-1", Title: "main", Status: task.StatusOpen},
			repoRootMode: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := task.Repository{
				ID: "alpha", Name: "Alpha", Path: filepath.Join(testutil.CanonicalTempDir(t), "repo"), DefaultBranch: "main",
				BranchTemplate: tt.template,
			}
			service := Dispatch{Paths: paths, history: taskstate.TaskState{}}
			_, err := service.validateStart(context.Background(), DispatchStartOptions{
				TaskID: tt.taskItem.ID, Source: task.RepositorySource{Repository: repo},
				Backend: fakeDispatchBackend{taskItem: tt.taskItem}, RepoRootMode: tt.repoRootMode,
			})
			if err == nil || !strings.Contains(err.Error(), "matches registered default branch") {
				t.Fatalf("validate start error = %v, want default branch rejection", err)
			}
		})
	}
}

func TestDispatchValidateStartRejectsTaskBranchOwnedByAnotherTask(t *testing.T) {
	paths := newDispatchTestPaths(t)
	repoPath := filepath.Join(testutil.CanonicalTempDir(t), "repo")
	repo := task.Repository{ID: "alpha", Name: "Alpha", Path: repoPath, DefaultBranch: "main", BranchTemplate: "feature/{{task_title}}"}
	taskItem := task.Task{ID: "op-1", Title: "Same title", Status: task.StatusOpen}
	other := task.Task{ID: "op-2", Status: task.StatusInProgress, Metadata: task.Metadata{task.MetadataBranch: "feature/Same-title"}}
	service := Dispatch{Paths: paths, history: taskstate.TaskState{}}

	_, err := service.validateStart(context.Background(), DispatchStartOptions{
		TaskID: taskItem.ID, Source: task.RepositorySource{Repository: repo}, Backend: fakeDispatchBackend{taskItem: taskItem, tasks: []task.Task{taskItem, other}},
	})
	if err == nil || !strings.Contains(err.Error(), "already recorded for task op-2") {
		t.Fatalf("validate start error = %v, want collision", err)
	}
}

func TestDispatchValidateStartRejectsCompatibilityBranchCollisionAfterNormalization(t *testing.T) {
	paths := newDispatchTestPaths(t)
	repoPath := filepath.Join(testutil.CanonicalTempDir(t), "repo")
	repo := task.Repository{ID: "alpha", Name: "Alpha", Path: repoPath, DefaultBranch: "main"}
	taskItem := task.Task{ID: "op.1", Status: task.StatusOpen}
	other := task.Task{ID: "op-1", Status: task.StatusInProgress, Metadata: task.Metadata{task.MetadataBranch: "orpheus/op-1"}}
	service := Dispatch{Paths: paths, history: taskstate.TaskState{}}

	_, err := service.validateStart(context.Background(), DispatchStartOptions{
		TaskID: taskItem.ID, Source: task.RepositorySource{Repository: repo}, Backend: fakeDispatchBackend{taskItem: taskItem, tasks: []task.Task{taskItem, other}},
	})
	if err == nil || !strings.Contains(err.Error(), "already recorded for task op-1") {
		t.Fatalf("validate start error = %v, want compatibility branch collision", err)
	}
}

func TestDispatchValidateStartPreservesRecordedBranchAfterTemplateChange(t *testing.T) {
	paths := newDispatchTestPaths(t)
	repoPath := filepath.Join(testutil.CanonicalTempDir(t), "repo")
	worktree, err := paths.DataPath(filepath.Join("repos", "alpha", "worktrees", "op-1"))
	if err != nil {
		t.Fatalf("worktree path: %v", err)
	}
	repo := task.Repository{ID: "alpha", Name: "Alpha", Path: repoPath, DefaultBranch: "main", BranchTemplate: "changed/{{task_title}}"}
	taskItem := task.Task{ID: "op-1", Title: "New template", Status: task.StatusInProgress, Metadata: task.Metadata{task.MetadataBranch: "recorded/branch", task.MetadataWorktree: worktree}}
	store := fakeDispatchRunStore{state: taskstate.TaskState{GitFacts: taskstate.GitFacts{Branch: "recorded/branch", Worktree: worktree}}}
	service := Dispatch{Paths: paths, history: store.state}

	plan, err := service.validateStart(context.Background(), DispatchStartOptions{
		TaskID: taskItem.ID, Source: task.RepositorySource{Repository: repo}, Backend: fakeDispatchBackend{taskItem: taskItem},
	})
	if err != nil {
		t.Fatalf("validate start error = %v", err)
	}
	if plan.expected.Branch != "recorded/branch" {
		t.Fatalf("expected branch = %q, want recorded branch", plan.expected.Branch)
	}
}

func TestDispatchValidateStartRecoversBackendRecordedBranchWithoutLocalGitFacts(t *testing.T) {
	paths := newDispatchTestPaths(t)
	repoPath := filepath.Join(testutil.CanonicalTempDir(t), "repo")
	worktree, err := paths.DataPath(filepath.Join("repos", "alpha", "worktrees", "op-1"))
	if err != nil {
		t.Fatalf("worktree path: %v", err)
	}
	repo := task.Repository{ID: "alpha", Name: "Alpha", Path: repoPath, DefaultBranch: "main", BranchTemplate: "changed/{{external_ref}}"}
	taskItem := task.Task{ID: "op-1", Status: task.StatusInProgress, Metadata: task.Metadata{task.MetadataBranch: "recorded/branch", task.MetadataWorktree: worktree}}
	service := Dispatch{Paths: paths, history: taskstate.TaskState{}}

	plan, err := service.validateStart(context.Background(), DispatchStartOptions{
		TaskID: taskItem.ID, Source: task.RepositorySource{Repository: repo}, Backend: fakeDispatchBackend{taskItem: taskItem},
	})
	if err != nil {
		t.Fatalf("validate start error = %v", err)
	}
	if plan.expected.Branch != "recorded/branch" || plan.expected.WorktreePath != worktree {
		t.Fatalf("expected target = %#v, want recorded backend target", plan.expected)
	}
}

type fakeDispatchBackend struct {
	taskItem task.Task
	tasks    []task.Task
}

func (b fakeDispatchBackend) Get(context.Context, string) (task.Task, error) {
	return b.taskItem, nil
}

func (b fakeDispatchBackend) List(context.Context) ([]task.Task, error) {
	if b.tasks != nil {
		return b.tasks, nil
	}
	return []task.Task{b.taskItem}, nil
}

func (b fakeDispatchBackend) MarkInProgress(context.Context, string, string, string) error {
	return nil
}

type fakeDispatchRunStore struct {
	state taskstate.TaskState
}

func newDispatchTestPaths(t *testing.T) state.Paths {
	t.Helper()

	root := testutil.CanonicalTempDir(t)
	paths, err := state.NewPaths(filepath.Join(root, "config", state.AppName), filepath.Join(root, "data", state.AppName))
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	if err := testutil.WriteConfigYAML(paths, agent.ConfigFile, map[string]any{
		"agents": map[string]any{
			"defaults": map[string]any{"implementer": "implementer"},
			"profiles": map[string]any{"implementer": map[string]any{"command": "fixture-agent"}},
		},
	}); err != nil {
		t.Fatalf("write agent config: %v", err)
	}
	return paths
}
