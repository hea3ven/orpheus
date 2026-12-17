package state

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/logging"
)

const (
	globalMutationLockDir  = "locks"
	globalMutationLockFile = "mutation.lock"
	lockWaitLimit          = 3 * time.Second
	lockRetryInterval      = 10 * time.Millisecond
)

// LockAcquisitionError reports a failed lock acquisition.
type LockAcquisitionError struct {
	Operation string
	Path      string
	Err       error
}

// Error returns an actionable lock acquisition failure.
func (e *LockAcquisitionError) Error() string {
	if e == nil {
		return "failed to acquire lock"
	}

	operation := strings.TrimSpace(e.Operation)
	if operation == "" {
		operation = "mutation"
	}

	message := "failed to acquire lock for " + operation
	if e.Path != "" {
		message += ": " + e.Path
	}
	if errors.Is(e.Err, errLockBusy) {
		return fmt.Sprintf("%s: timed out after %s; check for a competing command before retrying", message, lockWaitLimit)
	}
	if e.Err != nil {
		message += ": " + e.Err.Error()
	}
	return message
}

// Unwrap returns the underlying acquisition error.
func (e *LockAcquisitionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type mutationLock struct {
	path      string
	releaseFn func() error
	released  bool
}

// WithGlobalMutationLock runs mutate while holding the global mutation lock.
func WithGlobalMutationLock(paths Paths, operation string, mutate func() error) error {
	return WithGlobalMutationLockLogger(context.Background(), paths, operation, nil, mutate)
}

// WithGlobalMutationLockLogger runs mutate while holding the global mutation lock and emits diagnostics.
func WithGlobalMutationLockLogger(
	ctx context.Context,
	paths Paths,
	operation string,
	logger *slog.Logger,
	mutate func() error,
	attrs ...slog.Attr,
) (err error) {
	if mutate == nil {
		return errors.New("global mutation lock callback is nil")
	}

	lockPath := globalMutationLockPathCandidate(paths)
	span := logging.Start(ctx, logger, "global mutation lock", lockAttrs(operation, lockPath, attrs...)...)
	lock, err := paths.acquireGlobalMutationLock(ctx, operation)
	if err != nil {
		span.FinishError(ctx, err)
		return err
	}
	span.Finish(ctx, logging.StatusSuccess)

	held := logging.Start(ctx, logger, "global mutation lock held", lockAttrs(operation, lock.path, attrs...)...)
	defer func() {
		if releaseErr := lock.release(); releaseErr != nil {
			if err != nil {
				err = errors.Join(err, releaseErr)
				held.FinishError(ctx, err)
				return
			}
			err = releaseErr
			held.FinishError(ctx, releaseErr)
			return
		}
		held.FinishError(ctx, err)
	}()

	return mutate()
}

// AcquireProcessLock takes exclusive ownership until release or process exit.
func (p Paths) AcquireProcessLock(ctx context.Context, rel, operation string) (func() error, error) {
	path, err := p.DataPath(rel)
	if err != nil {
		return nil, err
	}
	return acquireWithRetry(ctx, operation, path, func() (func() error, error) {
		return p.backend.acquireProcessLock(path, false)
	})
}

// Only acquisition can be retried. Neither the mutation nor release runs here.
func acquireWithRetry(ctx context.Context, operation, path string, try func() (func() error, error)) (func() error, error) {
	deadline := time.Now().Add(lockWaitLimit)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, err := try()
		if err == nil {
			return release, nil
		}
		remaining := time.Until(deadline)
		if errors.Is(err, errLockBusy) && remaining > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(min(lockRetryInterval, remaining)):
			}
			if time.Now().Before(deadline) {
				continue
			}
		}
		return nil, &LockAcquisitionError{Operation: operation, Path: path, Err: err}
	}
}

// WaitForProcessLock waits through contention without a deadline or
// cancellation. Use it to reclaim ownership for already observed results.
func (p Paths) WaitForProcessLock(rel string) (func() error, error) {
	path, err := p.DataPath(rel)
	if err != nil {
		return nil, err
	}
	release, err := p.backend.acquireProcessLock(path, true)
	if err != nil {
		return nil, &LockAcquisitionError{Operation: "resume task mutation", Path: path, Err: err}
	}
	return release, nil
}

func lockAttrs(operation string, path string, attrs ...slog.Attr) []slog.Attr {
	lockAttrs := []slog.Attr{
		slog.String("component", "state"),
		slog.String("operation", "mutation_lock"),
		slog.String("semantic_operation", operation),
		slog.String("path", path),
	}
	lockAttrs = append(lockAttrs, attrs...)
	return lockAttrs
}

func (p Paths) acquireGlobalMutationLock(ctx context.Context, operation string) (*mutationLock, error) {
	lockPath, err := p.DataPath(filepath.Join(globalMutationLockDir, globalMutationLockFile))
	if err != nil {
		return nil, &LockAcquisitionError{
			Operation: operation,
			Path:      globalMutationLockPathCandidate(p),
			Err:       err,
		}
	}
	release, err := acquireWithRetry(ctx, operation, lockPath, func() (func() error, error) {
		return p.backend.acquireLock(lockPath, directoryMode, fileMode)
	})
	if err != nil {
		return nil, err
	}

	return &mutationLock{path: lockPath, releaseFn: release}, nil
}

func globalMutationLockPathCandidate(paths Paths) string {
	return filepath.Join(paths.dataRoot, globalMutationLockDir, globalMutationLockFile)
}

func (l *mutationLock) release() error {
	if l == nil || l.released {
		return nil
	}
	l.released = true

	if l.releaseFn == nil {
		return nil
	}
	return l.releaseFn()
}
