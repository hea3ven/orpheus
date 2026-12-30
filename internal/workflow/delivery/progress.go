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
	owner work.AttemptRef
	input work.CodeOutput
}

func (s *Service) reporter() progress.Reporter {
	return progress.OrNop(s.Reporter)
}

func (s *Service) reportContext(selected committedPublication, owner work.AttemptRef) error {
	w, p := selected.workflow, selected.publication
	if s.reportedContext != nil && s.reportedContext.owner.Equal(owner) && s.reportedContext.input == p.Input {
		return nil
	}
	reviewedRef := selected.review.Scope.RevisionRef(selected.reviewRef.Phase)
	reviewed, err := w.Output(reviewedRef)
	if err != nil {
		return err
	}
	revNum, hasRevNum := w.RevisionNumber(reviewedRef)

	var fields []progress.Field
	disclosedPackaging := ""
	disclosedDest := ""
	if s.reportedContext == nil {
		fields, disclosedPackaging, disclosedDest = initialPublicationContextFields(selected, reviewed, revNum, hasRevNum)
	} else {
		fields, disclosedPackaging = updatedPublicationContextFields(
			s.reportedContext, p, reviewed, revNum, hasRevNum, s.disclosedPackagingCommit,
		)
	}
	if len(fields) > 0 {
		if err := s.reporter().Context(fields...); err != nil {
			return err
		}
	}
	s.reportedContext = &reportedPublicationContext{
		owner: owner,
		input: p.Input,
	}
	if disclosedPackaging != "" {
		s.disclosedPackagingCommit = disclosedPackaging
	}
	if disclosedDest != "" {
		s.disclosedDestinationCommit = disclosedDest
	}
	return nil
}

func (s *Service) disclosePackagingChanges(p *work.PublicationPhase) error {
	if p.Packaging == nil || p.Packaging.Public == nil {
		return nil
	}
	if p.Packaging.Public.Tree == p.Input.Tree {
		return nil
	}
	if s.disclosedPackagingCommit == p.Packaging.Public.Commit {
		return nil
	}
	if err := s.reporter().Context(packagingTreeDisclosure(p)); err != nil {
		return err
	}
	s.disclosedPackagingCommit = p.Packaging.Public.Commit
	return nil
}

func (s *Service) discloseDestinationChange(reviewed, current work.Destination) error {
	if reviewed == current || s.disclosedDestinationCommit == current.Commit {
		return nil
	}
	if err := s.reporter().Context(destinationChangedDisclosure(reviewed, current)); err != nil {
		return err
	}
	s.disclosedDestinationCommit = current.Commit
	return nil
}

func (s *Service) discloseDirectState(selected committedPublication) error {
	w, p := selected.workflow, selected.publication
	reviewedRef := selected.review.Scope.RevisionRef(selected.reviewRef.Phase)
	reviewed, err := w.Output(reviewedRef)
	if err != nil {
		return err
	}
	revNum, hasRevNum := w.RevisionNumber(reviewedRef)

	if lastSync := p.LatestSync(); lastSync != nil && selected.review.Scope.Destination != nil {
		if err := s.discloseDestinationChange(*selected.review.Scope.Destination, lastSync.Destination); err != nil {
			return err
		}
	}

	// Check latest explicit manual repair result on sync or integration.
	if rec := latestManualDirectRecovery(p); rec != nil && rec.Result != reviewed.CodeIdentity && s.disclosedSyncCommit != rec.Result.Commit {
		fields := changedCodeFields(rec.Result, reviewed, revNum, hasRevNum, false)
		if err := s.reporter().Context(fields...); err != nil {
			return err
		}
		s.disclosedSyncCommit = rec.Result.Commit
		return nil
	}

	// Check latest completed direct sync result that diverged from packaged public commit.
	lastSync := p.LatestSync()
	if lastSync == nil || lastSync.Result == nil || p.Packaging == nil || p.Packaging.Public == nil {
		return nil
	}
	if *lastSync.Result == *p.Packaging.Public || *lastSync.Result == reviewed.CodeIdentity {
		return nil
	}
	if s.disclosedSyncCommit == lastSync.Result.Commit {
		return nil
	}
	synchronized := *lastSync.Result != lastSync.Source
	fields := changedCodeFields(*lastSync.Result, reviewed, revNum, hasRevNum, synchronized)
	if err := s.reporter().Context(fields...); err != nil {
		return err
	}
	s.disclosedSyncCommit = lastSync.Result.Commit
	return nil
}

func latestManualDirectRecovery(p *work.PublicationPhase) *work.DirectRecovery {
	if integ := p.LatestIntegration(); integ != nil && integ.Sync == len(p.DirectSyncs)-1 && integ.Recovery != nil && integ.Recovery.Kind == work.DirectRecoveryManualRepair {
		return integ.Recovery
	}
	if sync := p.LatestSync(); sync != nil && sync.Recovery != nil && sync.Recovery.Kind == work.DirectRecoveryManualRepair {
		return sync.Recovery
	}
	return nil
}

