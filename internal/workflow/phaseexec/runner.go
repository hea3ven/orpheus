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

// Runner uses the caller's task session for progression and checkpoints.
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

// Execute takes ownership of current and saves required intent before the effect.
// Callers must not reuse the input or its aliases. A failed save discards the
// edited state without reloading; a preparation or update error attempts to
// reload committed state for recovery.
func (r Runner) Execute(ctx context.Context, current work.State, op Operation) (work.State, error) {
	run := func() error { return r.execute(ctx, &current, op) }
	var err error
	if op.SharedMutation {
		err = state.WithGlobalMutationLockLogger(ctx, r.Paths, op.Name, r.Logger, run)
	} else {
		err = run()
	}
	return current, err
}

func (r Runner) execute(ctx context.Context, current *work.State, op Operation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if op.ReloadBeforePrepare {
		latest, err := r.Store.Load(r.RepositoryID, r.TaskID)
		if err != nil {
			return err
		}
		*current = latest
	}
	prepared, err := op.Prepare(current)
	if err != nil {
		return r.discardEdit(current, err)
	}
	if prepared.Changed {
		if err := r.save(current); err != nil {
			return err
		}
	}
	if prepared.Run == nil {
		return nil
	}
	observed := prepared.Run(ctx)
	if observed.beforeEffect {
		// Reservations need a live command. Actual observations survive cancellation.
		if observed.Err != nil {
			return observed.Err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if prepared.ReloadAfterEffect {
		latest, err := r.Store.Load(r.RepositoryID, r.TaskID)
		if err != nil {
			return errors.Join(observed.Err, err)
		}
		*current = latest
	}
	return errors.Join(observed.Err, r.record(current, observed.Update))
}

// Commit loads the latest owned state so a standalone checkpoint cannot erase
// earlier observations. A failed save returns empty state without reloading.
func (r Runner) Commit(ctx context.Context, change Change) (work.State, error) {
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
	firstState, first := r.Commit(ctx, usage)
	secondState, second := r.Commit(ctx, process)
	current := secondState
	if second != nil && first == nil {
		current = firstState
	}
	return current, first, second
}
func (r AgentResults) ProcessThenUsage(ctx context.Context, process, usage Change) (work.State, error, error) {
	ctx = context.WithoutCancel(ctx)
	firstState, first := r.Commit(ctx, process)
	secondState, second := r.Commit(ctx, usage)
	current := secondState
	if second != nil && first == nil {
		current = firstState
	}
	return current, first, second
}
