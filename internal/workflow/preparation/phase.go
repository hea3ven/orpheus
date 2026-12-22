package preparation

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/hea3ven/orpheus/internal/pathutil"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// Service is scoped to one dispatch. Setup observations are transient; a fresh
// invocation reconciles Git and task-source metadata rather than resuming a cursor.
type Service struct {
	Paths         state.Paths
	Repository    task.Repository
	Task          task.Task
	Git           Git
	Backend       Backend
	Parents       task.Getter
	FollowUp      *taskstate.ReviewFollowUp
	Logger        *slog.Logger
	setup         *Setup
	needsCreation bool
}

// Intent carries the admitted checkout choice, not a queued execution plan.
type Intent struct {
	Expected     tasktarget.Target
	TargetKind   tasktarget.TargetKind
	AllowDirty   bool
	OwnedContext bool
}

type Request struct{}
type ContextEstablished struct {
	Setup Setup
}

// Next establishes or reconciles the selected checkout from persisted
// Workflow.Config without choosing another phase.
func (s *Service) Next(ctx context.Context, current work.State) (phaseexec.Selection[Request, ContextEstablished], error) {
	if current.RepositoryID != s.Repository.ID || current.TaskID != s.Task.ID {
		return phaseexec.Selection[Request, ContextEstablished]{}, errors.New("preparation state belongs to a different task")
	}
	w := current.ActiveWorkflow()
	if w == nil {
		return phaseexec.Selection[Request, ContextEstablished]{}, errors.New("preparation requires an active workflow")
	}
	if w.ResetRequestedAt != nil {
		return s.nextReset(ctx, current)
	}
	if s.setup == nil {
		return phaseexec.Run[Request, ContextEstablished](s.checkoutOperation(w.Context())), nil
	}
	observed := setupContext(*s.setup)
	if w.Context() != nil && *w.Context() == observed {
		return phaseexec.Return[Request](ContextEstablished{Setup: *s.setup}), nil
	}
	return phaseexec.Run[Request, ContextEstablished](phaseexec.Operation{Name: "retain prepared work context", Prepare: func(snapshot *work.State) (phaseexec.Prepared, error) {
		changed, err := establish(snapshot, &observed, time.Now().UTC())
		return phaseexec.Prepared{Changed: changed}, err
	}}), nil
}

// Keep the parent gate and branch/root availability checks together with
// Git setup and the source claim. Another task must not claim the same
// checkout between the check and MarkInProgress.
func (s *Service) checkoutOperation(recorded *work.WorkContext) phaseexec.Operation {
	reuse := !s.needsCreation && s.reusingWorktree(recorded)
	return phaseexec.Operation{Name: "prepare task checkout", SharedMutation: !reuse, Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			err := s.prepareCheckout(ctx, *current, reuse)
			if errors.Is(err, errWorktreeMissing) {
				s.needsCreation = true
				return phaseexec.Result{}
			}
			return phaseexec.Result{Err: err}
		}}, nil
	}}
}

// Repairs and retries can verify an established dedicated checkout without
// touching the repository root, shared refs or source lifecycle.
func (s *Service) reusingWorktree(c *work.WorkContext) bool {
	if c == nil || s.Task.Status != task.StatusInProgress {
		return false
	}
	return tasktarget.ClassifyRunTarget(s.Paths, s.Repository, c.TaskBranch, c.Directory) == tasktarget.TargetWorktreeTeam &&
		metadataMatches(s.Paths, s.Task.OrpheusMetadata(), tasktarget.Target{Branch: c.TaskBranch, Worktree: c.Directory})
}

