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
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

type Backend interface {
	task.Getter
	task.CloseMutator
}

// Service is scoped to one selected task and invocation. Its scratch values
// carry presentation results, not a durable progress cursor.
type Service struct {
	Paths       state.Paths
	Repository  task.Repository
	Task        task.Task
	Backend     Backend
	Git         tasktarget.CleanupGit
	Progress    func(work.State) error
	Reporter    progress.Reporter
	LiveHandoff bool

	reported        bool
	contextReported bool
	afterExecute    func(error)
	observed        *Outcome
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
	if err := s.reportContext(current); err != nil {
		return phaseexec.Operation{}, err
	}
	w, final, _ := selected(&current)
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
	op := s.cleanupOperation()
	op.SharedMutation = w.Context().Directory != s.Repository.Path
	return op, nil
}

// Execute returns a terminal outcome once cleanup has been observed. A failed
// cleanup receipt does not undo that observation or drive another selection.
func (s *Service) Execute(ctx context.Context, current work.State, op phaseexec.Operation, execute func(context.Context, work.State, phaseexec.Operation) (work.State, error)) (work.State, *Outcome, error) {
	_, final, _ := selected(&current)
	closureRecorded := final != nil && final.Closure != nil
	s.afterExecute = nil
	committed, err := execute(ctx, current, op)
	afterExecute := s.afterExecute
	s.afterExecute = nil
	if afterExecute != nil {
		afterExecute(err)
	}
	if err == nil {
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
	// A retry admitted with a closed source only needs to confirm the
	// receipt. Only the shared operation may issue Close.
	allowClose := s.Task.Status != task.StatusClosed
	return phaseexec.Operation{Name: "close delivered task source", SharedMutation: allowClose, Prepare: func(current *work.State) (phaseexec.Prepared, error) {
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
			return s.closeTaskSource(ctx, allowClose, prerequisite.CloseReason())
		}}, nil
	}}
}

func (s *Service) closeTaskSource(ctx context.Context, allowClose bool, closeReason string) phaseexec.Result {
	// Reconcile authoritative status after an ambiguous Close response or
	// failed receipt. Never blindly repeat the source mutation.
	observed, err := s.Backend.Get(ctx, s.Task.ID)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	closedNow := false
	if allowClose && observed.Status != task.StatusClosed {
		if err := s.Backend.Close(ctx, s.Task.ID); err != nil {
			return phaseexec.Result{Err: err}
		}
		closedNow = true
		observed, err = s.Backend.Get(ctx, s.Task.ID)
		if err != nil {
			return phaseexec.Result{Err: err}
		}
	}
	if observed.Status != task.StatusClosed {
		return phaseexec.Result{Err: errors.New("task-source closure was not independently observed")}
	}
	s.afterExecute = func(execErr error) {
		if execErr == nil {
			s.reportTaskClosed(closedNow)
			return
		}
		if phaseexec.IsSaveError(execErr) {
			s.reportTaskClosureSaveFailure(closedNow)
		}
	}
	closure := work.TaskClosure{At: time.Now().UTC(), Reason: closeReason}
	return phaseexec.Result{Update: func(saved *work.State) (bool, error) {
		_, final, err := selected(saved)
		if err != nil {
			return false, err
		}
		final.Closure = &closure
		return true, nil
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
	s.afterExecute = func(execErr error) {
		if s.observed == nil {
			return
		}
		s.reportWorktreeCleanup(s.observed.Cleanup, directory, execErr)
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
