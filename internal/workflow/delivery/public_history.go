package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

type publicPreflight struct {
	owner   work.AttemptRef
	content PullRequestContent
	pushed  bool
}

type prObservation struct {
	url     string
	created bool
}

func (s *Service) nextPR(current work.State, selected committedPublication) (PhaseSelection, error) {
	owner, p := selected.owner(current), selected.publication
	if s.preflight == nil || !s.preflight.owner.Equal(owner) {
		return run(s.publicPreflight(owner, true)), nil
	}
	if p.Operation == nil {
		return run(s.packagePublic(owner)), nil
	}
	if p.Operation.Public == nil {
		return PhaseSelection{}, errors.New("publication packaging needs an interactive restore-or-manual-repair decision; continue task run")
	}
	if needsPackageComparison(p) {
		return run(s.describePackageChanges(owner)), nil
	}
	if !s.preflight.pushed {
		return run(s.pushPublicBranch(owner)), nil
	}
	if s.prObservation == nil {
		return run(s.findPR(owner)), nil
	}
	if s.prObservation.url == "" {
		return run(s.createPR(owner)), nil
	}
	return run(s.observePRDelivery(owner)), nil
}

func publicOperation(owner work.AttemptRef) *work.PublicationOperation {
	return &work.PublicationOperation{StartedAt: time.Now().UTC(), Ref: phaseexec.RevisionNamespace(owner) + "/public"}
}

func publicationRequest(w *work.Workflow, p *work.PublicationPhase) PublicCommitRequest {
	input := p.Input.Code
	return PublicCommitRequest{Directory: w.Context().Directory, Branch: w.Context().TaskBranch, Parent: w.Context().Baseline.Commit, Ref: p.Operation.Ref, Message: w.Publication.CommitMessage(), Input: revisions.Record{Commit: input.Commit, Tree: input.Tree, RetainedRef: input.RetainedRef}}
}

func (s *Service) publicPreflight(owner work.AttemptRef, pr bool) phaseexec.Operation {
	return operation("inspect public history context", owner, func(current *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		selected, err := selectCommittedPublication(current, s.Task)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		plan := *p
		if plan.Operation == nil {
			plan.Operation = publicOperation(owner)
		}
		req := publicationRequest(w, &plan)
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			var content PullRequestContent
			if pr {
				var err error
				content, err = s.publicationPRContent(s.Source.Repository, s.Task, current, p)
				if err != nil {
					return phaseexec.Result{Err: err}
				}
				if err := s.verifyPublicContext(ctx, s.Source.Repository, s.Task, selected, s.diagnostics(w)); err != nil {
					return phaseexec.Result{Err: err}
				}
			}
			if p.Operation == nil {
				if err := RetainPublicationInput(ctx, s.Git, req); err != nil {
					return phaseexec.Result{Err: err}
				}
			}
			s.preflight = &publicPreflight{owner: owner, content: content}
			return phaseexec.Result{}
		}}, nil
	})
}

func (s *Service) packagePublic(owner work.AttemptRef) phaseexec.Operation {
	return operation("package public history", owner, func(current *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		if p.Consent == nil {
			return phaseexec.Prepared{}, errors.New("publication input not yet authorized")
		}
		if p.Operation != nil {
			return phaseexec.Prepared{}, errors.New("publication packaging requires confirmed recovery")
		}
		p.Operation = publicOperation(owner)
		req := publicationRequest(w, p)
		return phaseexec.Prepared{Changed: true, Run: func(ctx context.Context) phaseexec.Result {
			public, err := PackagePublicCommit(ctx, s.Git, req)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			actual := work.CodeIdentity{Commit: public.Commit, Tree: public.Tree}
			s.afterExecute = func(err error) {
				if err == nil {
					s.reportPublicCommitSquashed(actual.Commit)
				}
			}
			return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
				p.Operation.Public = &actual
				return true, nil
			})}
		}}, nil
	})
}

func needsPackageComparison(p *work.PublicationPhase) bool {
	return p.Operation.Public.Tree != p.Input.Code.Tree && p.Operation.InputChanges == ""
}

// Capture hook changes before releasing the private input or pushing the
// actual packaged commit. A failed comparison can retry without repackaging.
func (s *Service) describePackageChanges(owner work.AttemptRef) phaseexec.Operation {
	return operation("describe changed public output", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			diff, err := s.Git.PublicationDiff(ctx, w.Context().Directory, p.Input.Code.Commit, p.Operation.Public.Commit)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			if diff == "" {
				diff = "Packaging changed the committed tree."
			}
			return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
				p.Operation.InputChanges = diff
				return true, nil
			})}
		}}, nil
	})
}

func (s *Service) pushPublicBranch(owner work.AttemptRef) phaseexec.Operation {
	return sharedOperation("push and track public branch", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		req := publicationRequest(w, p)
		public := revisions.Record{Commit: p.Operation.Public.Commit, Tree: p.Operation.Public.Tree}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			result, err := PushPublicCommit(ctx, s.Git, req, public)
			s.reportPublicBranchPush(req.Branch, result)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			s.preflight.pushed = true
			return phaseexec.Result{}
		}}, nil
	})
}

