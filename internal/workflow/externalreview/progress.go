package externalreview

import (
	"strings"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

func (s *Service) reporter() progress.Reporter {
	return progress.OrNop(s.Reporter)
}

func (s *Service) reportContext(w *work.Workflow, external *work.ExternalReviewPhase, publication *work.PublicationPhase) error {
	if s.contextReported {
		return nil
	}
	fields := externalReviewContextFields(w, external, publication, s.Task.ID)
	if len(fields) > 0 {
		if err := s.reporter().Context(fields...); err != nil {
			return err
		}
	}
	s.contextReported = true
	return nil
}

func externalReviewContextFields(
	w *work.Workflow,
	external *work.ExternalReviewPhase,
	publication *work.PublicationPhase,
	taskID string,
) []progress.Field {
	var fields []progress.Field
	if delivered, ok := publication.Delivery.(*work.PullRequestDelivery); ok && delivered.PullRequest.URL != "" {
		fields = append(fields, progress.Fieldf("PR", "%s", delivered.PullRequest.URL))
	}
	sourceBranch := ""
	if prepared := w.Context(); prepared != nil {
		sourceBranch = strings.TrimSpace(prepared.TaskBranch)
	}
	destBranch := ""
	if dest, err := w.ReviewDestination(publication.Review); err == nil && dest != nil {
		destBranch = strings.TrimSpace(dest.Branch)
	}
	if destBranch == "" {
		destBranch = strings.TrimSpace(publication.Destination.Branch)
	}
	switch {
	case sourceBranch != "" && destBranch != "":
		fields = append(fields, progress.Fieldf("Branch", "%s → %s", sourceBranch, destBranch))
	case sourceBranch != "":
		fields = append(fields, progress.Fieldf("Branch", "%s", sourceBranch))
	}
	if external.Outcome != nil {
		switch external.Outcome.State {
		case work.PRMerged:
			fields = append(fields, progress.Fieldf("Status", "PR merged"))
		case work.PRClosedUnmerged:
			fields = append(fields, progress.Fieldf("Status", "PR closed without merging").WithDetails(
				progress.Fieldf("", "Task remains open"),
				progress.Fieldf("Cancel with", "orpheus task cancel %s", taskID),
			))
		}
	}
	return fields
}

func (s *Service) retryField() progress.Field {
	return progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID)
}

func (s *Service) inspectAndRetryField() progress.Field {
	return progress.Fieldf("Next", "inspect checkout, then retry with orpheus task run %s", s.Task.ID)
}

func (s *Service) reportPROpen() {
	s.reporter().Outcome(progress.Info("PR still open"))
}

func (s *Service) reportPRMerged() {
	s.reporter().Outcome(progress.Success("PR merged"))
}

func (s *Service) reportPRClosedUnmerged() {
	s.reporter().Outcome(progress.Warning("PR closed without merging").WithDetails(
		progress.Fieldf("", "Task remains open"),
		progress.Fieldf("Cancel with", "orpheus task cancel %s", s.Task.ID),
	))
}

func (s *Service) reportPROutcomeSaveFailure(state work.PRState) {
	switch state {
	case work.PRMerged:
		s.reporter().Outcome(progress.Warning("PR merged · observation not saved").WithDetails(s.retryField()))
	case work.PRClosedUnmerged:
		s.reporter().Outcome(progress.Warning("PR closed without merging · observation not saved").WithDetails(
			progress.Fieldf("", "Task remains open"),
			s.retryField(),
		))
	}
}

func (s *Service) reportSyncSkipped(reason string) {
	s.reporter().Outcome(progress.Warning("Branch sync skipped: %s", reason))
}

func (s *Service) reportBranchUpToDate() {
	s.reporter().Outcome(progress.Success("Branch up to date"))
}

func (s *Service) reportBatchLocalAheadUnchanged(opts branchsync.TaskBranchSyncOptions) {
	s.reporter().Outcome(progress.Info("Local branch %s already includes %s; batch sync left remote unchanged", opts.Branch, opts.DefaultBranch))
}

func (s *Service) reportConflictFreeUnchanged(opts branchsync.TaskBranchSyncOptions) {
	s.reporter().Outcome(progress.Success("No merge conflicts with %s; batch sync left %s unchanged", opts.DefaultBranch, opts.Branch))
}

func (s *Service) reportLocalAheadPendingPush(opts branchsync.TaskBranchSyncOptions, head string) {
	s.reporter().Outcome(progress.Info("Local branch %s already includes %s (%.7s); remote is behind", opts.Branch, opts.DefaultBranch, head))
}

func (s *Service) reportLocalMerge(opts branchsync.TaskBranchSyncOptions, head string) {
	s.reporter().Outcome(progress.Success("Merged %s into local %s (%.7s)", opts.DefaultBranch, opts.Branch, head))
}

func (s *Service) reportLocalMergeSaveFailure(opts branchsync.TaskBranchSyncOptions, head string) {
	s.reporter().Outcome(progress.Warning("Merged %s into local %s (%.7s) · local result not saved", opts.DefaultBranch, opts.Branch, head).WithDetails(
		s.inspectAndRetryField(),
	))
}

func (s *Service) reportMergeConflicts(files []string) {
	if len(files) == 0 {
		s.reporter().Outcome(progress.Warning("Merge conflicts detected"))
		return
	}
	s.reporter().Outcome(progress.Warning("Merge conflicts in %s", strings.Join(files, ", ")))
}

