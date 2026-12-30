package delivery

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

type reportedPublicationContext struct {
	owner       work.AttemptRef
	input       work.PublicationInput
	destination work.Destination
}

func (s *Service) reporter() progress.Reporter {
	return progress.OrNop(s.Reporter)
}

func (s *Service) reportContext(selected committedPublication, owner work.AttemptRef) error {
	if s.reportedContext != nil && s.reportedContext.owner.Equal(owner) {
		return nil
	}
	w, p := selected.workflow, selected.publication
	reviewPhase := w.Phases[p.Review.Phase].(*work.ReviewPhase)
	reviewedRef := reviewPhase.Scope.RevisionRef(p.Review.Phase)
	reviewed, err := w.Output(reviewedRef)
	if err != nil {
		return err
	}
	revNum, hasRevNum := w.RevisionNumber(reviewedRef)

	var fields []progress.Field
	disclosedPackaging := ""
	if s.reportedContext == nil {
		fields, disclosedPackaging = initialPublicationContextFields(w, p, reviewPhase, reviewed, revNum, hasRevNum)
	} else {
		fields, disclosedPackaging = updatedPublicationContextFields(
			s.reportedContext, p, reviewPhase, reviewed, revNum, hasRevNum, s.disclosedPackagingCommit,
		)
	}
	if len(fields) > 0 {
		if err := s.reporter().Context(fields...); err != nil {
			return err
		}
	}
	s.reportedContext = &reportedPublicationContext{
		owner:       owner,
		input:       p.Input,
		destination: p.Destination,
	}
	if disclosedPackaging != "" {
		s.disclosedPackagingCommit = disclosedPackaging
	}
	return nil
}

func (s *Service) disclosePackagingChanges(p *work.PublicationPhase) error {
	if p.Operation == nil || p.Operation.Public == nil {
		return nil
	}
	if p.Operation.Public.Tree == p.Input.Code.Tree {
		return nil
	}
	if s.disclosedPackagingCommit == p.Operation.Public.Commit {
		return nil
	}
	if err := s.reporter().Context(packagingTreeDisclosure(p)); err != nil {
		return err
	}
	s.disclosedPackagingCommit = p.Operation.Public.Commit
	return nil
}

func initialPublicationContextFields(
	w *work.Workflow,
	p *work.PublicationPhase,
	reviewPhase *work.ReviewPhase,
	reviewed *work.CodeOutput,
	revNum int,
	hasRevNum bool,
) ([]progress.Field, string) {
	var fields []progress.Field
	if flow := publicationFlowLabel(p.Target); flow != "" {
		fields = append(fields, progress.Fieldf("Flow", "%s", flow))
	}
	if dest := destinationLabel(p.Destination); dest != "" {
		fields = append(fields, progress.Fieldf("Destination", "%s", dest))
	}
	fields = append(fields, publicationInputFields(p, reviewed, revNum, hasRevNum)...)
	if p.Operation != nil && p.Operation.Public != nil {
		fields = append(fields, progress.Fieldf("Public commit", "%.7s", p.Operation.Public.Commit))
	}
	if delivered, ok := p.Delivery.(*work.PullRequestDelivery); ok && delivered.PullRequest.URL != "" {
		fields = append(fields, progress.Fieldf("PR", "%s", delivered.PullRequest.URL))
	}
	if outcome, err := w.ReviewOutcome(p.Review); err == nil && outcome == work.ReviewPassedWithWaivers {
		fields = append(fields, progress.Disclosure("Review passed with waivers"))
	}
	if p.Input.Provenance != work.InputReviewed {
		fields = append(fields, changedInputDisclosure(p, reviewed))
	}
	if reviewPhase.Scope.Destination != nil && *reviewPhase.Scope.Destination != p.Destination {
		fields = append(fields, destinationChangedDisclosure(*reviewPhase.Scope.Destination, p.Destination))
	}
	disclosedPackaging := ""
	if p.Operation != nil && p.Operation.Public != nil && p.Operation.Public.Tree != p.Input.Code.Tree {
		fields = append(fields, packagingTreeDisclosure(p))
		disclosedPackaging = p.Operation.Public.Commit
	}
	return fields, disclosedPackaging
}

