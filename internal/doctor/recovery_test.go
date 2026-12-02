package doctor_test

import (
	"github.com/hea3ven/orpheus/internal/workfixture"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	implementation "github.com/hea3ven/orpheus/internal/workflow/implementation"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	reviewphase "github.com/hea3ven/orpheus/internal/workflow/review"
	"github.com/hea3ven/orpheus/internal/workstate"

	"context"
	"errors"
	workmodel "github.com/hea3ven/orpheus/internal/work"
	"path/filepath"
	"testing"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/doctor"
	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/registry"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/testutil"
)

type doctorClosedTaskBackend struct {
	task task.Task
}

func (b doctorClosedTaskBackend) Get(context.Context, string) (task.Task, error) {
	return b.task.Clone(), nil
}

func (doctorClosedTaskBackend) List(context.Context) ([]task.Task, error) {
	return nil, nil
}

type doctorCleanupGit struct {
	inspection gitmeta.ClosedTaskWorktreeInspection
	inspects   int
	removes    int
	worktree   string
}

func (g *doctorCleanupGit) InspectClosedTaskWorktree(context.Context, gitmeta.ClosedTaskWorktreeOptions) gitmeta.ClosedTaskWorktreeInspection {
	g.inspects++
	inspection := g.inspection
	if inspection.Outcome == "" {
		inspection.Outcome = gitmeta.ClosedTaskWorktreeEligible
	}
	if inspection.Worktree == "" {
		inspection.Worktree = g.worktree
	}
	return inspection
}

func (g *doctorCleanupGit) RemoveClosedTaskWorktree(context.Context, gitmeta.ClosedTaskWorktreeOptions) gitmeta.ClosedTaskWorktreeRemoval {
	g.removes++
	return gitmeta.ClosedTaskWorktreeRemoval{Outcome: gitmeta.ClosedTaskWorktreeRemoved, Worktree: g.worktree}
}

func TestRunReportsAndRepairsRecoverableReviewer(t *testing.T) {
	paths, err := state.NewPaths(filepath.Join(testutil.CanonicalTempDir(t), "config"), filepath.Join(testutil.CanonicalTempDir(t), "data"))
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	store := workfixture.NewStore(paths)
	snapshot := testutil.ReviewableWork("alpha", "op-review", "/fixture/work", "task-branch")
	if _, err := workstate.NewStore(paths).Save(snapshot, 0); err != nil {
		t.Fatal(err)
	}
	review, err := store.SeedReview("alpha", "op-review", reviewphase.Reservation{Pipeline: "ai", Contract: workmodel.ReviewContract{PipelineKey: "ai", Slots: []workmodel.ReviewSlot{{Kind: workmodel.ReviewAgent, ConfigKey: "ai-review"}}}, Scope: workmodel.ReviewScope{Requirements: "Fixture task requirements", Destination: &workmodel.Destination{Remote: "origin", Branch: "main", Commit: "initial-commit"}, Output: workmodel.OutputRef{Phase: 1}}})
	if err != nil {
		t.Fatalf("start review: %v", err)
	}
	execution := taskstate.AgentExecution{
		Purpose: taskstate.AgentExecutionPurposeReview, Status: taskstate.RunStatusRunning,
		Agent: "reviewer", Harness: "codex", Model: "gpt-5", StartedAt: review.StartedAt, SupervisorPID: 10,
		Session: &taskstate.AgentSession{ID: "session"}, Usage: &taskstate.AgentUsage{InputTokens: 100, TotalTokens: 100},
		UsageCapture: taskstate.AgentUsageCapture{Status: taskstate.UsageCaptureCaptured},
	}
	if _, err := store.ObserveStep("alpha", "op-review", review.Attempt, reviewphase.StepObservation{Address: review.Address, Kind: taskstate.ReviewStepKindAgentReview, Name: "ai-review", Execution: &execution}); err != nil {
		t.Fatalf("record review step: %v", err)
	}
	if err := reviewphase.RecordChildPID(phaseexec.Runner{Paths: paths, Store: workstate.NewStore(paths), RepositoryID: "alpha", TaskID: "op-review"}, workmodel.AttemptRef{RepositoryID: "alpha", TaskID: "op-review", Phase: 2, Step: doctorIndex(0)}, 11); err != nil {
		t.Fatalf("record child PID: %v", err)
	}
	opts := doctor.Options{
		Paths: paths, Registry: registry.Registry{Repos: []registry.Repo{{ID: "alpha", Path: testutil.CanonicalTempDir(t)}}},
		Probe: phaseexec.ProcessProbe(func(int) (agentexec.ProcessLiveness, error) { return agentexec.ProcessAbsent, nil }),
	}
	result, err := doctor.Run(opts)
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if len(result.ReviewRows) != 1 || result.ReviewRows[0].Outcome != string(phaseexec.AttachedExecutionRecoverable) {
		t.Fatalf("review rows = %#v, want recoverable row", result.ReviewRows)
	}
	opts.Fix = true
	result, err = doctor.Run(opts)
	if err != nil {
		t.Fatalf("doctor --fix: %v", err)
	}
	if len(result.ReviewRows) != 1 || result.ReviewRows[0].Outcome != "interrupted" {
		t.Fatalf("fixed review rows = %#v, want interrupted row", result.ReviewRows)
	}
	if len(result.Rows) != 2 || result.Rows[1].Activity != "review-agent" || result.Rows[1].Outcome != doctor.OutcomeRecovered {
		t.Fatalf("fixed telemetry rows = %#v, want recovered cost row", result.Rows)
	}
	loaded, err := store.Load("alpha", "op-review")
	if err != nil {
		t.Fatalf("load after fix: %v", err)
	}
	latest, _ := taskstate.LatestReview(loaded)
	if latest.Status != taskstate.ReviewStatusFailed || !taskstate.ReviewExecutionInterrupted(latest) {
		t.Fatalf("fixed review = %#v, want failed interrupted review", latest)
	}
	if latest.Steps[0].Execution.UsageCost == nil {
		t.Fatalf("fixed execution = %#v, want recovered usage cost without restoring running state", latest.Steps[0].Execution)
	}
}

