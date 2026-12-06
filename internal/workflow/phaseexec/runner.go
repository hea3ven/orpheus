package phaseexec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/work"
)

type Store interface {
	// Load returns state owned by the caller, independent of other loads.
	Load(repositoryID, taskID string) (work.State, error)
	Save(work.State, work.StateVersion) (work.StateVersion, error)
}

// Runner is bound to a single task. Independent recording uses Commit while an
// attached effect runs without the progression lock.
type Runner struct {
	Store        Store
	Paths        state.Paths
	RepositoryID string
	TaskID       string
	Logger       *slog.Logger
}

func (r Runner) Load(ctx context.Context) (work.State, error) {
	if err := ctx.Err(); err != nil {
		return work.State{}, err
	}
	return r.Store.Load(r.RepositoryID, r.TaskID)
}

func (r Runner) lock(ctx context.Context, name string, f func() error) error {
	return state.WithGlobalMutationLockLogger(ctx, r.Paths, name, r.Logger, f)
}

// Execute takes ownership of current and saves required intent before the effect.
// It returns only committed state. A failed save discards the edited state
// without reloading; a preparation or update error attempts to reload it for
// recovery. If no committed state is available, the returned state is empty.
// Callers must not reuse the input or its aliases. ReleaseForEffect reloads
// independent checkpoints before recording the result, even without an update.
func (r Runner) Execute(ctx context.Context, current work.State, op Operation) (work.State, error) {
	return r.execute(ctx, current, op, r.lock, true)
}

// ExecuteHeld takes ownership of current like Execute, but uses the caller's
// existing global mutation lock. Operations cannot release that lock.
func (r Runner) ExecuteHeld(ctx context.Context, current work.State, op Operation) (work.State, error) {
	return r.execute(ctx, current, op, func(_ context.Context, _ string, f func() error) error { return f() }, false)
}

func (r Runner) execute(ctx context.Context, current work.State, op Operation, lock func(context.Context, string, func() error) error, canRelease bool) (work.State, error) {
	var prepared Prepared
	var observed Result
	err := lock(ctx, op.Name, func() error {
		if op.ReloadBeforePrepare {
			latest, err := r.Load(ctx)
			if err != nil {
				return err
			}
			current = latest
		}
		var err error
		prepared, err = op.Prepare(&current)
		if err != nil {
			return r.discardEdit(&current, err)
		}
		if prepared.Scope == ReleaseForEffect && !canRelease {
			return r.discardEdit(&current, errors.New("operation cannot release a caller-owned mutation scope"))
		}
		if prepared.Changed {
			if err := r.save(&current); err != nil {
				return err
			}
		}
		if prepared.Scope == ReleaseForEffect {
			return nil
		}
		if prepared.Run != nil {
			observed = prepared.Run(ctx)
		}
		if prepared.Reload {
			latest, err := r.Store.Load(r.RepositoryID, r.TaskID)
			if err != nil {
				return errors.Join(observed.Err, err)
			}
			current = latest
		}
		return errors.Join(observed.Err, r.record(&current, observed.Update))
	})
	if err != nil {
		return current, err
	}
	if prepared.Scope != ReleaseForEffect {
		return current, observed.Err
	}
	if prepared.Run != nil {
		observed = prepared.Run(ctx)
	}
	// Observed exits and recovery facts survive cancellation of their effect.
	recordErr := lock(context.WithoutCancel(ctx), op.Name, func() error {
		latest, err := r.Store.Load(r.RepositoryID, r.TaskID)
		if err != nil {
			return err
		}
		current = latest
		return r.record(&current, observed.Update)
	})
	return current, errors.Join(observed.Err, recordErr)
}

// Commit records a standalone checkpoint. A failed save returns empty state
// without reloading.
func (r Runner) Commit(ctx context.Context, change Change) (work.State, error) {
	var committed work.State
	err := r.lock(ctx, "record phase result", func() error {
		var err error
		committed, err = r.CommitHeld(ctx, change)
		return err
	})
	return committed, err
}

// CommitHeld records a checkpoint in an existing coordinated mutation scope.
// Like Commit, it loads current state so it cannot erase earlier observations.
func (r Runner) CommitHeld(ctx context.Context, change Change) (work.State, error) {
	current, err := r.Load(ctx)
	if err != nil {
		return current, err
	}
	err = r.record(&current, change)
	return current, err
}

func (r Runner) record(current *work.State, update Change) error {
	if update == nil {
		return nil
	}
	changed, err := update(current)
	if err != nil {
		return r.discardEdit(current, err)
	}
	if changed {
		return r.save(current)
	}
	return nil
}

func (r Runner) save(current *work.State) error {
	version, err := r.Store.Save(*current, current.Version)
	if err != nil {
		*current = work.State{}
		return &saveError{err: err}
	}
	current.Version = version
	return nil
}

func (r Runner) discardEdit(current *work.State, cause error) error {
	*current = work.State{}
	committed, err := r.Store.Load(r.RepositoryID, r.TaskID)
	if err != nil {
		return errors.Join(cause, fmt.Errorf("reload committed workflow state after failed edit: %w", err))
	}
	*current = committed
	return cause
}

type saveError struct{ err error }

func (e *saveError) Error() string { return "save workflow state: " + e.err.Error() }
func (e *saveError) Unwrap() error { return e.err }

// IsSaveError reports a failed workflow state save, even when joined with an
// effect error. Preparation, effect, and update errors are not save failures.
func IsSaveError(err error) bool {
	var target *saveError
	return errors.As(err, &target)
}

// AgentResults retains the deliberately independent write orderings. A failed
// first write never suppresses the second attempt or its error.
type AgentResults struct {
	Commit func(context.Context, Change) (work.State, error)
}

// The errors are returned separately in write order so phase owners can retain
// their purpose-specific diagnostics without merging the persistence attempts.
func (r AgentResults) UsageThenProcess(ctx context.Context, usage, process Change) (work.State, error, error) {
	ctx = context.WithoutCancel(ctx)
	_, first := r.Commit(ctx, usage)
	current, second := r.Commit(ctx, process)
	return current, first, second
}
func (r AgentResults) ProcessThenUsage(ctx context.Context, process, usage Change) (work.State, error, error) {
	ctx = context.WithoutCancel(ctx)
	_, first := r.Commit(ctx, process)
	current, second := r.Commit(ctx, usage)
	return current, first, second
}