func updatedPublicationContextFields(
	prev *reportedPublicationContext,
	p *work.PublicationPhase,
	reviewPhase *work.ReviewPhase,
	reviewed *work.CodeOutput,
	revNum int,
	hasRevNum bool,
	alreadyDisclosedPackaging string,
) ([]progress.Field, string) {
	var fields []progress.Field
	if p.Input.Code.CodeIdentity != prev.input.Code.CodeIdentity || p.Input.Provenance != prev.input.Provenance {
		fields = append(fields, publicationInputFields(p, reviewed, revNum, hasRevNum)...)
		if p.Input.Provenance != work.InputReviewed {
			fields = append(fields, changedInputDisclosure(p, reviewed))
		}
	}
	if p.Destination != prev.destination && reviewPhase.Scope.Destination != nil && *reviewPhase.Scope.Destination != p.Destination {
		fields = append(fields, destinationChangedDisclosure(*reviewPhase.Scope.Destination, p.Destination))
	}
	disclosedPackaging := ""
	if p.Operation != nil && p.Operation.Public != nil && p.Operation.Public.Tree != p.Input.Code.Tree && alreadyDisclosedPackaging != p.Operation.Public.Commit {
		fields = append(fields, packagingTreeDisclosure(p))
		disclosedPackaging = p.Operation.Public.Commit
	}
	return fields, disclosedPackaging
}

func publicationInputFields(p *work.PublicationPhase, reviewed *work.CodeOutput, revNum int, hasRevNum bool) []progress.Field {
	if p.Input.Provenance == work.InputReviewed {
		if hasRevNum {
			return []progress.Field{progress.Fieldf("Input", "R%d (%.7s)", revNum, p.Input.Code.Commit)}
		}
		return []progress.Field{progress.Fieldf("Input", "%.7s", p.Input.Code.Commit)}
	}
	var fields []progress.Field
	if hasRevNum {
		fields = append(fields, progress.Fieldf("Reviewed", "R%d (%.7s)", revNum, reviewed.Commit))
	} else {
		fields = append(fields, progress.Fieldf("Reviewed", "%.7s", reviewed.Commit))
	}
	fields = append(fields, progress.Fieldf("Input", "%.7s", p.Input.Code.Commit))
	return fields
}

func publicationFlowLabel(target work.PublicationTarget) string {
	switch t := target.(type) {
	case *work.PullRequestTarget:
		if t.Draft {
			return "Pull request (draft)"
		}
		return "Pull request (ready for review)"
	case *work.DirectMergeTarget:
		return "Direct merge"
	default:
		return ""
	}
}

func destinationLabel(dest work.Destination) string {
	if dest.Remote != "" {
		return dest.Remote + "/" + dest.Branch
	}
	return dest.Branch
}

func changedInputDisclosure(p *work.PublicationPhase, reviewed *work.CodeOutput) progress.Field {
	sameTree := p.Input.Code.Tree == reviewed.Tree
	switch p.Input.Provenance {
	case work.InputSynchronized:
		if sameTree {
			return progress.Disclosure("Synchronized input %.7s differs from reviewed %.7s (tree unchanged, not separately reviewed)", p.Input.Code.Commit, reviewed.Commit)
		}
		return progress.Disclosure("Synchronized input %.7s differs from reviewed %.7s (changes not reviewed)", p.Input.Code.Commit, reviewed.Commit)
	default:
		rel := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(p.Comparison.Relationship), "(not separately reviewed)"))
		if sameTree {
			if rel != "" {
				return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (%s; tree unchanged, not separately reviewed)", p.Input.Code.Commit, reviewed.Commit, rel)
			}
			return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (tree unchanged, not separately reviewed)", p.Input.Code.Commit, reviewed.Commit)
		}
		if rel != "" {
			return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (%s; changes not reviewed)", p.Input.Code.Commit, reviewed.Commit, rel)
		}
		return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (changes not reviewed)", p.Input.Code.Commit, reviewed.Commit)
	}
}

func destinationChangedDisclosure(reviewed, current work.Destination) progress.Field {
	if reviewed.Remote == current.Remote && reviewed.Branch == current.Branch {
		return progress.Disclosure("Destination changed since review: %.7s → %.7s", reviewed.Commit, current.Commit)
	}
	return progress.Disclosure(
		"Destination changed since review: %s (%.7s) → %s (%.7s)",
		destinationLabel(reviewed), reviewed.Commit,
		destinationLabel(current), current.Commit,
	)
}

func packagingTreeDisclosure(p *work.PublicationPhase) progress.Field {
	return progress.Disclosure(
		"Packaging changed tree %.7s → %.7s (commit %.7s); changes not reviewed",
		p.Input.Code.Tree, p.Operation.Public.Tree, p.Operation.Public.Commit,
	)
}

type prDeliveryFailureStage uint8

const (
	prDeliveryStageContent prDeliveryFailureStage = iota
	prDeliveryStagePRVerification
	prDeliveryStageBranchVerification
	prDeliveryStageSave
)

func (s *Service) reportPublicCommitSquashed(commit string) {
	s.reporter().Outcome(progress.Success("Squashed changes into public commit %.7s", commit))
}

