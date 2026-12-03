package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

type publicationReady struct{ review ReviewAttemptContext }
type repairRequested struct{ review.RepairNeeded }

func (publicationReady) phaseOutcome() {}
func (repairRequested) phaseOutcome()  {}

func reviewAttemptContext(base ReviewContext, attempt review.AdmittedReview) ReviewAttemptContext {
	base.Target, base.Workdir = attempt.Target, attempt.Target.Worktree
	return ReviewAttemptContext{ReviewContext: base, Review: attempt.Review, Pipeline: attempt.Pipeline,
		AgentConfig: attempt.AgentConfig, execution: attempt.Execution}
}

func (s Controller) reviewPhase(inv *advanceInvocation, entry *work.AttemptRef) *review.Phase {
	base := inv.base
	return review.NewPhase(review.PhaseOptions{
		Admission: review.Admission{Paths: s.Paths, Repository: base.Source.Repository, Task: base.Task, Git: s.CandidateGit,
			HasAgentLauncher: s.AgentLauncher != nil, ReportSelection: s.Frontend.ReportReviewSelection},
		CandidateGit: s.CandidateGit,
		Runner:       s.reviewRunner(base.RepoID(), base.TaskID()), Probe: s.ProcessProbe, PipelineName: inv.pipelineName,
		ValidateOptions: func(controls bool) error { return validateFixedWorkOptions(base.TaskID(), inv.options, controls) },
		PipelineOptions: func(ctx context.Context, admitted review.AdmittedReview) (review.PipelineRunOptions, error) {
			attempt := reviewAttemptContext(base, admitted)
			if attempt.Resumed() {
				if err := s.Frontend.ReviewResumed(attempt); err != nil {
					return review.PipelineRunOptions{}, fmt.Errorf("%w: %w", review.ErrPresentationUnavailable, err)
				}
				if inv.agentName == "" {
					name, err := resumedReviewImplementerName(attempt)
					if err != nil {
						return review.PipelineRunOptions{}, fmt.Errorf("%w: %w", review.ErrInvalidExecution, err)
					}
					inv.agentName = name
				}
			}
			inv.pipelineName = ""
			return s.pipelineRunOptions(ctx, attempt)
		},
		PriorFindings: func(blockers []review.FreshReviewBlocker) ([]review.FreshReviewBlockerDisposition, error) {
			return s.Frontend.PromptFreshReviewBlockerDispositions(base, blockers)
		},
		CreateBackend: func() (task.CreateMutator, error) { return s.BackendFactory(base.Source) },
		SelectFollowUps: func(r review.AdmittedReview, candidates []review.SeparateTaskCandidate) ([]review.SeparateTaskCandidate, error) {
			return s.Frontend.SelectSeparateTaskCandidates(reviewAttemptContext(base, r), candidates)
		},
		FollowUpFailure: func(r review.AdmittedReview, candidate review.SeparateTaskCandidate, err error) (bool, error) {
			return s.Frontend.ContinueAfterFollowUpCreationFailure(reviewAttemptContext(base, r), candidate, err)
		},
		FollowUpCreated: func(r review.AdmittedReview, candidate review.SeparateTaskCandidate, item task.Task) error {
			return s.Frontend.SeparateTaskCreated(reviewAttemptContext(base, r), candidate, item)
		},
		CheckoutOptions: func(current work.State, latest taskstate.ReviewAttempt) (review.CheckoutRecoveryOptions, error) {
			checkout := base
			checkout.Workdir = current.ActiveWorkflow().Context().Directory
			presentation, err := s.Frontend.PipelinePresentation(ReviewAttemptContext{ReviewContext: checkout, Review: latest})
			return review.CheckoutRecoveryOptions{Owner: latest.Address, Restore: s.ReviewEffects.RestoreCandidate,
				Prompt: presentation.PromptCheckoutRecovery, Output: presentation.Stderr}, err
		},
		Progress: func() error { return s.notify(base.RepoID(), base.Task, true, nil) },
		Finished: func(r review.AdmittedReview, status taskstate.ReviewStatus) {
			inv.result.Review = &ReviewLifecycleOutcome{Kind: lifecycleKind(status), Context: reviewAttemptContext(base, r)}
		},
		Recovered: func(r taskstate.ReviewAttempt, inspection phaseexec.AttachedExecutionInspection) {
			outcome := reviewLifecycleOutcome(ReviewAttemptContext{ReviewContext: base, Review: r}, inspection)
			inv.result.Review = &outcome
		},
		PreserveFailure: func(err error) bool { return errors.Is(err, ErrProgressUnavailable) },
	}, entry)
}

func reviewDriver(base ReviewContext, phase *review.Phase) phaseDriver {
	return phaseDriver{execute: phase.Execute, next: func(ctx context.Context, current work.State) (phaseSelection, error) {
		selected, err := phase.Next(ctx, current)
		if err != nil {
			return phaseSelection{}, err
		}
		if op, ok := selected.Operation(); ok {
			return runPhase(op), nil
		}
		outcome, _ := selected.Outcome()
		switch outcome := outcome.(type) {
		case review.Stopped:
			return endPhase(phaseStopped{}), nil
		case review.RepairNeeded:
			return endPhase(repairRequested{outcome}), nil
		case review.PublicationReady:
			return endPhase(publicationReady{review: reviewAttemptContext(base, outcome.Review)}), nil
		default:
			return phaseSelection{}, errors.New("review returned no operation or outcome")
		}
	}}
}

func lifecycleKind(status taskstate.ReviewStatus) ReviewLifecycleOutcomeKind {
	switch status {
	case taskstate.ReviewStatusPassed:
		return ReviewLifecycleOutcomePassed
	case taskstate.ReviewStatusBlocked:
		return ReviewLifecycleOutcomeBlocked
	case taskstate.ReviewStatusWaitingForManual:
		return ReviewLifecycleOutcomeWaitingForManual
	case taskstate.ReviewStatusWaitingForAutomatedDecision:
		return ReviewLifecycleOutcomeWaitingForAutomatedDecision
	case taskstate.ReviewStatusAborted:
		return ReviewLifecycleOutcomeAborted
	default:
		return ReviewLifecycleOutcomeOperationalFail
	}
}
