package review

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// FreshReviewBlocker identifies an unresolved finding that a fresh Review would
// otherwise supersede.
type FreshReviewBlocker struct {
	Index   int
	Finding taskstate.ReviewFinding
}

type FreshReviewBlockerAction string

const (
	FreshReviewBlockerActionKeep              FreshReviewBlockerAction = "keep"
	FreshReviewBlockerActionAddressedManually FreshReviewBlockerAction = "addressed_manually"
	FreshReviewBlockerActionWaive             FreshReviewBlockerAction = "waive"
)

type FreshReviewBlockerDisposition struct {
	FindingIndex int
	Action       FreshReviewBlockerAction
	Reason       string
}

// ErrFreshReviewBlockerDispositionInterrupted preserves the attached frontend's
// unfinished-input boundary. No decisions have been accepted in that case.
var ErrFreshReviewBlockerDispositionInterrupted = errors.New("fresh review blocker disposition interrupted")

type priorFindingsRequest struct {
	ID       phaseexec.InputID
	Blockers []FreshReviewBlocker
}

type priorFindingsAnswer struct {
	Dispositions []FreshReviewBlockerDisposition
	Interrupted  bool
}

type priorFindingsOutcome struct {
	Blocked     bool
	Interrupted bool
}

// priorFindings preserves the existing per-finding persistence boundary for
// accepted fresh-review dispositions. The complete answer is validated first;
// each following operation records one decision, as before this extraction.
// Saved disposition counts, not an executable cursor, determine what remains.
type priorFindings struct {
	Reporter    progress.Reporter
	answered    bool
	interrupted bool
	choices     []priorFindingChoice
}

type priorFindingChoice struct {
	finding     work.FindingRef
	before      int
	number      int
	action      FreshReviewBlockerAction
	reason      string
	disposition work.FindingDisposition
}

const priorFindingsKind = "prior_review_findings"

func (s *priorFindings) Next(current work.State, owner work.AttemptRef) (phaseexec.Selection[priorFindingsRequest, priorFindingsOutcome], error) {
	latest, ok, err := latestPriorReview(current)
	if err != nil {
		return phaseexec.Selection[priorFindingsRequest, priorFindingsOutcome]{}, err
	}
	if s.interrupted {
		return phaseexec.Return[priorFindingsRequest](priorFindingsOutcome{Interrupted: true}), nil
	}
	if !ok {
		return phaseexec.Return[priorFindingsRequest](priorFindingsOutcome{}), nil
	}
	if !s.answered {
		blockers := priorReviewBlockers(latest)
		if len(blockers) == 0 {
			return phaseexec.Return[priorFindingsRequest](priorFindingsOutcome{}), nil
		}
		return phaseexec.Await[priorFindingsRequest, priorFindingsOutcome](priorFindingsRequest{ID: phaseexec.InputID{Owner: owner, Version: current.Version, Kind: priorFindingsKind}, Blockers: blockers}), nil
	}
	for _, choice := range s.choices {
		finding, err := current.ActiveWorkflow().Finding(choice.finding)
		if err != nil {
			return phaseexec.Selection[priorFindingsRequest, priorFindingsOutcome]{}, err
		}
		if len(finding.Dispositions) == choice.before {
			recorded := choice
			return phaseexec.Run[priorFindingsRequest, priorFindingsOutcome](phaseexec.Operation{Name: "record prior finding decision", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
				changed, err := FindingDecisionChange(owner, recorded.finding, recorded.disposition)(current)
				if err != nil {
					return phaseexec.Prepared{}, err
				}
				return phaseexec.Prepared{Changed: changed, Run: func(context.Context) phaseexec.Result {
					if changed && s.Reporter != nil {
						if outcome, ok := priorFindingDecisionOutcome(recorded); ok {
							s.Reporter.Outcome(outcome)
						}
					}
					return phaseexec.Result{}
				}}, nil
			}}), nil
		}
	}
	return phaseexec.Return[priorFindingsRequest](priorFindingsOutcome{Blocked: taskstate.ReviewHasOpenBlockers(latest)}), nil
}