func (s *Service) reportSelectedRepairedInput(commit string) {
	s.reporter().Outcome(progress.Info("Selected repaired input %.7s", commit))
}

func (s *Service) reportPublicBranchPush(branch string, result PublicBranchPush) {
	switch result {
	case PublicBranchPushed:
		s.reporter().Outcome(progress.Success("Pushed %s", branch))
	case PublicBranchConfirmed:
		s.reporter().Outcome(progress.Success("Confirmed remote branch %s", branch))
	}
}

func (s *Service) reportPRDelivery(url string, created bool) {
	if created {
		s.reporter().Outcome(progress.Success("Created PR %s", url))
		return
	}
	s.reporter().Outcome(progress.Success("Recovered PR %s", url))
}

func (s *Service) reportIncompletePRDelivery(obs prObservation, stage prDeliveryFailureStage) {
	format := incompletePRDeliveryFormat(obs.created, stage)
	s.reporter().Outcome(progress.Warning(format, obs.url).WithDetails(
		progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID),
	))
}

func incompletePRDeliveryFormat(created bool, stage prDeliveryFailureStage) string {
	prefix := "PR found: %s · "
	if created {
		prefix = "PR created: %s · "
	}
	switch stage {
	case prDeliveryStageContent:
		return prefix + "content verification incomplete"
	case prDeliveryStagePRVerification:
		return prefix + "final PR verification incomplete"
	case prDeliveryStageBranchVerification:
		return prefix + "remote branch verification incomplete"
	default:
		return prefix + "delivery not saved"
	}
}

func (s *Service) reportPRRefReleaseFailure(url string, saveFailed bool) {
	status := "private ref cleanup incomplete"
	if saveFailed {
		status = "private ref cleanup not saved"
	}
	if s.Task.OrpheusMetadata().PRURL != url {
		status += "; task link pending"
	}
	s.reporter().Outcome(progress.Warning("PR published at %s; "+status, url).WithDetails(
		progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID),
	))
}

func (s *Service) reportPRLinkSuccess(result prLinkResult) {
	switch result {
	case prLinkCreated:
		s.reporter().Outcome(progress.Success("Linked PR to task"))
	case prLinkConfirmed:
		s.reporter().Outcome(progress.Success("Confirmed PR link on task"))
	}
}

func (s *Service) reportPRLinkFailure(url string, result prLinkResult) {
	switch result {
	case prLinkConflict:
		s.reporter().Outcome(progress.Warning("PR published at %s; conflicting task PR metadata", url).WithDetails(
			progress.Fieldf("Next", "reconcile task PR metadata, then run orpheus task run %s", s.Task.ID),
		))
	default:
		s.reporter().Outcome(progress.Warning("PR published at %s; task link not confirmed", url).WithDetails(
			progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID),
		))
	}
}

func (s *Service) flushPendingDirectRefresh() {
	if s.pendingDirectRefresh == nil {
		return
	}
	report := s.pendingDirectRefresh
	s.pendingDirectRefresh = nil
	report()
}

func destinationRemote(dest work.Destination) string {
	if dest.Remote != "" {
		return dest.Remote
	}
	return "origin"
}

type directSyncPreconditionFailure struct {
	message string
	cause   error
}

func (e *directSyncPreconditionFailure) Error() string { return e.message }
func (e *directSyncPreconditionFailure) Unwrap() error { return e.cause }

func (s *Service) reportDirectSyncPreconditionFailure(err error, opts branchsync.TaskBranchSyncOptions) error {
	resume := progress.Fieldf("Resume with", "orpheus task run %s", s.Task.ID)

	var pre *branchsync.LocalSyncPreconditionError
	if errors.As(err, &pre) {
		switch pre.Kind {
		case branchsync.LocalSyncDirtyRepoCheckout:
			return s.reportDirtyDirectSyncCheckout("repository checkout", pre.Directory, err, resume)
		case branchsync.LocalSyncDirtyWorktree:
			return s.reportDirtyDirectSyncCheckout("task checkout", pre.Directory, err, resume)
		case branchsync.LocalSyncDestinationAdvanced:
			s.reporter().Outcome(progress.Failure("Cannot synchronize: destination advanced (%s)", pre.Destination).WithDetails(
				progress.Fieldf("Directory", "%s", pre.Directory),
				progress.Fieldf("", "Retry to synchronize against the updated destination."),
				resume,
			))
			return &directSyncPreconditionFailure{
				message: fmt.Sprintf("cannot synchronize: destination advanced (%s, directory: %s); resume with: orpheus task run %s", pre.Destination, pre.Directory, s.Task.ID),
				cause:   err,
			}
		case branchsync.LocalSyncFetchFailed:
			s.reporter().Outcome(progress.Failure("Cannot synchronize: failed to fetch %s", pre.Destination).WithDetails(
				progress.Fieldf("Directory", "%s", pre.Directory),
				progress.Fieldf("", "Check remote access and retry."),
				resume,
			))
			return &directSyncPreconditionFailure{
				message: fmt.Sprintf("cannot synchronize: failed to fetch %s (directory: %s): %v; resume with: orpheus task run %s", pre.Destination, pre.Directory, pre.Err, s.Task.ID),
				cause:   err,
			}
		}
	}

	s.reporter().Outcome(progress.Failure("Cannot synchronize: preconditions failed").WithDetails(
		progress.Fieldf("Directory", "%s", opts.Worktree),
		resume,
	))
	return &directSyncPreconditionFailure{
		message: fmt.Sprintf("cannot synchronize (directory: %s): %v; resume with: orpheus task run %s", opts.Worktree, err, s.Task.ID),
		cause:   err,
	}
}

