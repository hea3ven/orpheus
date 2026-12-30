package delivery

import (
	"context"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

func (s *Service) reserve(review work.AttemptRef) phaseexec.Operation {
	wi, pi := review.Workflow, review.Phase
	return phaseexec.Operation{Name: "reserve publication", Prepare: func(snapshot *work.State) (phaseexec.Prepared, error) {
		view, err := taskstate.Project(*snapshot)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		if _, err := taskstate.CompletionRunsForReview(view); err != nil {
			return phaseexec.Prepared{}, err
		}
		w := snapshot.ActiveWorkflow()
		owner := work.AttemptRef{RepositoryID: snapshot.RepositoryID, TaskID: snapshot.TaskID, Workflow: wi, Phase: pi + 1}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			plan, err := s.initialPublication(ctx, w, owner, work.ReviewRef{Phase: pi}, view)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			return phaseexec.Result{Update: func(next *work.State) (bool, error) {
				active := next.ActiveWorkflow()
				active.Phases = append(active.Phases, plan)
				return true, nil
			}}
		}}, nil
	}}
}

func (s *Service) initialPublication(ctx context.Context, w *work.Workflow, owner work.AttemptRef, reviewRef work.ReviewRef, view taskstate.TaskState) (*work.PublicationPhase, error) {
	config, err := publication.LoadConfig(s.Paths)
	if err != nil {
		return nil, err
	}
	flow := taskstate.FinalizationFacts(view).IntegrationFlow
	if flow == "" {
		flow = publication.ResolveIntegrationFlow(publication.IntegrationFlow(w.Config.IntegrationFlow), publication.IntegrationFlow(s.Source.Repository.IntegrationFlow), config.IntegrationFlow)
	}
	var target work.PublicationTarget = &work.DirectMergeTarget{}
	if flow == publication.IntegrationFlowPullRequest {
		target = &work.PullRequestTarget{Draft: publication.ResolvePRDraft(w.Config.PRDraft, s.Source.Repository.PRDraft, config.PRDraft)}
	}
	input, err := s.observePublicationInput(ctx, w, owner, reviewRef, work.CodeOutput{})
	if err != nil {
		return nil, err
	}
	return &work.PublicationPhase{Target: target, Input: input}, nil
}

func (s *Service) refresh(owner work.AttemptRef) phaseexec.Operation {
	return operation("refresh publication input", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			update, err := s.refreshPublicationChange(ctx, owner, w, p)
			if err == nil {
				s.refreshed = true
			}
			return phaseexec.Result{Update: update, Err: err}
		}}, nil
	})
}