func initialPublicationContextFields(
	selected committedPublication,
	reviewed *work.CodeOutput,
	revNum int,
	hasRevNum bool,
) ([]progress.Field, string, string) {
	w, p := selected.workflow, selected.publication
	var fields []progress.Field
	if flow := publicationFlowLabel(p.Target); flow != "" {
		fields = append(fields, progress.Fieldf("Flow", "%s", flow))
	}
	dest := *selected.destination
	if sync := p.LatestSync(); sync != nil {
		dest = sync.Destination
	}
	if label := destinationLabel(dest); label != "" {
		fields = append(fields, progress.Fieldf("Destination", "%s", label))
	}
	fields = append(fields, publicationInputFields(p.Input.CodeIdentity, reviewed, revNum, hasRevNum)...)
	if p.Packaging != nil && p.Packaging.Public != nil {
		fields = append(fields, progress.Fieldf("Public commit", "%.7s", p.Packaging.Public.Commit))
	}
	if delivered, ok := p.Delivery.(*work.PullRequestDelivery); ok && delivered.PullRequest.URL != "" {
		fields = append(fields, progress.Fieldf("PR", "%s", delivered.PullRequest.URL))
	}
	if outcome, err := w.ReviewOutcome(selected.reviewRef); err == nil && outcome == work.ReviewPassedWithWaivers {
		fields = append(fields, progress.Disclosure("Review passed with waivers"))
	}
	if p.Input.CodeIdentity != reviewed.CodeIdentity {
		fields = append(fields, changedCodeDisclosure(p.Input.CodeIdentity, reviewed, false))
	}
	disclosedDest := ""
	if selected.review.Scope.Destination != nil && *selected.review.Scope.Destination != dest {
		fields = append(fields, destinationChangedDisclosure(*selected.review.Scope.Destination, dest))
		disclosedDest = dest.Commit
	}
	disclosedPackaging := ""
	if p.Packaging != nil && p.Packaging.Public != nil && p.Packaging.Public.Tree != p.Input.Tree {
		fields = append(fields, packagingTreeDisclosure(p))
		disclosedPackaging = p.Packaging.Public.Commit
	}
	return fields, disclosedPackaging, disclosedDest
}

func updatedPublicationContextFields(
	prev *reportedPublicationContext,
	p *work.PublicationPhase,
	reviewed *work.CodeOutput,
	revNum int,
	hasRevNum bool,
	alreadyDisclosedPackaging string,
) ([]progress.Field, string) {
	var fields []progress.Field
	if p.Input.CodeIdentity != prev.input.CodeIdentity {
		fields = append(fields, publicationInputFields(p.Input.CodeIdentity, reviewed, revNum, hasRevNum)...)
		if p.Input.CodeIdentity != reviewed.CodeIdentity {
			fields = append(fields, changedCodeDisclosure(p.Input.CodeIdentity, reviewed, false))
		}
	}
	disclosedPackaging := ""
	if p.Packaging != nil && p.Packaging.Public != nil && p.Packaging.Public.Tree != p.Input.Tree && alreadyDisclosedPackaging != p.Packaging.Public.Commit {
		fields = append(fields, packagingTreeDisclosure(p))
		disclosedPackaging = p.Packaging.Public.Commit
	}
	return fields, disclosedPackaging
}

func changedCodeFields(actual work.CodeIdentity, reviewed *work.CodeOutput, revNum int, hasRevNum, synchronized bool) []progress.Field {
	fields := publicationInputFields(actual, reviewed, revNum, hasRevNum)
	fields = append(fields, changedCodeDisclosure(actual, reviewed, synchronized))
	return fields
}

func publicationInputFields(actual work.CodeIdentity, reviewed *work.CodeOutput, revNum int, hasRevNum bool) []progress.Field {
	if actual == reviewed.CodeIdentity {
		if hasRevNum {
			return []progress.Field{progress.Fieldf("Input", "R%d (%.7s)", revNum, actual.Commit)}
		}
		return []progress.Field{progress.Fieldf("Input", "%.7s", actual.Commit)}
	}
	var fields []progress.Field
	if hasRevNum {
		fields = append(fields, progress.Fieldf("Reviewed", "R%d (%.7s)", revNum, reviewed.Commit))
	} else {
		fields = append(fields, progress.Fieldf("Reviewed", "%.7s", reviewed.Commit))
	}
	fields = append(fields, progress.Fieldf("Input", "%.7s", actual.Commit))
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

func changedCodeDisclosure(actual work.CodeIdentity, reviewed *work.CodeOutput, synchronized bool) progress.Field {
	sameTree := actual.Tree == reviewed.Tree
	if synchronized {
		if sameTree {
			return progress.Disclosure("Synchronized input %.7s differs from reviewed %.7s (tree unchanged, not separately reviewed)", actual.Commit, reviewed.Commit)
		}
		return progress.Disclosure("Synchronized input %.7s differs from reviewed %.7s (changes not reviewed)", actual.Commit, reviewed.Commit)
	}
	if sameTree {
		return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (tree unchanged, not separately reviewed)", actual.Commit, reviewed.Commit)
	}
	return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (changes not reviewed)", actual.Commit, reviewed.Commit)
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
		p.Input.Tree, p.Packaging.Public.Tree, p.Packaging.Public.Commit,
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
