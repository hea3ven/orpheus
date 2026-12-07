// Package finalization reconciles verified delivery with source closure and
// independently retryable, non-forced cleanup.
package finalization

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

type Backend interface {
	task.Getter
	task.CloseMutator
}

// Service is scoped to one selected task and invocation. Its scratch values
// carry presentation results, not a durable progress cursor.
type Service struct {
	Paths      state.Paths
	Repository task.Repository
	Task       task.Task
	Backend    Backend
	Git        ClosedTaskWorktreeGit
	Progress   func(work.State) error
	Logger     *slog.Logger

	reported bool
	observed *Outcome
}

// Outcome separates observed source closure from optional cleanup observations.
// A PR URL identifies PR merge; its absence identifies direct delivery.
type Outcome struct {
	Task    task.Task
	PRURL   string
	Cleanup *WorktreeCleanupResult
}

// recordClosureIntent records the first durable fact of Finalization. It
// deliberately has no source effect; only a later operation can close the task.
func recordClosureIntent() phaseexec.Operation {
	return phaseexec.Operation{Name: "record task closure intent", Prepare: func(snapshot *work.State) (phaseexec.Prepared, error) {
		w := snapshot.ActiveWorkflow()
		if w == nil {
			return phaseexec.Prepared{}, phaseexec.ErrStaleInput
		}
		final, ok := w.LastPhase().(*work.FinalizationPhase)
		if !ok {
			final = &work.FinalizationPhase{}
			w.Phases = append(w.Phases, final)
		}
		if _, err := w.FinalizationContext(len(w.Phases) - 1); err != nil {
			return phaseexec.Prepared{}, err
		}
		if final.ClosureIntentAt != nil {
			return phaseexec.Prepared{}, nil
		}
		at := time.Now().UTC()
		final.ClosureIntentAt = &at
		return phaseexec.Prepared{Changed: true}, nil
	}}
}

// Pending is used by batch admission as well as the selected phase. A recorded
// source closure does not make a retained dedicated worktree stop being retryable.
func Pending(snapshot work.State, repoPath string) bool {
	if len(snapshot.Workflows) == 0 {
		return false
	}
	w := &snapshot.Workflows[len(snapshot.Workflows)-1]
	if publication, ok := w.LastPhase().(*work.PublicationPhase); ok {
		_, delivered := publication.Delivery.(*work.DirectDelivery)
		return delivered
	}
	if external, ok := w.LastPhase().(*work.ExternalReviewPhase); ok {
		return external.Outcome != nil && external.Outcome.State == work.PRMerged
	}
	final, ok := w.LastPhase().(*work.FinalizationPhase)
	if !ok {
		return false
	}
	if final.Closure == nil {
		return true
	}
	if w.Context().Directory == repoPath {
		return false
	}
	for _, observation := range final.Cleanup {
		if _, removed := observation.(*work.WorktreeRemoved); removed {
			return false
		}
	}
	return true
}

// Next selects intent, source closure, or cleanup from the committed state.
func (s *Service) Next(current work.State) (phaseexec.Operation, error) {
	_, final, _ := selected(&current)
	if final == nil || final.ClosureIntentAt == nil {
		return recordClosureIntent(), nil
	}
	if !s.reported && s.Progress != nil {
		if err := s.Progress(current); err != nil {
			return phaseexec.Operation{}, err
		}
		s.reported = true
	}
	if final.Closure == nil {
		return s.closeOperation(), nil
	}
	return s.cleanupOperation(), nil
}

// Execute returns a terminal outcome once cleanup has been observed. A failed
// cleanup receipt does not undo that observation or drive another selection.
func (s *Service) Execute(ctx context.Context, current work.State, op phaseexec.Operation, execute func(context.Context, work.State, phaseexec.Operation) (work.State, error)) (work.State, *Outcome, error) {
	_, final, _ := selected(&current)
	closureRecorded := final != nil && final.Closure != nil
	committed, err := execute(ctx, current, op)
	if err == nil {
		if !closureRecorded {
			s.logClosure(ctx, committed)
		}
		return committed, s.observed, nil
	}
	if !closureRecorded {
		return committed, nil, fmt.Errorf("finalize task %s source closure: %w", s.Task.ID, err)
	}
	if !phaseexec.IsSaveError(err) || s.observed == nil || s.observed.Cleanup == nil {
		return committed, nil, err
	}
	cleanup := s.observed.Cleanup
	cleanup.Reason = joinCleanupReason(cleanup.Reason, "could not record local cleanup history: "+err.Error())
	return committed, s.observed, nil
}

func (s *Service) logClosure(ctx context.Context, committed work.State) {
	_, final, _ := selected(&committed)
	if final == nil || final.Closure == nil || s.Logger == nil {
		return
	}
	s.Logger.InfoContext(ctx, "task closure confirmed",
		slog.String("component", "workflow"),
		slog.String("operation", "finalize_task"),
		slog.String("repo_id", s.Repository.ID),
		slog.String("task_id", s.Task.ID),
		slog.String("reason", final.Closure.Reason),
	)
}

