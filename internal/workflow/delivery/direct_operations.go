package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

func (s *Service) nextDirect(ctx context.Context, current work.State, selected committedPublication) (PhaseSelection, error) {
	owner, p := selected.owner(current), selected.publication
	prepOp, err := s.nextPublicPreparation(ctx, owner, p)
	if err != nil {
		return PhaseSelection{}, err
	}
	if prepOp != nil {
		return run(*prepOp), nil
	}
	if s.resyncNeeded {
		s.resyncNeeded = false
		return run(s.mergeDirectSync(ctx, owner)), nil
	}
	lastSync := p.LatestSync()
	if lastSync == nil || lastSync.Recovery != nil {
		if err := s.discloseDirectState(selected); err != nil {
			return PhaseSelection{}, err
		}
		return run(s.mergeDirectSync(ctx, owner)), nil
	}
	syncIndex := len(p.DirectSyncs) - 1
	if lastSync.Result == nil {
		return run(s.nextResolver(owner, syncIndex)), nil
	}
	if err := s.discloseDirectState(selected); err != nil {
		return PhaseSelection{}, err
	}
	lastInteg := p.LatestIntegration()
	if lastInteg == nil || lastInteg.Sync < syncIndex {
		return run(s.prepareIntegration(ctx, owner, syncIndex)), nil
	}
	if lastInteg.Recovery != nil {
		return run(s.mergeDirectSync(ctx, owner)), nil
	}
	if lastInteg.Result == nil || lastInteg.InvalidatedAt != nil {
		return PhaseSelection{}, errors.New("unrecorded or invalidated integration needs explicit operator restoration or manual repair")
	}
	return run(s.pushIntegration(owner, len(p.Integrations)-1)), nil
}

func (s *Service) mergeDirectSync(ctx context.Context, owner work.AttemptRef) phaseexec.Operation {
	return sharedOperation("synchronize direct publication", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		s.freshConflict = false
		s.resolverLaunch = nil
		s.resolverObserved = false

		fixed := w.FixedDestination()
		opts := directSyncOptions(s.Source.Repository, w.Context(), fixed.Branch)
		preparedSync, err := branchsync.PrepareLocalTaskBranchSync(ctx, s.DirectGit, opts)
		if err != nil {
			return phaseexec.Prepared{}, s.reportDirectSyncPreconditionFailure(err, opts)
		}
		head := preparedSync.PreviousHead()
		tree, err := s.DirectGit.CommitTree(ctx, opts.Worktree, head)
		if err != nil {
			return phaseexec.Prepared{}, s.reportDirectSyncPreconditionFailure(err, opts)
		}
		input := work.CodeIdentity{Commit: head, Tree: tree}
		remote := fixed.Remote
		if remote == "" {
			remote = "origin"
		}
		dest := work.Destination{Remote: remote, Branch: fixed.Branch, Commit: preparedSync.DestinationCommit()}
		if _, review, err := w.PublicationReview(owner.Phase); err == nil && review != nil && review.Scope.Destination != nil {
			if err := s.discloseDestinationChange(*review.Scope.Destination, dest); err != nil {
				return phaseexec.Prepared{}, err
			}
		}
		syncIndex := len(p.DirectSyncs)
		if preparedSync.AlreadyCurrent() {
			observed := input
			p.DirectSyncs = append(p.DirectSyncs, work.DirectPublicationSync{
				StartedAt:   time.Now().UTC(),
				Source:      input,
				Destination: dest,
				Result:      &observed,
			})
			return phaseexec.Prepared{Changed: true}, nil
		}
		p.DirectSyncs = append(p.DirectSyncs, work.DirectPublicationSync{
			StartedAt:   time.Now().UTC(),
			Source:      input,
			Destination: dest,
		})
		return phaseexec.Prepared{Changed: true, Run: func(ctx context.Context) phaseexec.Result {
			return s.executeDirectSyncMerge(ctx, owner, syncIndex, opts, dest, preparedSync)
		}}, nil
	})
}

