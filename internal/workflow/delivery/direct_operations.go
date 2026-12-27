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
	owner, p, w := selected.owner(current), selected.publication, selected.workflow
	prepared := w.PublicPreparation(p)
	if prepared == p {
		selected, err := s.nextPublicPreparation(owner, p)
		if err != nil {
			return PhaseSelection{}, err
		}
		if selected != nil {
			return run(*selected), nil
		}
	}
	sync := w.PublicSync(p)
	if sync == nil {
		if s.syncInput != nil {
			return run(s.mergeDirectSync(owner)), nil
		}
		return run(s.beginDirectSync(owner)), nil
	}
	if sync.Result == nil {
		return run(s.nextResolver(owner)), nil
	}
	if sync.Result.Commit != prepared.Operation.Public.Commit && p.Input.Code.CodeIdentity != *sync.Result {
		return run(s.renewSynchronizedInput(owner, *sync.Result, sync.Destination)), nil
	}
	if p.Integration == nil {
		return run(s.prepareIntegration(ctx, owner)), nil
	}
	if p.Integration.Result == nil {
		return PhaseSelection{}, errors.New("unrecorded integration needs explicit operator restoration or manual repair")
	}
	return run(s.pushIntegration(owner)), nil
}

func (s *Service) beginDirectSync(owner work.AttemptRef) phaseexec.Operation {
	// Observe the checkout before reserving the destructive merge intent.
	return operation("inspect direct sync input", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			current, err := InspectPublicationCheckout(ctx, s.Git, w.Context().Directory, w.Context().TaskBranch)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			s.syncInput = &work.CodeIdentity{Commit: current.Commit, Tree: current.Tree}
			return phaseexec.Result{}
		}}, nil
	})
}

func (s *Service) mergeDirectSync(owner work.AttemptRef) phaseexec.Operation {
	return sharedOperation("synchronize direct publication", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		input := *s.syncInput
		dest := p.Destination
		p.DirectSync = &work.DirectPublicationSync{StartedAt: time.Now().UTC(), Source: input, Destination: dest}
		selected := committedPublication{prepared: w.Context(), destination: &p.Destination}
		opts := directSyncOptions(s.Source.Repository, selected)
		return phaseexec.Prepared{Changed: true, Run: func(ctx context.Context) phaseexec.Result {
			synced, err := branchsync.BeginLocalTaskBranchSync(ctx, s.DirectGit, opts, dest.Commit)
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
					p.DirectSync.ConflictFiles = files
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
				p.DirectSync.Result = &observed
				return true, nil
			})}
		}}, nil
	})
}

func (s *Service) renewSynchronizedInput(owner work.AttemptRef, input work.CodeIdentity, destination work.Destination) phaseexec.Operation {
	return operation("select synchronized publication input", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		selected := committedPublication{workflowIndex: owner.Workflow, phaseIndex: owner.Phase, workflow: w, publication: p, prepared: w.Context()}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			plan, err := s.renewedDirectPlan(ctx, selected, input, destination, "Local destination synchronization; result has not been separately task reviewed", true)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			return phaseexec.Result{Update: appendPublication(owner, plan)}
		}}, nil
	})
}

func (s *Service) prepareIntegration(ctx context.Context, owner work.AttemptRef) phaseexec.Operation {
	return sharedOperation("prepare direct integration", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		// Authorization does not reserve the registered checkout. Check its
		// owner under the same lock as the intent and checkout switch.
		if err := s.checkRootAvailable(ctx, w.Context().TaskBranch); err != nil {
			return phaseexec.Prepared{}, err
		}
		p.Integration = &work.DirectIntegration{StartedAt: time.Now().UTC()}
		req := directIntegrationRequest(s.Source.Repository, w, p)
		return phaseexec.Prepared{Changed: true, Run: func(ctx context.Context) phaseexec.Result {
			result, err := PrepareDirectIntegration(ctx, s.DirectGit, req)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			if result.Commit != req.Source.Commit || result.Tree != req.Source.Tree {
				return phaseexec.Result{Err: errors.New("prepared destination differs from synchronized task commit or tree")}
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
				p.Integration.Result = &observed
				return true, nil
			})}
		}}, nil
	})
}

func (s *Service) pushIntegration(owner work.AttemptRef) phaseexec.Operation {
	return sharedOperation("push direct integration", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		dest := p.Destination
		req := directIntegrationRequest(s.Source.Repository, w, p)
		result := revisions.Record{Commit: p.Integration.Result.Commit, Tree: p.Integration.Result.Tree}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			delivered, err := PushDirectIntegration(ctx, s.DirectGit, req, result)
			if err != nil {
				s.reportDirectPushFailure(dest.Branch, result.Commit)
				return phaseexec.Result{Err: err}
			}
			if delivered.Revision.Commit != result.Commit || delivered.Revision.Tree != result.Tree {
				s.reportDirectPushFailure(dest.Branch, result.Commit)
				return phaseexec.Result{Err: errors.New("observed destination differs from recorded integration")}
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

func (s *Service) nextPublicPreparation(owner work.AttemptRef, p *work.PublicationPhase) (*phaseexec.Operation, error) {
	if p.Operation == nil {
		if s.preflight == nil || !s.preflight.owner.Equal(owner) {
			op := s.publicPreflight(owner, false)
			return &op, nil
		}
		op := s.packagePublic(owner)
		return &op, nil
	}
	if p.Operation.Public == nil {
		return nil, errors.New("publication packaging needs an interactive restore-or-manual-repair decision; continue task run")
	}
	if needsPackageComparison(p) {
		op := s.describePackageChanges(owner)
		return &op, nil
	}
	if needsRefRelease(p) {
		op := s.releaseHistory(owner)
		return &op, nil
	}
	return nil, nil
}
