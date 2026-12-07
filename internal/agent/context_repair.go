package agent

import (
	"fmt"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

// Resolve the effort's stored addresses, not current dispositions or the
// latest review. An assigned report can be audit-only in the public read.
func resolveFollowUpContext(snapshot taskstate.TaskState, owner *work.Workflow, ref work.AttemptRef) (*ContextFollowUp, error) {
	effort := owner.Phases[ref.Phase].(*work.ImplementationPhase)
	if len(effort.TargetFindings)+len(effort.AdvisoryFindings) == 0 {
		return nil, nil
	}

	assigned := make(map[work.FindingRef]ContextReviewFinding)
	phases := make(map[int]bool)
	for _, target := range effort.TargetFindings {
		phases[target.Phase] = true
	}
	for _, target := range effort.AdvisoryFindings {
		phases[target.Phase] = true
	}
	for _, review := range snapshot.Reviews {
		if review.Address.Workflow != ref.Workflow || !phases[review.Address.Phase] {
			continue
		}
		identities := taskstate.ReviewFindingIdentities(review)
		auditTitles := auditTitleCounts(review, identities)
		for i, identity := range identities {
			f := review.Findings[i]
			if f.Address == nil {
				continue
			}
			entry := ContextReviewFinding{
				ReviewAttempt: review.Attempt, Number: identity.Number, Step: f.Address.Step + 1, Title: f.Title,
			}
			if entry.Number == 0 && auditTitles[auditTitle{step: f.Address.Step, title: compactContextText(f.Title)}] != 1 {
				entry.Description, entry.SuggestedAction = f.Description, f.SuggestedAction
			}
			assigned[*f.Address] = entry
		}
	}
	required, err := contextAssignedFindings(assigned, effort.TargetFindings)
	if err != nil {
		return nil, err
	}
	advisory, err := contextAssignedFindings(assigned, effort.AdvisoryFindings)
	if err != nil {
		return nil, err
	}
	return &ContextFollowUp{RequiredFindings: required, AdvisoryFindings: advisory}, nil
}

type auditTitle struct {
	step  int
	title string
}

func auditTitleCounts(review taskstate.ReviewAttempt, identities []taskstate.ReviewFindingIdentity) map[auditTitle]int {
	counts := make(map[auditTitle]int)
	for i, f := range review.Findings {
		if identities[i].Number != 0 || f.Address == nil {
			continue
		}
		counts[auditTitle{step: f.Address.Step, title: compactContextText(f.Title)}]++
	}
	return counts
}

func contextAssignedFindings(assigned map[work.FindingRef]ContextReviewFinding, targets []work.FindingRef) ([]ContextReviewFinding, error) {
	findings := make([]ContextReviewFinding, 0, len(targets))
	for _, target := range targets {
		entry, ok := assigned[target]
		if !ok {
			return nil, fmt.Errorf("cannot resolve assigned repair finding from phase %d, step %d, report %d", target.Phase+1, target.Step+1, target.Finding+1)
		}
		findings = append(findings, entry)
	}
	return findings, nil
}