func (s *Service) findPR(owner work.AttemptRef) phaseexec.Operation {
	return operation("reconcile public PR", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		req := publicationRequest(w, p)
		public := revisions.Record{Commit: p.Operation.Public.Commit, Tree: p.Operation.Public.Tree}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			if err := verifyPublishedOutput(ctx, s.Git, req.Directory, req.Branch, public); err != nil {
				return phaseexec.Result{Err: err}
			}
			found, exists, err := s.PRProvider.FindByBranch(ctx, pullrequest.FindByBranchRequest{RepositoryPath: s.Source.Repository.Path, HeadBranch: req.Branch, BaseBranch: p.Destination.Branch, Diagnostics: s.diagnostics(w)})
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			observed := &prObservation{}
			if exists {
				if p.Operation.PRCreationStartedAt == nil {
					return phaseexec.Result{Err: errors.New("PR exists without this operation's creation intent; reconcile instead of importing")}
				}
				if err := s.verifyPublicationPR(ctx, found.URL, req.Branch, p.Destination.Branch, public.Commit, s.diagnostics(w)); err != nil {
					return phaseexec.Result{Err: err}
				}
				observed.url = found.URL
			}
			s.prObservation = observed
			return phaseexec.Result{}
		}}, nil
	})
}

func (s *Service) prContent(p *work.PublicationPhase) PullRequestContent {
	content := s.preflight.content
	public := p.Operation.Public
	if public.Tree != p.Input.Code.Tree {
		content.Body += fmt.Sprintf("\n\n## Packaging changes\n\nPackaging changed input tree %s to %s (commit %s). These changes were not reviewed.", p.Input.Code.Tree, public.Tree, public.Commit)
	}
	return content
}

func (s *Service) createPR(owner work.AttemptRef) phaseexec.Operation {
	return operation("create publication PR", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		changed := p.Operation.PRCreationStartedAt == nil
		if changed {
			at := time.Now().UTC()
			p.Operation.PRCreationStartedAt = &at
		}
		target := p.Target.(*work.PullRequestTarget)
		content := s.prContent(p)
		return phaseexec.Prepared{Changed: changed, Run: func(ctx context.Context) phaseexec.Result {
			created, err := s.PRProvider.Create(ctx, pullrequest.CreateRequest{Draft: target.Draft, RepositoryPath: s.Source.Repository.Path, HeadBranch: w.Context().TaskBranch, BaseBranch: p.Destination.Branch, Title: content.Title, Body: content.Body, Diagnostics: s.diagnostics(w)})
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			if strings.TrimSpace(created.URL) == "" {
				return phaseexec.Result{Err: errors.New("PR creation returned no native identity; retry find/import")}
			}
			if err := s.verifyPublicationPR(ctx, created.URL, w.Context().TaskBranch, p.Destination.Branch, p.Operation.Public.Commit, s.diagnostics(w)); err != nil {
				return phaseexec.Result{Err: err}
			}
			s.prObservation = &prObservation{url: created.URL, created: true}
			return s.prDeliveryResult(ctx, owner, w, p)
		}}, nil
	})
}

func (s *Service) observePRDelivery(owner work.AttemptRef) phaseexec.Operation {
	return operation("observe publication PR delivery", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result { return s.prDeliveryResult(ctx, owner, w, p) }}, nil
	})
}

func (s *Service) prDeliveryResult(ctx context.Context, owner work.AttemptRef, w *work.Workflow, p *work.PublicationPhase) phaseexec.Result {
	obs := *s.prObservation
	public := revisions.Record{Commit: p.Operation.Public.Commit, Tree: p.Operation.Public.Tree}
	expected := pullrequest.PullRequestStatus{URL: obs.url, State: pullrequest.StateOpen, HeadBranch: w.Context().TaskBranch, BaseBranch: p.Destination.Branch, HeadCommit: public.Commit}
	if err := s.ensurePublicationContent(ctx, s.Source.Repository.Path, s.prContent(p), expected, s.diagnostics(w)); err != nil {
		s.reportIncompletePRDelivery(obs, prDeliveryStageContent)
		return phaseexec.Result{Err: err}
	}
	if err := s.verifyPublicationPR(ctx, expected.URL, expected.HeadBranch, expected.BaseBranch, public.Commit, s.diagnostics(w)); err != nil {
		s.reportIncompletePRDelivery(obs, prDeliveryStagePRVerification)
		return phaseexec.Result{Err: err}
	}
	if err := verifyPublishedOutput(ctx, s.Git, w.Context().Directory, w.Context().TaskBranch, public); err != nil {
		s.reportIncompletePRDelivery(obs, prDeliveryStageBranchVerification)
		return phaseexec.Result{Err: err}
	}
	delivered := &work.PullRequestDelivery{PullRequest: work.PullRequestRef{URL: expected.URL}, ObservedAt: time.Now().UTC()}
	s.afterExecute = func(err error) {
		if err != nil {
			s.reportIncompletePRDelivery(obs, prDeliveryStageSave)
			return
		}
		s.reportPRDelivery(expected.URL, obs.created)
	}
	return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
		p.Delivery = delivered
		return true, nil
	})}
}

func (s *Service) diagnostics(w *work.Workflow) pullrequest.DiagnosticContext {
	return pullrequest.DiagnosticContext{RepoID: s.Source.Repository.ID, TaskID: s.Task.ID, Branch: w.Context().TaskBranch}
}

func verifyPublishedOutput(ctx context.Context, boundary Git, dir, branch string, output revisions.Record) error {
	actual, err := PublishedRevision(ctx, boundary, dir, branch)
	if err != nil {
		return err
	}
	if actual.Commit != output.Commit || actual.Tree != output.Tree {
		return errors.New("origin branch changed while observing the authorized input")
	}
	return nil
}