func TestRunSkipsRepositoryRootTargetWhenBackendUnavailable(t *testing.T) {
	paths, err := state.NewPaths(filepath.Join(testutil.CanonicalTempDir(t), "config"), filepath.Join(testutil.CanonicalTempDir(t), "data"))
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	const repoPath = "/fixture/alpha"
	store := workfixture.NewStore(paths)
	if _, err := store.SeedImplementation("alpha", "op-root", implementation.Reservation{Context: &workmodel.WorkContext{Directory: repoPath, TaskBranch: "main", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}},
		Agent: "implementer", WorkDirectory: repoPath, Branch: "main", Worktree: repoPath,
	}); err != nil {
		t.Fatalf("start repo-root run: %v", err)
	}
	source := task.RepositorySource{Repository: task.Repository{ID: "alpha", Name: "Alpha", Path: repoPath, DefaultBranch: "main"}}
	opts := doctor.Options{
		Paths:    paths,
		Registry: registry.Registry{Repos: []registry.Repo{{ID: "alpha", Path: repoPath}}},
		Sources:  []task.RepositorySource{source},
		BackendFactory: func(task.RepositorySource) (task.ReadBackend, error) {
			return nil, errors.New("task source unavailable")
		},
	}

	for _, fix := range []bool{false, true} {
		opts.Fix = fix
		result, err := doctor.Run(opts)
		if err != nil {
			t.Fatalf("doctor fix=%v: %v", fix, err)
		}
		if len(result.WorktreeRows) != 0 {
			t.Fatalf("doctor fix=%v worktree rows = %#v, want none", fix, result.WorktreeRows)
		}
	}
}

