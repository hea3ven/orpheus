package workflow

import (
	"context"
	"errors"
	"slices"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
	"github.com/hea3ven/orpheus/internal/workflow/review"
)

type publicationReady struct{ review work.AttemptRef }
type repairRequested struct{ review.RepairNeeded }

func (publicationReady) phaseOutcome() {}
func (repairRequested) phaseOutcome()  {}

func (s Controller) reviewPhase(inv *advanceInvocation, entry *work.AttemptRef) *review.Phase {
	base := inv.base
	return review.NewPhase(review.PhaseOptions{
		Paths:           s.Paths,
		Source:          base.Source,
		Task:            base.Task,
		CandidateGit:    s.CandidateGit,
		Effects:         s.ReviewEffects,
		Runner:          s.runner(base.RepoID(), base.TaskID()),
		Probe:           s.ProcessProbe,
		Reporter:        s.Reporter,
		Logger:          s.Logger,
		AgentLauncher:   s.AgentLauncher,
		Environment:     environmentEntries(s.Environment),
		UsageCaptureEnv: s.UsageCaptureEnv,
		RecordChildPID:  s.RecordReviewChildPID,
		ValidateAnswer: func(responseCtx context.Context, id phaseexec.InputID) error {
			return s.inspectReviewResponse(responseCtx, InteractionID{Owner: id.Owner, Version: id.Version, Kind: InteractionKind(id.Kind)})
		},
		Presentation: s.ReviewPresentation,
	}, entry)
}

func reviewDriver(phase *review.Phase, resumed bool) phaseDriver {
	return phaseDriver{
		phase:   progress.Phase{Kind: progress.PhaseReview, Resumed: resumed},
		execute: phase.Execute,
		next: func(ctx context.Context, current work.State) (phaseSelection, error) {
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
				return endPhase(publicationReady{review: outcome.Review}), nil
			default:
				return phaseSelection{}, errors.New("review returned no operation or outcome")
			}
		}}
}

func environmentEntries(values map[string]string) []string {
	entries := make([]string, 0, len(values))
	for key, value := range values {
		entries = append(entries, key+"="+value)
	}
	slices.Sort(entries)
	return entries
}
