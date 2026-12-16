package finalization_test

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/testutil"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
)

type fakeClosedTaskWorktreeGit struct {
	inspection tasktarget.ClosedTaskWorktreeInspection
	removal    tasktarget.ClosedTaskWorktreeRemoval
	inspects   int
	removes    int
}

func (g *fakeClosedTaskWorktreeGit) WorktreeRoot(_ context.Context, dir string) (string, error) {
	g.inspects++
	return dir, nil
}

func (g *fakeClosedTaskWorktreeGit) CommonDir(context.Context, string) (string, error) {
	return "/fixture/common", nil
}

func (g *fakeClosedTaskWorktreeGit) CurrentBranch(context.Context, string) (string, error) {
	return "orpheus/op-1", nil
}

func (g *fakeClosedTaskWorktreeGit) PathMode(string) (fs.FileMode, error) {
	if g.inspection.Outcome == tasktarget.ClosedTaskWorktreeAbsent {
		return 0, fs.ErrNotExist
	}
	return fs.ModeDir, nil
}

func (g *fakeClosedTaskWorktreeGit) Worktrees(context.Context, string) ([]gitmeta.Worktree, error) {
	if g.inspection.Outcome == tasktarget.ClosedTaskWorktreeAbsent {
		return nil, nil
	}
	return []gitmeta.Worktree{{Path: g.inspection.Worktree}}, nil
}

func (g *fakeClosedTaskWorktreeGit) RemoveWorktree(context.Context, string, string) error {
	g.removes++
	if g.removal.Reason != "" {
		return errors.New(g.removal.Reason)
	}
	return nil
}

type fakeWorktreeCleanupRecorder struct {
	calls int
	err   error
	opts  taskstate.WorktreeCleanupOptions
}

func (r *fakeWorktreeCleanupRecorder) RecordWorktreeCleanup(
	_ string,
	_ string,
	opts taskstate.WorktreeCleanupOptions,
) (taskstate.Event, error) {
	r.calls++
	r.opts = opts
	if r.err != nil {
		return taskstate.Event{}, r.err
	}
	return taskstate.Event{Type: taskstate.EventWorktreeRemoved}, nil
}

func TestClosedTaskWorktreeCleanupReportsPendingAndRepairsEligibleDedicatedWorktrees(t *testing.T) {
	paths, err := state.NewPaths(filepath.Join(testutil.CanonicalTempDir(t), "config"), filepath.Join(testutil.CanonicalTempDir(t), "data"))
	if err != nil {
		t.Fatalf("new paths: %v", err)
	}
	repo := task.Repository{ID: "alpha", Name: "Alpha", Path: "/fixture/alpha", DefaultBranch: "main"}
	worktree, err := paths.DataPath(filepath.Join("repos", "alpha", "worktrees", "op-1"))
	if err != nil {
		t.Fatalf("worktree path: %v", err)
	}
	taskItem := task.Task{
		ID: "op-1", Status: task.StatusClosed,
		Metadata: task.Metadata{task.MetadataBranch: "orpheus/op-1", task.MetadataWorktree: worktree},
	}
	snapshot, err := testutil.DeliveredPRWork("alpha", "op-1", worktree, "orpheus/op-1", "https://github.test/org/repo/pull/42")
	if err != nil {
		t.Fatal(err)
	}
	taskState, err := taskstate.Project(snapshot)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		fix        bool
		inspection tasktarget.ClosedTaskWorktreeInspection
		removal    tasktarget.ClosedTaskWorktreeRemoval
		recordErr  error
		want       finalization.WorktreeCleanupOutcome
		wantReason string
		wantRemove int
		wantRecord int
	}{
		{
			name:       "dry run reports cleanup pending",
			inspection: tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: worktree},
			want:       finalization.WorktreeCleanupPending,
		},
		{
			name:       "fix removes eligible worktree and records audit",
			fix:        true,
			inspection: tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: worktree},
			removal:    tasktarget.ClosedTaskWorktreeRemoval{Outcome: tasktarget.ClosedTaskWorktreeRemoved, Worktree: worktree},
			want:       finalization.WorktreeCleanupRemoved,
			wantRemove: 1,
			wantRecord: 1,
		},

		{
			name:       "dirty worktree remains for operator",
			fix:        true,
			inspection: tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: worktree},
			removal:    tasktarget.ClosedTaskWorktreeRemoval{Outcome: tasktarget.ClosedTaskWorktreeFailed, Worktree: worktree, Reason: "contains modified or untracked files"},
			want:       finalization.WorktreeCleanupFailed,
			wantReason: "contains modified or untracked files",
			wantRemove: 1,
		},
		{
			name:       "removal failure remains discoverable without an audit event",
			fix:        true,
			inspection: tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: worktree},
			removal:    tasktarget.ClosedTaskWorktreeRemoval{Outcome: tasktarget.ClosedTaskWorktreeFailed, Worktree: worktree, Reason: "worktree is locked"},
			want:       finalization.WorktreeCleanupFailed,
			wantRemove: 1,
		},
		{
			name:       "audit recording failure remains visible after removal",
			fix:        true,
			inspection: tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeEligible, Worktree: worktree},
			removal:    tasktarget.ClosedTaskWorktreeRemoval{Outcome: tasktarget.ClosedTaskWorktreeRemoved, Worktree: worktree},
			recordErr:  errors.New("disk full"),
			want:       finalization.WorktreeCleanupRemoved,
			wantReason: "could not record local cleanup history: disk full",
			wantRemove: 1,
			wantRecord: 1,
		},
		{
			name:       "already absent is idempotent",
			fix:        true,
			inspection: tasktarget.ClosedTaskWorktreeInspection{Outcome: tasktarget.ClosedTaskWorktreeAbsent, Worktree: worktree},
			want:       finalization.WorktreeCleanupAlreadyAbsent,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			git := &fakeClosedTaskWorktreeGit{inspection: tt.inspection, removal: tt.removal}
			recorder := &fakeWorktreeCleanupRecorder{err: tt.recordErr}
			got := finalization.CleanClosedTaskWorktree(context.Background(), finalization.ClosedTaskWorktreeCleanupOptions{
				Paths: paths, Repository: repo, Task: taskItem, TaskState: taskState, Fix: tt.fix, Git: git, Recorder: recorder,
			})
			if got.Outcome != tt.want {
				t.Fatalf("cleanup = %#v, want outcome %q", got, tt.want)
			}
			if tt.wantReason != "" && !strings.Contains(got.Reason, tt.wantReason) {
				t.Fatalf("cleanup reason = %q, want %q", got.Reason, tt.wantReason)
			}
			if git.removes != tt.wantRemove || recorder.calls != tt.wantRecord {
				t.Fatalf("remove/record calls = %d/%d, want %d/%d", git.removes, recorder.calls, tt.wantRemove, tt.wantRecord)
			}
			if recorder.calls == 1 && recorder.opts.Worktree != worktree {
				t.Fatalf("recorded cleanup = %#v, want worktree %q", recorder.opts, worktree)
			}
		})
	}
}

