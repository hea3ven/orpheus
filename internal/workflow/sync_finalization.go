package workflow

import (
	"context"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
)

func (s SyncService) finalizeTask(ctx context.Context, target syncTarget, snapshot work.State) (SyncResult, error) {
	if !finalization.Pending(snapshot, target.source.Repository.Path) {
		return s.skip(target, taskstate.RunAttempt{}, "task is closed"), nil
	}
	result := s.skip(target, taskstate.RunAttempt{}, "")
	phase := finalization.Service{Paths: s.Paths, Repository: target.source.Repository, Task: target.task, Backend: target.backend, Git: s.CleanupGit, Logger: s.Logger,
		Progress: func(work.State) error { return s.notify(target, "") }}
	_, outcome, err := phase.Run(ctx, snapshot, s.syncRunner(target).ExecuteHeld)
	if err != nil {
		return SyncResult{}, err
	}
	result.Task, result.WorktreeCleanup = outcome.Task, outcome.Cleanup
	result.Status, result.Reason = SyncStatusFinalized, "destination delivery verified; backend task was closed"
	if outcome.PRURL != "" {
		result.PRURL = outcome.PRURL
		result.Status, result.Reason = SyncStatusPRMerged, "PR is merged; backend task was closed"
	}
	return result, nil
}
