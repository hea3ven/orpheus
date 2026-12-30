package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// DirectGit provides local synchronization and split integration
// effects. It deliberately has no PR or task-branch delivery operation.

func directSyncOptions(repo task.Repository, selected committedPublication) branchsync.TaskBranchSyncOptions {
	return branchsync.TaskBranchSyncOptions{RepoPath: repo.Path, Worktree: selected.prepared.Directory, Branch: selected.prepared.TaskBranch, DefaultBranch: selected.destination.Branch}
}

func directIntegrationRequest(repo task.Repository, w *work.Workflow, p *work.PublicationPhase) DirectIntegrationRequest {
	prepared := w.Context()
	source := w.PublicSync(p).Result
	return DirectIntegrationRequest{
		Repository: repo, Directory: prepared.Directory, Branch: prepared.TaskBranch,
		Destination: p.Destination.Branch, DestinationCommit: p.Destination.Commit,
		Source: revisions.Record{Commit: source.Commit, Tree: source.Tree},
	}
}

func (s *Service) renewedDirectPlan(ctx context.Context, selected committedPublication, input work.CodeIdentity, destination work.Destination, disclosure string, keepSync bool) (*work.PublicationPhase, error) {
	p := selected.publication
	plan := publicationContinuation(p)
	plan.Input = work.PublicationInput{
		Code:       work.CodeOutput{CodeIdentity: input, RetainedRef: "refs/heads/" + selected.prepared.TaskBranch},
		Provenance: work.InputOperator,
	}
	plan.Destination = destination
	plan.PreparedFrom = p.PreparedFrom
	if plan.PreparedFrom == nil {
		plan.PreparedFrom = &work.PublicationRef{Phase: selected.phaseIndex}
	}
	if keepSync {
		plan.Input.Provenance = work.InputSynchronized
		plan.SyncFrom = p.SyncFrom
		if plan.SyncFrom == nil {
			plan.SyncFrom = &work.PublicationRef{Phase: selected.phaseIndex}
		}
	}

	// A squash can reproduce the reviewed commit. Compare against the recorded
	// revision, not the preparation input, which may include operator edits.
	review := selected.workflow.Phases[p.Review.Phase].(*work.ReviewPhase)
	reviewed, err := selected.workflow.Output(review.Scope.RevisionRef(p.Review.Phase))
	if err != nil {
		return nil, err
	}
	if input == reviewed.CodeIdentity {
		plan.Input.Provenance = work.InputReviewed
		plan.Comparison = work.PublicationComparison{Relationship: "reviewed"}
		return &plan, nil
	}

	prepared := selected.workflow.PublicPreparation(p)
	changes := prepared.Comparison.Changes + prepared.Operation.InputChanges
	if input.Commit != prepared.Operation.Public.Commit {
		diff, err := DescribePublicChanges(ctx, s.DirectGit, selected.prepared.Directory, prepared.Operation.Public.Commit, input.Commit)
		if err != nil {
			return nil, err
		}
		changes += diff
	}
	disclosure += "\n" + changes
	plan.Comparison = work.PublicationComparison{Relationship: "public history continuation (not separately reviewed)", Changes: disclosure}
	return &plan, nil
}

func (s *Service) refreshDirectPublication(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Change, error) {
	if p.NeedsPublicationRecovery() {
		return nil, nil
	}
	prepared := w.PublicPreparation(p)
	if prepared.PrivateRefsReleasedAt == nil {
		return nil, nil
	}
	if p.Integration != nil {
		return s.refreshDirectIntegration(ctx, owner, w, p)
	}
	destination, err := revisions.ObserveDestination(ctx, s.Git, w.Context().Directory, w.FixedDestination().Branch)
	if err != nil {
		return nil, err
	}
	current, err := InspectPublicationCheckout(ctx, s.Git, w.Context().Directory, w.Context().TaskBranch)
	if err != nil {
		if w.PublicSync(p) == nil && p.Consent != nil && errors.Is(err, revisions.ErrCheckoutDirty) {
			return nil, nil
		}
		return nil, err
	}
	expected := *prepared.Operation.Public
	if p.PreparedFrom != nil {
		expected = p.Input.Code.CodeIdentity
	}
	sync := w.PublicSync(p)
	if sync != nil && sync.Result != nil {
		expected = *sync.Result
	}
	if current.Commit == expected.Commit && current.Tree == expected.Tree && destination == p.Destination &&
		(current.Tree == prepared.Operation.Public.Tree || p.Input.Code.CodeIdentity == expected) {
		return nil, nil
	}
	selected := committedPublication{workflowIndex: owner.Workflow, phaseIndex: owner.Phase, workflow: w, publication: p, prepared: w.Context()}
	input := work.CodeIdentity{Commit: current.Commit, Tree: current.Tree}
	keep := sync != nil && sync.Result != nil && *sync.Result == input && sync.Destination == destination
	plan, err := s.renewedDirectPlan(ctx, selected, input, destination, "Actual public checkout or destination changed; no additional task review was performed", keep)
	if err != nil {
		return nil, err
	}
	return appendPublication(owner, plan), nil
}

func (s *Service) refreshDirectIntegration(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Change, error) {
	integration := p.Integration
	dest := p.Destination
	req := directIntegrationRequest(s.Source.Repository, w, p)
	destination, err := revisions.ObserveDestination(ctx, s.DirectGit, req.Repository.Path, req.Destination)
	if err != nil {
		return nil, err
	}
	// Independently observed delivery wins over later local edits. It is not a
	// grant to push changed input, and the original exact result is reconciled.
	if destination.Commit == integration.Result.Commit {
		if err := VerifyDirectIntegration(ctx, s.DirectGit, req.Repository.Path, req.DestinationCommit, req.Source); err != nil {
			return nil, err
		}
		commit := integration.Result.Commit
		s.afterExecute = func(err error) {
			if err != nil {
				s.reportDirectDeliverySaveFailure(dest, commit, DirectDestinationConfirmed)
				return
			}
			s.pendingDirectRefresh = func() {
				s.reportDirectDestinationDelivery(dest, commit, DirectDestinationConfirmed)
			}
		}
		return directDelivery(owner), nil
	}
	checkpoints, err := InspectDirectIntegrationCheckpoints(ctx, s.DirectGit, req)
	if err != nil {
		return nil, err
	}
	source := work.CodeIdentity{Commit: checkpoints.Source.Commit, Tree: checkpoints.Source.Tree}
	localDestination := work.CodeIdentity{Commit: checkpoints.Destination.Commit, Tree: checkpoints.Destination.Tree}
	if destination == p.Destination && source == *w.PublicSync(p).Result && localDestination == *integration.Result {
		return nil, nil
	}
	at := time.Now().UTC()
	branch := dest.Branch
	s.afterExecute = func(err error) {
		if err == nil {
			s.pendingDirectRefresh = func() {
				s.reportDirectIntegrationInvalidated(branch)
			}
		}
	}
	return change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		p.Integration.InvalidatedAt = &at
		return true, nil
	}), nil
}