func (s *Service) executeDirectSyncMerge(
	ctx context.Context,
	owner work.AttemptRef,
	syncIndex int,
	opts branchsync.TaskBranchSyncOptions,
	dest work.Destination,
	preparedSync branchsync.PreparedLocalTaskBranchSync,
) phaseexec.Result {
	synced, err := branchsync.ExecuteLocalTaskBranchSync(ctx, s.DirectGit, preparedSync)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	if synced.Status == branchsync.TaskBranchSyncConflicted {
		files := append([]string(nil), synced.ConflictFiles...)
		var resolverErr error
		if s.ConflictResolver == nil {
			resolverErr = errors.New("direct sync conflicts require a configured resolver; continue task run for restoration or manual repair")
		} else {
			s.freshConflict = true
		}
		s.reportDirectSyncConflicts(files)
		return phaseexec.Result{Err: resolverErr, Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
			if syncIndex < 0 || syncIndex >= len(p.DirectSyncs) {
				return false, phaseexec.ErrStaleInput
			}
			p.DirectSyncs[syncIndex].ConflictFiles = files
			return true, nil
		})}
	}
	current, err := InspectPublicationCheckout(ctx, s.Git, opts.Worktree, opts.Branch)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	observed := work.CodeIdentity{Commit: current.Commit, Tree: current.Tree}
	if synced.Status == branchsync.TaskBranchSyncUpdated {
		s.afterExecute = func(err error) {
			if err != nil {
				s.reportDirectSyncSaveFailure(observed.Commit)
				return
			}
			s.reportDirectSyncCompleted(dest, observed.Commit)
		}
	}
	return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		if syncIndex < 0 || syncIndex >= len(p.DirectSyncs) {
			return false, phaseexec.ErrStaleInput
		}
		p.DirectSyncs[syncIndex].Result = &observed
		return true, nil
	})}
}

func (s *Service) prepareIntegration(ctx context.Context, owner work.AttemptRef, syncIndex int) phaseexec.Operation {
	return sharedOperation("prepare direct integration", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		if err := s.checkRootAvailable(ctx, w.Context().TaskBranch); err != nil {
			return phaseexec.Prepared{}, err
		}
		req := directIntegrationRequest(s.Source.Repository, w, p, syncIndex)
		source, advanced, err := PreflightDirectIntegration(ctx, s.DirectGit, req)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		if advanced {
			s.resyncNeeded = true
			return phaseexec.Prepared{}, nil
		}
		integIndex := len(p.Integrations)
		p.Integrations = append(p.Integrations, work.DirectIntegration{
			Sync:      syncIndex,
			StartedAt: time.Now().UTC(),
		})
		return phaseexec.Prepared{Changed: true, Run: func(ctx context.Context) phaseexec.Result {
			result, err := FastForwardDirectDestination(ctx, s.DirectGit, req, source)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			observed := work.CodeIdentity{Commit: result.Commit, Tree: result.Tree}
			s.afterExecute = func(err error) {
				if err != nil {
					s.reportDirectIntegrationSaveFailure(req.Destination, observed.Commit)
					return
				}
				s.reportDirectIntegrated(req.Destination)
			}
			return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
				if integIndex < 0 || integIndex >= len(p.Integrations) {
					return false, phaseexec.ErrStaleInput
				}
				p.Integrations[integIndex].Result = &observed
				return true, nil
			})}
		}}, nil
	})
}

func (s *Service) pushIntegration(owner work.AttemptRef, integIndex int) phaseexec.Operation {
	return sharedOperation("push direct integration", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		integ := &p.Integrations[integIndex]
		dest := p.DirectSyncs[integ.Sync].Destination
		req := directIntegrationRequest(s.Source.Repository, w, p, integ.Sync)
		result := revisions.Record{Commit: integ.Result.Commit, Tree: integ.Result.Tree}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			delivered, err := PushDirectIntegration(ctx, s.DirectGit, req, result)
			if err != nil {
				if errors.Is(err, ErrDestinationAdvanced) {
					at := time.Now().UTC()
					s.reportDirectIntegrationInvalidated(dest.Branch)
					return phaseexec.Result{Err: err, Update: invalidateIntegration(owner, integIndex, at)}
				}
				s.reportDirectPushFailure(dest.Branch, result.Commit)
				return phaseexec.Result{Err: err}
			}
			s.afterExecute = func(err error) {
				if err != nil {
					s.reportDirectDeliverySaveFailure(dest, delivered.Revision.Commit, delivered.Status)
					return
				}
				s.reportDirectDestinationDelivery(dest, delivered.Revision.Commit, delivered.Status)
			}
			return phaseexec.Result{Update: directDelivery(owner)}
		}}, nil
	})
}

func directDelivery(owner work.AttemptRef) phaseexec.Change {
	return change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		p.Delivery = &work.DirectDelivery{ObservedAt: time.Now().UTC()}
		return true, nil
	})
}

func (s *Service) nextPublicPreparation(ctx context.Context, owner work.AttemptRef, p *work.PublicationPhase) (*phaseexec.Operation, error) {
	if p.Packaging == nil {
		if s.preflight == nil || !s.preflight.owner.Equal(owner) || s.preflight.input != p.Input {
			op := s.publicPreflight(owner, false)
			return &op, nil
		}
		op := s.packagePublic(ctx, owner)
		return &op, nil
	}
	if p.Packaging.Public == nil {
		return nil, errors.New("publication packaging needs an interactive restore-or-manual-repair decision; continue task run")
	}
	if needsRefRelease(p) {
		op := s.releaseHistory(owner)
		return &op, nil
	}
	return nil, nil
}
