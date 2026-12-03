// Package finalization reconciles verified delivery with source closure and
// independently retryable, non-forced cleanup.
package finalization

import (
	"context"
	"errors"
	"fmt"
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

	reported bool
	finished bool
	observed task.Task
	cleanup  *WorktreeCleanupResult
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
func (s *Service) Next(current work.State) (phaseexec.Selection[struct{}, Outcome], error) {
	_, final, _ := selected(&current)
	if final == nil || final.ClosureIntentAt == nil {
		return phaseexec.Run[struct{}, Outcome](recordClosureIntent()), nil
	}
	if s.finished {
		return phaseexec.Return[struct{}](s.outcome(current)), nil
	}
	if !s.reported && s.Progress != nil {
		if err := s.Progress(current); err != nil {
			return phaseexec.Selection[struct{}, Outcome]{}, err
		}
		s.reported = true
	}
	if final.Closure == nil {
		return phaseexec.Run[struct{}, Outcome](s.closeOperation()), nil
	}
	return phaseexec.Run[struct{}, Outcome](s.cleanupOperation()), nil
}

// Execute shares finalization's operation error policy without choosing its next
// step. A cleanup receipt failure is reported in the outcome returned by Next.
func (s *Service) Execute(ctx context.Context, current work.State, op phaseexec.Operation, execute func(context.Context, work.State, phaseexec.Operation) (work.State, error)) (work.State, error) {
	committed, err := execute(ctx, current, op)
	if err == nil {
		return committed, nil
	}
	if _, final, _ := selected(&current); final == nil || final.Closure == nil {
		return committed, fmt.Errorf("finalize task %s source closure: %w", s.Task.ID, err)
	}
	if s.cleanup == nil {
		return committed, err
	}
	s.cleanup.Reason = joinCleanupReason(s.cleanup.Reason, "could not record local cleanup history: "+err.Error())
	return committed, nil
}

// Run drives Finalization for sync, which supplies its held-lock executor.
func (s *Service) Run(ctx context.Context, current work.State, execute func(context.Context, work.State, phaseexec.Operation) (work.State, error)) (work.State, Outcome, error) {
	for {
		selection, err := s.Next(current)
		if err != nil {
			return current, Outcome{}, err
		}
		if outcome, ok := selection.Outcome(); ok {
			return current, outcome, nil
		}
		op, _ := selection.Operation()
		current, err = s.Execute(ctx, current, op, execute)
		if err != nil {
			return current, Outcome{}, err
		}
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

func (s *Service) outcome(current work.State) Outcome {
	result := Outcome{Task: s.observed, Cleanup: s.cleanup}
	w := &current.Workflows[len(current.Workflows)-1]
	prerequisite, _ := w.FinalizationContext(len(w.Phases) - 1)
	result.PRURL = prerequisite.PullRequest.URL
	return result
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
		directory := w.Context().Directory
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			return s.cleanWorktree(ctx, view, directory)
		}}, nil
	}}
}

func (s *Service) cleanWorktree(ctx context.Context, view taskstate.TaskState, directory string) phaseexec.Result {
	observed, err := s.Backend.Get(ctx, s.Task.ID)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	s.observed, s.finished = observed, true
	if directory == s.Repository.Path {
		return phaseexec.Result{}
	}
	confirmed, err := s.Backend.Get(ctx, s.Task.ID)
	if err != nil {
		s.cleanup = &WorktreeCleanupResult{Outcome: WorktreeCleanupUnsafe, Worktree: directory, Reason: "confirm source closure before cleanup: " + err.Error()}
		return phaseexec.Result{}
	}
	if confirmed.Status != task.StatusClosed {
		s.cleanup = &WorktreeCleanupResult{Outcome: WorktreeCleanupUnsafe, Worktree: directory, Reason: "task source did not confirm closure before cleanup"}
		return phaseexec.Result{}
	}
	result := CleanClosedTaskWorktree(ctx, ClosedTaskWorktreeCleanupOptions{Paths: s.Paths, Repository: s.Repository, Task: confirmed, TaskState: view, Fix: true, Git: s.Git})
	s.cleanup = &result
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
