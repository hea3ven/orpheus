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

func directSyncOptions(repo task.Repository, prepared *work.WorkContext, destBranch string) branchsync.TaskBranchSyncOptions {
	return branchsync.TaskBranchSyncOptions{RepoPath: repo.Path, Worktree: prepared.Directory, Branch: prepared.TaskBranch, DefaultBranch: destBranch}
}

func directIntegrationRequest(repo task.Repository, w *work.Workflow, p *work.PublicationPhase, syncIndex int) DirectIntegrationRequest {
	prepared := w.Context()
	sync := &p.DirectSyncs[syncIndex]
	return DirectIntegrationRequest{
		Repository:        repo,
		Directory:         prepared.Directory,
		Branch:            prepared.TaskBranch,
		Destination:       sync.Destination.Branch,
		DestinationCommit: sync.Destination.Commit,
		Source:            revisions.Record{Commit: sync.Result.Commit, Tree: sync.Result.Tree},
	}
}

func (s *Service) refreshDirectPublication(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Change, error) {
	if p.NeedsPublicationRecovery() {
		return nil, nil
	}
	if p.PrivateRefsReleasedAt == nil {
		return nil, s.verifyPackagedCheckout(ctx, w, *p.Packaging.Public)
	}
	if integ := p.ActiveIntegration(); integ != nil {
		return s.refreshDirectIntegration(ctx, owner, w, p, len(p.Integrations)-1)
	}
	current, err := InspectPublicationCheckout(ctx, s.Git, w.Context().Directory, w.Context().TaskBranch)
	if err != nil {
		if errors.Is(err, revisions.ErrCheckoutDirty) {
			return nil, nil
		}
		return nil, err
	}
	expected, ok := p.ExpectedPublicHead()
	if ok && (current.Commit != expected.Commit || current.Tree != expected.Tree) {
		return nil, s.verifyPackagedCheckout(ctx, w, expected)
	}
	return nil, nil
}

func (s *Service) refreshDirectIntegration(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase, integIndex int) (phaseexec.Change, error) {
	integration := &p.Integrations[integIndex]
	sync := &p.DirectSyncs[integration.Sync]
	dest := sync.Destination
	req := directIntegrationRequest(s.Source.Repository, w, p, integration.Sync)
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
	if destination == sync.Destination && source == *sync.Result && localDestination == *integration.Result {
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
	return invalidateIntegration(owner, integIndex, at), nil
}

func invalidateIntegration(owner work.AttemptRef, integIndex int, at time.Time) phaseexec.Change {
	return change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		if integIndex < 0 || integIndex >= len(p.Integrations) {
			return false, phaseexec.ErrStaleInput
		}
		if p.Integrations[integIndex].InvalidatedAt != nil {
			return false, nil
		}
		p.Integrations[integIndex].InvalidatedAt = &at
		return true, nil
	})
}