// Run drives Finalization for sync, which supplies its held-lock executor.
func (s *Service) Run(ctx context.Context, current work.State, execute func(context.Context, work.State, phaseexec.Operation) (work.State, error)) (work.State, Outcome, error) {
	for {
		op, err := s.Next(current)
		if err != nil {
			return current, Outcome{}, err
		}
		saved, outcome, err := s.Execute(ctx, current, op, execute)
		if err != nil {
			return saved, Outcome{}, err
		}
		if outcome != nil {
			return saved, *outcome, nil
		}
		current = saved
	}
}

func selected(current *work.State) (*work.Workflow, *work.FinalizationPhase, error) {
	if len(current.Workflows) == 0 {
		return nil, nil, errors.New("closure handler requires a controller-selected finalization phase")
	}
	w := &current.Workflows[len(current.Workflows)-1]
	final, ok := w.LastPhase().(*work.FinalizationPhase)
	if !ok {
		return nil, nil, errors.New("closure handler requires a controller-selected finalization phase")
	}
	return w, final, nil
}

func (s *Service) closeOperation() phaseexec.Operation {
	return phaseexec.Operation{Name: "close delivered task source", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		w, final, err := selected(current)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		prerequisite, err := w.FinalizationContext(len(w.Phases) - 1)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		if final.ClosureIntentAt == nil {
			return phaseexec.Prepared{}, errors.New("source closure requires recorded intent")
		}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			// Reconcile authoritative status after an ambiguous Close response or
			// failed receipt. Never blindly repeat the source mutation.
			current, err := s.Backend.Get(ctx, s.Task.ID)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			if current.Status != task.StatusClosed {
				if err := s.Backend.Close(ctx, s.Task.ID); err != nil {
					return phaseexec.Result{Err: err}
				}
			}
			observed, err := s.Backend.Get(ctx, s.Task.ID)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			if observed.Status != task.StatusClosed {
				return phaseexec.Result{Err: errors.New("task-source closure was not independently observed")}
			}
			closure := work.TaskClosure{At: time.Now().UTC(), Reason: prerequisite.CloseReason()}
			return phaseexec.Result{Update: func(saved *work.State) (bool, error) {
				_, final, err := selected(saved)
				if err != nil {
					return false, err
				}
				final.Closure = &closure
				return true, nil
			}}
		}}, nil
	}}
}

func (s *Service) cleanupOperation() phaseexec.Operation {
	return phaseexec.Operation{Name: "clean finalized worktree", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		w, final, err := selected(current)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		if final.Closure == nil {
			return phaseexec.Prepared{}, errors.New("cleanup requires observed source closure")
		}
		view, err := taskstate.Project(*current)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		// Project validated the prerequisite. Capture presentation data before
		// recording cleanup so the outcome does not depend on that write.
		prerequisite, _ := w.FinalizationContext(len(w.Phases) - 1)
		directory := w.Context().Directory
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			return s.cleanWorktree(ctx, view, directory, prerequisite.PullRequest.URL)
		}}, nil
	}}
}

func (s *Service) cleanWorktree(ctx context.Context, view taskstate.TaskState, directory, prURL string) phaseexec.Result {
	observed, err := s.Backend.Get(ctx, s.Task.ID)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	s.observed = &Outcome{Task: observed, PRURL: prURL}
	if directory == s.Repository.Path {
		return phaseexec.Result{}
	}
	confirmed, err := s.Backend.Get(ctx, s.Task.ID)
	if err != nil {
		s.observed.Cleanup = &WorktreeCleanupResult{Outcome: WorktreeCleanupUnsafe, Worktree: directory, Reason: "confirm source closure before cleanup: " + err.Error()}
		return phaseexec.Result{}
	}
	if confirmed.Status != task.StatusClosed {
		s.observed.Cleanup = &WorktreeCleanupResult{Outcome: WorktreeCleanupUnsafe, Worktree: directory, Reason: "task source did not confirm closure before cleanup"}
		return phaseexec.Result{}
	}
	result := CleanClosedTaskWorktree(ctx, ClosedTaskWorktreeCleanupOptions{Paths: s.Paths, Repository: s.Repository, Task: confirmed, TaskState: view, Fix: true, Git: s.Git})
	s.observed.Cleanup = &result
	var observation work.CleanupObservation
	switch result.Outcome {
	case WorktreeCleanupRemoved:
		observation = &work.WorktreeRemoved{At: time.Now().UTC(), Evidence: "Native non-forced worktree removal completed"}
	case WorktreeCleanupAlreadyAbsent:
		observation = &work.WorktreeRemoved{At: time.Now().UTC(), Evidence: "Native inspection independently confirmed worktree absent"}
	case WorktreeCleanupUnsafe, WorktreeCleanupFailed:
		observation = &work.WorktreeRetained{At: time.Now().UTC(), Reason: result.Reason, Evidence: "Closed-task cleanup observed refusal or failure"}
	}
	if observation == nil {
		return phaseexec.Result{}
	}
	return phaseexec.Result{Update: func(saved *work.State) (bool, error) {
		_, final, err := selected(saved)
		if err != nil {
			return false, err
		}
		if final.Closure == nil {
			return false, errors.New("cleanup requires observed source closure")
		}
		final.Cleanup = append(final.Cleanup, observation)
		return true, nil
	}}
}