func TestClosedTaskWorktreeCleanupRejectsUnownedOrActiveTargetsBeforeGit(t *testing.T) {
	paths, err := state.NewPaths(filepath.Join(testutil.CanonicalTempDir(t), "config"), filepath.Join(testutil.CanonicalTempDir(t), "data"))
	if err != nil {
		t.Fatal(err)
	}
	worktree, err := paths.DataPath(filepath.Join("repos", "alpha", "worktrees", "op-1"))
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"active", "repo-root", "metadata", "state", "work-directory", "newer-unpublished"} {
		t.Run(kind, func(t *testing.T) {
			git := &fakeClosedTaskWorktreeGit{}
			opts := finalization.ClosedTaskWorktreeCleanupOptions{
				Paths:      paths,
				Repository: task.Repository{ID: "alpha", Path: "/fixture/alpha", DefaultBranch: "main"},
				Task: task.Task{ID: "op-1", Status: task.StatusClosed, Metadata: task.Metadata{
					task.MetadataBranch: "orpheus/op-1", task.MetadataWorktree: worktree,
				}},
				TaskState: taskstate.TaskState{RepoID: "alpha", TaskID: "op-1", GitFacts: taskstate.GitFacts{
					Branch: "orpheus/op-1", Worktree: worktree,
				}},
				Fix: true, Git: git,
			}
			snapshot, err := testutil.DeliveredPRWork("alpha", "op-1", worktree, "orpheus/op-1", "https://github.test/org/repo/pull/42")
			if err != nil {
				t.Fatal(err)
			}
			opts.TaskState, err = taskstate.Project(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			want := finalization.WorktreeCleanupUnsafe
			switch kind {
			case "active":
				opts.Task.Status = task.StatusInProgress
				want = finalization.WorktreeCleanupNotApplicable
			case "repo-root":
				opts.Task.Metadata[task.MetadataWorktree] = opts.Repository.Path
				opts.TaskState.GitFacts.Worktree = opts.Repository.Path
				want = finalization.WorktreeCleanupNotApplicable
			case "metadata":
				opts.Task.Metadata[task.MetadataBranch] = "foreign"
			case "state":
				opts.TaskState.GitFacts.Worktree = "/foreign/worktree"
			case "newer-unpublished":
				at := time.Date(2026, 1, 1, 0, 0, 20, 0, time.UTC)
				code := 0
				snapshot.Workflows[0].Phases = append(snapshot.Workflows[0].Phases, &work.ImplementationPhase{Input: &work.OutputRef{Phase: 1}, Execution: work.AgentExecution{StartedAt: at, Process: &work.ExitedProcess{Code: &code, At: at.Add(2 * time.Second)}}, Completion: &work.Completion{CommitSubject: "feat: retained local R3", CommitBody: "Must not be removed with earlier PR", TechnicalExplanation: "New local rationale", CompletedAt: at.Add(time.Second)}, Output: &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: "local-R3", Tree: "local-T3"}, RetainedRef: "refs/orpheus/local-r3"}})
				opts.TaskState, err = taskstate.Project(snapshot)
				if err != nil {
					t.Fatal(err)
				}
			case "work-directory":
				opts.TaskState.WorkDirectory = taskstate.WorkDirectory{Path: "/foreign/worktree"}
			}

			got := finalization.CleanClosedTaskWorktree(context.Background(), opts)

			if kind == "newer-unpublished" && !strings.Contains(got.Reason, "newer unpublished local work") {
				t.Fatalf("cleanup reason = %q, want retained unpublished revision", got.Reason)
			}
			if got.Outcome != want || git.inspects != 0 || git.removes != 0 {
				t.Fatalf("cleanup = %#v, Git calls = %d/%d, want %s without Git", got, git.inspects, git.removes, want)
			}
		})
	}
}