func (s *priorFindings) Respond(current work.State, _ phaseexec.InputID, answer priorFindingsAnswer) (phaseexec.Operation, error) {
	latest, _, err := latestPriorReview(current)
	if err != nil {
		return phaseexec.Operation{}, err
	}
	var choices []priorFindingChoice
	if !answer.Interrupted {
		if err := validateFreshReviewBlockerDispositions(priorReviewBlockers(latest), answer.Dispositions); err != nil {
			return phaseexec.Operation{}, err
		}
		for _, disposition := range answer.Dispositions {
			finding := latest.Findings[disposition.FindingIndex]
			var decision work.FindingDisposition
			switch disposition.Action {
			case FreshReviewBlockerActionKeep:
				decision = &work.RepairRequired{}
			case FreshReviewBlockerActionAddressedManually:
				decision = &work.AddressedFinding{Waiver: work.Waiver{Reason: disposition.Reason}}
			case FreshReviewBlockerActionWaive:
				decision = &work.WaivedFinding{Waiver: work.Waiver{Reason: disposition.Reason}}
			}
			retained, err := current.ActiveWorkflow().Finding(*finding.Address)
			if err != nil {
				return phaseexec.Operation{}, err
			}
			choices = append(choices, priorFindingChoice{
				finding:     *finding.Address,
				before:      len(retained.Dispositions),
				number:      disposition.FindingIndex + 1,
				action:      disposition.Action,
				reason:      disposition.Reason,
				disposition: decision,
			})
		}
	}
	return phaseexec.Operation{Name: "accept prior finding dispositions", Prepare: func(*work.State) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
			s.answered, s.interrupted, s.choices = true, answer.Interrupted, choices
			return phaseexec.Result{}
		}}, nil
	}}, nil
}

func latestPriorReview(current work.State) (taskstate.ReviewAttempt, bool, error) {
	view, err := taskstate.Project(current)
	if err != nil {
		return taskstate.ReviewAttempt{}, false, err
	}
	latest, ok := taskstate.LatestReview(view)
	return latest, ok, nil
}

func priorReviewBlockers(latest taskstate.ReviewAttempt) []FreshReviewBlocker {
	var blockers []FreshReviewBlocker
	for _, index := range taskstate.UntargetedBlockingFindingIndexes(latest) {
		blockers = append(blockers, FreshReviewBlocker{Index: index, Finding: latest.Findings[index]})
	}
	return blockers
}

func validateFreshReviewBlockerDispositions(blockers []FreshReviewBlocker, dispositions []FreshReviewBlockerDisposition) error {
	if len(dispositions) != len(blockers) {
		return fmt.Errorf("expected dispositions for %d blockers, got %d", len(blockers), len(dispositions))
	}
	allowed := make(map[int]bool, len(blockers))
	for _, blocker := range blockers {
		allowed[blocker.Index] = true
	}
	seen := make(map[int]bool, len(dispositions))
	for _, disposition := range dispositions {
		if !allowed[disposition.FindingIndex] || seen[disposition.FindingIndex] {
			return fmt.Errorf("disposition for finding %d is invalid", disposition.FindingIndex+1)
		}
		seen[disposition.FindingIndex] = true
		switch disposition.Action {
		case FreshReviewBlockerActionKeep:
		case FreshReviewBlockerActionAddressedManually, FreshReviewBlockerActionWaive:
			if strings.TrimSpace(disposition.Reason) == "" {
				return fmt.Errorf("disposition for finding %d requires a reason", disposition.FindingIndex+1)
			}
		default:
			return fmt.Errorf("disposition for finding %d has unsupported action %q", disposition.FindingIndex+1, disposition.Action)
		}
	}
	return nil
}
