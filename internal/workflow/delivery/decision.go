package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

func (s *Service) observePublicationInput(ctx context.Context, w *work.Workflow, owner work.AttemptRef, reviewRef work.ReviewRef, existing work.CodeOutput) (work.CodeOutput, error) {
	r := w.Phases[reviewRef.Phase].(*work.ReviewPhase)
	reviewedRef := r.Scope.RevisionRef(reviewRef.Phase)
	latest, ok := w.LatestOutput()
	if !ok || latest != reviewedRef {
		return work.CodeOutput{}, errors.New("controller-produced output requires its own review before publication")
	}
	reviewed, err := w.Output(reviewedRef)
	if err != nil {
		return work.CodeOutput{}, err
	}
	prepared := w.Context()
	req := PublicationInputRequest{
		Directory: prepared.Directory,
		Branch:    prepared.TaskBranch,
		Ref:       phaseexec.PublicationInputNamespace(owner),
		Reviewed:  revisions.Record{Commit: reviewed.Commit, Tree: reviewed.Tree, RetainedRef: reviewed.RetainedRef},
	}
	observed, err := ObservePublicationInput(ctx, s.Git, req)
	if err != nil {
		return work.CodeOutput{}, err
	}
	code := work.CodeOutput{
		CodeIdentity: work.CodeIdentity{Commit: observed.Commit, Tree: observed.Tree},
		RetainedRef:  observed.RetainedRef,
	}
	if code.CodeIdentity == existing.CodeIdentity && existing.RetainedRef != "" {
		code.RetainedRef = existing.RetainedRef
	}
	return code, nil
}

// refreshPublicationChange updates pre-packaging input in place on retry, or
// verifies recorded public history once Packaging.Public has been established.
func (s *Service) refreshPublicationChange(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Change, error) {
	if p.Delivery != nil {
		return nil, nil
	}
	_, direct := p.Target.(*work.DirectMergeTarget)
	if err := s.verifyPublicationOwnership(ctx, w, direct); err != nil {
		return nil, err
	}
	if p.NeedsPublicationRecovery() {
		return nil, nil
	}
	if p.Packaging == nil {
		reviewRef, _, err := w.PublicationReview(owner.Phase)
		if err != nil {
			return nil, err
		}
		code, err := s.observePublicationInput(ctx, w, owner, reviewRef, p.Input)
		if err != nil {
			return nil, err
		}
		if code == p.Input {
			return nil, nil
		}
		return change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
			p.Input = code
			return true, nil
		}), nil
	}
	if direct {
		return s.refreshDirectPublication(ctx, owner, w, p)
	}
	return nil, s.verifyPackagedCheckout(ctx, w, *p.Packaging.Public)
}

func (s *Service) verifyPackagedCheckout(ctx context.Context, w *work.Workflow, expected work.CodeIdentity) error {
	current, err := InspectPublicationCheckout(ctx, s.Git, w.Context().Directory, w.Context().TaskBranch)
	if err != nil {
		return err
	}
	if current.Commit != expected.Commit || current.Tree != expected.Tree {
		return fmt.Errorf(
			"task branch changed after public commit %.7s was packaged; restore checkout to %s or reset the workflow with `orpheus task reset %s`",
			expected.Commit, expected.Commit, s.Task.ID,
		)
	}
	return nil
}

func (s *Service) verifyPublicationOwnership(ctx context.Context, w *work.Workflow, direct bool) error {
	prepared := w.Context()
	metadata := s.Task.OrpheusMetadata()
	if !metadata.HasBranch || !metadata.HasWorktree || metadata.Branch != prepared.TaskBranch || metadata.Worktree != prepared.Directory {
		return errors.New("task-source execution target differs from publication ownership")
	}
	if err := tasktarget.CheckBranchOwnership(ctx, s.Backend, s.Task.ID, prepared.TaskBranch); err != nil {
		return err
	}
	if direct || prepared.Directory == s.Source.Repository.Path {
		return s.checkRootAvailable(ctx, prepared.TaskBranch)
	}
	return nil
}

func (s *Service) checkRootAvailable(ctx context.Context, branch string) error {
	repo := s.Source.Repository
	return tasktarget.CheckRepoRootAvailable(ctx, s.Paths, s.Backend, repo, s.Task.ID, tasktarget.Target{Branch: branch, Worktree: repo.Path})
}

func publicationReviewGap(input work.CodeOutput, reviewed work.CodeIdentity) string {
	if input.CodeIdentity == reviewed {
		return ""
	}
	return fmt.Sprintf("\n\n## Publication review gap\n\nPublication input %s (tree %s) differs from reviewed commit %s. These differences were not reviewed.", input.Commit, input.Tree, reviewed.Commit)
}
