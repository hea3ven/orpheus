package workflow

import (
	"context"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/finalization"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// enterFinalization checks the candidate against the same durable prerequisite
// that closure uses. Entry saves no closure intent and runs no source effects.
func enterFinalization() phaseexec.Operation {
	return phaseexec.Operation{Name: "enter finalization", Prepare: func(snapshot *work.State) (phaseexec.Prepared, error) {
		w := snapshot.ActiveWorkflow()
		if w == nil {
			return phaseexec.Prepared{}, phaseexec.ErrStaleInput
		}
		w.Phases = append(w.Phases, &work.FinalizationPhase{})
		if _, err := w.FinalizationContext(len(w.Phases) - 1); err != nil {
			return phaseexec.Prepared{}, err
		}
		return phaseexec.Prepared{Changed: true}, nil
	}}
}

func (s SyncService) enterAndFinalizeTask(ctx context.Context, target syncTarget, snapshot work.State) (SyncResult, error) {
	current, err := s.syncRunner(target).ExecuteHeld(ctx, snapshot, enterFinalization())
	if err != nil {
		return SyncResult{}, err
	}
	return s.finalizeTask(ctx, target, current)
}

func (s SyncService) finalizeTask(ctx context.Context, target syncTarget, snapshot work.State) (SyncResult, error) {
	if !finalization.Pending(snapshot, target.source.Repository.Path) {
		return s.skip(target, taskstate.RunAttempt{}, "task is closed"), nil
	}
	result := s.skip(target, taskstate.RunAttempt{}, "")
	if err := s.notify(target, ""); err != nil {
		return result, err
	}
	phase := finalization.Service{Paths: s.Paths, Repository: target.source.Repository, Task: target.task, Backend: target.backend, Git: s.CleanupGit}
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