func (s *Service) prepareCheckout(ctx context.Context, current work.State, reuse bool) error {
	intent, err := s.planCheckoutPhase(ctx, current)
	if err != nil {
		return err
	}
	ref := BaselineRef(s.Repository.ID, s.Task.ID, len(current.Workflows)-1)
	var recorded *revisions.Record
	if w := current.ActiveWorkflow(); w != nil && w.Context() != nil {
		c := w.Context()
		recorded = &revisions.Record{Commit: c.Baseline.Commit, Tree: c.Baseline.Tree, RetainedRef: c.CheckpointRef}
		ref = c.CheckpointRef
	}
	opts := SetupOptions{
		TaskWorktreeOptions: tasktarget.TaskWorktreeOptions{
			RepoID: s.Repository.ID, RepoName: s.Repository.Name, RepoPath: s.Repository.Path,
			DefaultBranch: s.Repository.DefaultBranch, TaskID: s.Task.ID, Branch: intent.Expected.Branch, Paths: s.Paths,
		},
		AllowDirty: intent.AllowDirty, OwnedContext: intent.OwnedContext, reuseOnly: reuse,
	}
	git := s.Git
	var setup Setup
	switch intent.TargetKind {
	case tasktarget.TargetRepoRootTeam:
		setup, err = SetupRepoRootTaskBranch(ctx, opts, git)
	case tasktarget.TargetWorktreeTeam:
		setup, err = SetupTaskWorktree(ctx, opts, git)
	default:
		err = fmt.Errorf("task %s has unsupported target %q", s.Task.ID, intent.TargetKind)
	}
	if err != nil {
		return err
	}
	if setup.Branch != intent.Expected.Branch || pathutil.CleanPath(setup.WorktreePath, s.Paths.CanonicalPath) != pathutil.CleanPath(intent.Expected.Worktree, s.Paths.CanonicalPath) {
		return errors.New("prepared Git target does not match the selected task context")
	}
	baseline, err := PrepareBaseline(ctx, git, setup.WorktreePath, setup.Branch, ref, recorded)
	if err != nil {
		return fmt.Errorf("retain prepared task baseline: %w", err)
	}
	setup.StartingCommit, setup.StartingTree, setup.CheckpointRef = baseline.Commit, baseline.Tree, baseline.RetainedRef
	return s.activate(ctx, current, setup, reuse)
}

func (s *Service) activate(ctx context.Context, current work.State, setup Setup, reuse bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	observed, err := s.Backend.Get(ctx, s.Task.ID)
	if err != nil {
		return fmt.Errorf("verify task before implementation: %w", err)
	}
	if observed.ID != s.Task.ID {
		return errors.New("task source returned a different task identity")
	}
	target := tasktarget.Target{Branch: setup.Branch, Worktree: setup.WorktreePath}
	claimed := current.ActiveWorkflow().Context() != nil && observed.Status == task.StatusInProgress &&
		metadataMatches(s.Paths, observed.OrpheusMetadata(), target)
	if !claimed {
		if reuse {
			return errors.New("task source no longer owns the prepared checkout")
		}
		if err := s.Backend.MarkInProgress(ctx, s.Task.ID, setup.Branch, setup.WorktreePath); err != nil {
			return fmt.Errorf("mark task in progress: %w", err)
		}
	}
	s.setup = &setup
	return nil
}

// SetupFromContext describes an established checkout without inspecting Git.
// The baseline remains the workflow's starting point, not the revision under review.
func SetupFromContext(c work.WorkContext, lifecycle TaskWorktreeLifecycle) Setup {
	return Setup{
		Branch:         c.TaskBranch,
		WorktreePath:   c.Directory,
		StartingCommit: c.Baseline.Commit,
		StartingTree:   c.Baseline.Tree,
		CheckpointRef:  c.CheckpointRef,
		Lifecycle:      lifecycle,
	}
}

func setupContext(setup Setup) work.WorkContext {
	return work.WorkContext{Directory: setup.WorktreePath, TaskBranch: setup.Branch, CheckpointRef: setup.CheckpointRef, Baseline: work.CodeIdentity{Commit: setup.StartingCommit, Tree: setup.StartingTree}}
}

// BaselineRef returns the workflow-owned retention ref for a task's prepared baseline.
func BaselineRef(repoID, taskID string, workflow int) string {
	return fmt.Sprintf("refs/orpheus/baselines/%s/%s/%d", hex.EncodeToString([]byte(repoID)), hex.EncodeToString([]byte(taskID)), workflow)
}
