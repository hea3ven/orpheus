package phaseexec

import (
	"context"
	"log/slog"

	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/work"
)

// PIDCheckpoint waits through brief mutation contention from an immediately
// started child's handoff. The attached launcher kills and reaps on failure.
func PIDCheckpoint(paths state.Paths, logger *slog.Logger, operation string, owner work.AttemptRef, record func() error) error {
	attrs := []slog.Attr{slog.String("repo_id", owner.RepositoryID), slog.String("task_id", owner.TaskID), slog.Int("attempt", owner.Phase)}
	return state.WithGlobalMutationLockRetry(context.Background(), paths, operation, logger, record, attrs...)
}