func (s *Service) reportDirtyDirectSyncCheckout(label, dir string, err error, resume progress.Field) error {
	s.reporter().Outcome(progress.Failure("Cannot synchronize: "+label+" has uncommitted changes").WithDetails(
		progress.Fieldf("Directory", "%s", dir),
		progress.Fieldf("", "Commit, stash, or otherwise resolve your local changes."),
		resume,
	))
	return &directSyncPreconditionFailure{
		message: fmt.Sprintf("cannot synchronize: %s has uncommitted changes (directory: %s); commit, stash, or otherwise resolve your local changes, then resume with: orpheus task run %s", label, dir, s.Task.ID),
		cause:   err,
	}
}

func (s *Service) reportDirectSyncCompleted(dest work.Destination, commit string) {
	s.reporter().Outcome(progress.Success("Synchronized locally with %s at %.7s", destinationLabel(dest), commit))
}

func (s *Service) reportDirectSyncSaveFailure(commit string) {
	s.reporter().Outcome(progress.Warning("Local sync reached %.7s · result not saved", commit).WithDetails(
		progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID),
	))
}

func (s *Service) reportDirectSyncConflicts(files []string) {
	if len(files) == 0 {
		s.reporter().Outcome(progress.Warning("Merge conflicts detected"))
		return
	}
	s.reporter().Outcome(progress.Warning("Merge conflicts in %s", strings.Join(files, ", ")))
}

func (s *Service) reportDirectConflictResolved(commit string) {
	s.reporter().Outcome(progress.Success("Resolved conflicts locally at %.7s", commit))
}

func (s *Service) reportDirectConflictResolutionSaveFailure(commit string) {
	s.reporter().Outcome(progress.Warning("Resolved conflicts locally at %.7s · result not saved", commit).WithDetails(
		progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID),
	))
}

func (s *Service) reportDirectIntegrated(branch string) {
	s.reporter().Outcome(progress.Success("Integrated into local %s", branch))
}

func (s *Service) reportDirectIntegrationSaveFailure(branch, commit string) {
	s.reporter().Outcome(progress.Warning("Local %s updated to %.7s · integration not saved", branch, commit).WithDetails(
		progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID),
	))
}

func (s *Service) reportDirectIntegrationInvalidated(branch string) {
	s.reporter().Outcome(progress.Warning("Local integration of %s invalidated; recovery required", branch))
}

func (s *Service) reportDirectDestinationDelivery(dest work.Destination, commit string, status DirectDestinationPush) {
	switch status {
	case DirectDestinationPushed:
		s.reporter().Outcome(progress.Success("Pushed %s to %s", dest.Branch, destinationRemote(dest)))
	case DirectDestinationConfirmed:
		s.reporter().Outcome(progress.Success("Confirmed %s at %.7s", destinationLabel(dest), commit))
	}
}

func (s *Service) reportDirectPushFailure(branch, commit string) {
	s.reporter().Outcome(progress.Warning("Local %s integrated at %.7s · remote delivery not confirmed", branch, commit).WithDetails(
		progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID),
	))
}

func (s *Service) reportDirectDeliverySaveFailure(dest work.Destination, commit string, status DirectDestinationPush) {
	var outcome progress.Outcome
	switch status {
	case DirectDestinationPushed:
		outcome = progress.Warning("Pushed %s to %s (%.7s) · delivery not saved", dest.Branch, destinationRemote(dest), commit)
	default:
		outcome = progress.Warning("Confirmed %s at %.7s · delivery not saved", destinationLabel(dest), commit)
	}
	s.reporter().Outcome(outcome.WithDetails(
		progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID),
	))
}

func (s *Service) resolverRetryAdvice() progress.Field {
	return progress.Fieldf("Retry with", "orpheus task run %s", s.Task.ID)
}