func (s *Service) reportConflictResolverMissing() {
	s.reporter().Outcome(progress.Failure("Merge conflicts require a configured conflict resolver"))
}

func (s *Service) reportInterruptedBeforeResolver() {
	s.reporter().Outcome(progress.Warning("Branch sync interrupted before conflict resolution").WithDetails(
		s.retryField(),
	))
}

func (s *Service) reportUnresolvedConflicts(files []string) {
	if len(files) == 0 {
		s.reporter().Outcome(progress.Failure("Unresolved merge conflicts remain"))
		return
	}
	s.reporter().Outcome(progress.Failure("Unresolved merge conflicts remain in %s", strings.Join(files, ", ")))
}

func (s *Service) reportCommitResolutionFailed() {
	s.reporter().Outcome(progress.Failure("Could not commit resolved merge"))
}

func (s *Service) reportConflictsResolvedLocally(head string) {
	s.reporter().Outcome(progress.Success("Resolved conflicts locally at %.7s", head))
}

func (s *Service) reportConflictsResolvedSaveFailure(head string) {
	s.reporter().Outcome(progress.Warning("Resolved conflicts locally at %.7s · local result not saved", head).WithDetails(
		s.inspectAndRetryField(),
	))
}

func (s *Service) reportBranchPushed(branch, head string) {
	s.reporter().Outcome(progress.Success("Pushed %s (%.7s)", branch, head))
}

func (s *Service) reportBranchPushSaveFailure(branch, head string) {
	s.reporter().Outcome(progress.Warning("Pushed %s (%.7s) · remote confirmation not saved", branch, head).WithDetails(
		s.retryField(),
	))
}

func (s *Service) reportBranchPushFailed(branch string) {
	s.reporter().Outcome(progress.Failure("Could not push %s", branch))
}

func (s *Service) reportBranchPushUnconfirmed(branch, head string) {
	s.reporter().Outcome(progress.Warning("Local %s at %.7s · remote push not confirmed", branch, head).WithDetails(
		s.retryField(),
	))
}

func (s *Service) reportBranchConfirmedDuringRecovery(branch, head string) {
	s.reporter().Outcome(progress.Success("Confirmed PR branch %s at %.7s", branch, head))
}

func (s *Service) reportBranchConfirmSaveFailure(branch, head string) {
	s.reporter().Outcome(progress.Warning("Confirmed PR branch %s at %.7s · recovery result not saved", branch, head).WithDetails(
		s.retryField(),
	))
}

func (s *Service) reportCheckpointRestored(head string, withRetry bool) {
	outcome := progress.Success("Restored branch checkpoint %.7s", head)
	if withRetry {
		outcome = outcome.WithDetails(s.retryField())
	}
	s.reporter().Outcome(outcome)
}

func (s *Service) reportCheckpointRestoreSaveFailure(head string) {
	s.reporter().Outcome(progress.Warning("Restored branch checkpoint %.7s · recovery result not saved", head).WithDetails(
		s.retryField(),
	))
}

func (s *Service) reportCheckpointUnchanged(head string, withRetry bool) {
	outcome := progress.Success("Verified branch checkpoint %.7s unchanged", head)
	if withRetry {
		outcome = outcome.WithDetails(s.retryField())
	}
	s.reporter().Outcome(outcome)
}

func (s *Service) reportCheckpointUnchangedSaveFailure(head string) {
	s.reporter().Outcome(progress.Warning("Verified branch checkpoint %.7s unchanged · recovery result not saved", head).WithDetails(
		s.retryField(),
	))
}

func (s *Service) reportResolverLive(reason string) {
	s.reporter().Outcome(progress.Warning("Conflict resolver is still live (%s)", reason).WithDetails(
		progress.Fieldf("Next", "wait for it to finish, then retry with orpheus task run %s", s.Task.ID),
	))
}

func (s *Service) reportSyncUnresolved(reason string, inspectCheckout bool) {
	detail := s.retryField()
	if inspectCheckout {
		detail = s.inspectAndRetryField()
	}
	s.reporter().Outcome(progress.Warning("Branch sync still unresolved: %s", reason).WithDetails(detail))
}

func branchSyncAt(current work.State, ref work.AttemptRef) *work.BranchSync {
	if ref.BranchSync == nil || ref.Workflow < 0 || ref.Workflow >= len(current.Workflows) {
		return nil
	}
	w := &current.Workflows[ref.Workflow]
	if ref.Phase < 0 || ref.Phase >= len(w.Phases) {
		return nil
	}
	p, ok := w.Phases[ref.Phase].(*work.ExternalReviewPhase)
	if !ok || *ref.BranchSync < 0 || *ref.BranchSync >= len(p.BranchSyncs) {
		return nil
	}
	return &p.BranchSyncs[*ref.BranchSync]
}

func syncSettledWithPush(saved work.State, ref work.AttemptRef) bool {
	sync := branchSyncAt(saved, ref)
	return sync != nil && sync.Push != nil
}

func syncSettledWithRollback(saved work.State, ref work.AttemptRef) bool {
	sync := branchSyncAt(saved, ref)
	return sync != nil && sync.Rollback != nil
}
func (s *Service) resolverRecoveryAdvice(rollbackErr error) progress.Field {
	if rollbackErr != nil {
		return progress.Fieldf("Next", "inspect `orpheus task show workflow %s` before retrying `orpheus task run %s`", s.Task.ID, s.Task.ID)
	}
	return progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID)
}