func TestRunReportsAbsentRegisteredClosedTaskWorktree(t *testing.T) {
	paths, err := state.NewPaths(filepath.Join(testutil.CanonicalTempDir(t), "config"), filepath.Join(testutil.CanonicalTempDir(t), "data"))
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	const taskID = "op-partial-cleanup"
	worktree, err := paths.DataPath(filepath.Join("repos", "alpha", "worktrees", taskID))
	if err != nil {
		t.Fatalf("worktree path: %v", err)
	}
	snapshot, err := testutil.DeliveredPRWork("alpha", taskID, worktree, "orpheus/"+taskID, "https://github.test/org/repo/pull/42")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workstate.NewStore(paths).Save(snapshot, 0); err != nil {
		t.Fatal(err)
	}

	source := task.RepositorySource{Repository: task.Repository{ID: "alpha", Name: "Alpha", Path: "/fixture/alpha", DefaultBranch: "main"}}
	backend := doctorClosedTaskBackend{task: task.Task{ID: taskID, Status: task.StatusClosed, Metadata: task.Metadata{
		task.MetadataBranch: "orpheus/" + taskID, task.MetadataWorktree: worktree,
	}}}
	git := &doctorCleanupGit{
		worktree: worktree,
		inspection: gitmeta.ClosedTaskWorktreeInspection{
			Outcome: gitmeta.ClosedTaskWorktreeFailed,
			Reason:  "Git still registers the absent deterministic worktree after incomplete removal",
		},
	}
	opts := doctor.Options{
		Paths:    paths,
		Registry: registry.Registry{Repos: []registry.Repo{{ID: "alpha", Path: "/fixture/alpha"}}},
		Sources:  []task.RepositorySource{source},
		BackendFactory: func(task.RepositorySource) (task.ReadBackend, error) {
			return backend, nil
		},
		CleanupGit: git,
	}

	result, err := doctor.Run(opts)
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if len(result.WorktreeRows) != 1 || result.WorktreeRows[0].Outcome != finalization.WorktreeCleanupFailed || result.WorktreeRows[0].Worktree != worktree || git.inspects != 2 || git.removes != 0 {
		t.Fatalf("doctor rows/inspections/removals = %#v/%d/%d, want failed unresolved registration", result.WorktreeRows, git.inspects, git.removes)
	}
}

func TestRunReportsAndRepairsRecoverableImplementationRun(t *testing.T) {
	paths, err := state.NewPaths(filepath.Join(testutil.CanonicalTempDir(t), "config"), filepath.Join(testutil.CanonicalTempDir(t), "data"))
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	store := workfixture.NewStore(paths)
	run, err := store.SeedImplementation("alpha", "op-recover", implementation.Reservation{Context: &workmodel.WorkContext{Directory: "/fixture/work", TaskBranch: "task-branch", CheckpointRef: "refs/orpheus/fixture-baseline", Baseline: workmodel.CodeIdentity{Commit: "initial-commit", Tree: "initial-tree"}}, Agent: "implementer", SupervisorPID: 10})
	if err != nil {
		t.Fatalf("start run: %v", err)
	}
	if _, err := store.CheckpointPID(run.Address, 11); err != nil {
		t.Fatalf("record child PID: %v", err)
	}
	opts := doctor.Options{
		Paths:    paths,
		Registry: registry.Registry{Repos: []registry.Repo{{ID: "alpha", Path: testutil.CanonicalTempDir(t)}}},
		Probe: phaseexec.ProcessProbe(func(int) (agentexec.ProcessLiveness, error) {
			return agentexec.ProcessAbsent, nil
		}),
	}

	result, err := doctor.Run(opts)
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if len(result.ImplementationRows) != 1 || result.ImplementationRows[0].Outcome != string(phaseexec.AttachedExecutionRecoverable) {
		t.Fatalf("implementation rows = %#v, want recoverable row", result.ImplementationRows)
	}
	loaded, err := store.Load("alpha", "op-recover")
	if err != nil {
		t.Fatalf("load after report: %v", err)
	}
	if loaded.Runs[0].Status != taskstate.RunStatusRunning {
		t.Fatalf("reported run status = %q, want running", loaded.Runs[0].Status)
	}

	opts.Fix = true
	result, err = doctor.Run(opts)
	if err != nil {
		t.Fatalf("doctor --fix: %v", err)
	}
	if len(result.ImplementationRows) != 1 || result.ImplementationRows[0].Outcome != "interrupted" {
		t.Fatalf("fixed implementation rows = %#v, want interrupted row", result.ImplementationRows)
	}
	loaded, err = store.Load("alpha", "op-recover")
	if err != nil {
		t.Fatalf("load after fix: %v", err)
	}
	if loaded.Runs[0].Status != taskstate.RunStatusInterrupted {
		t.Fatalf("fixed run status = %q, want interrupted", loaded.Runs[0].Status)
	}
}

func doctorIndex(index int) *int { return &index }
