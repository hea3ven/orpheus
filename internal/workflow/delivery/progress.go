package delivery

import (
	"strings"

	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

type reportedPublicationContext struct {
	owner       work.AttemptRef
	input       work.PublicationInput
	destination work.Destination
}

func (s *Service) reporter() progress.Reporter {
	return progress.OrNop(s.Reporter)
}

func (s *Service) reportContext(selected committedPublication, owner work.AttemptRef) error {
	if s.reportedContext != nil && s.reportedContext.owner.Equal(owner) {
		return nil
	}
	w, p := selected.workflow, selected.publication
	reviewPhase := w.Phases[p.Review.Phase].(*work.ReviewPhase)
	reviewedRef := reviewPhase.Scope.RevisionRef(p.Review.Phase)
	reviewed, err := w.Output(reviewedRef)
	if err != nil {
		return err
	}
	revNum, hasRevNum := w.RevisionNumber(reviewedRef)

	var fields []progress.Field
	disclosedPackaging := ""
	if s.reportedContext == nil {
		fields, disclosedPackaging = initialPublicationContextFields(w, p, reviewPhase, reviewed, revNum, hasRevNum)
	} else {
		fields, disclosedPackaging = updatedPublicationContextFields(
			s.reportedContext, p, reviewPhase, reviewed, revNum, hasRevNum, s.disclosedPackagingCommit,
		)
	}
	if len(fields) > 0 {
		if err := s.reporter().Context(fields...); err != nil {
			return err
		}
	}
	s.reportedContext = &reportedPublicationContext{
		owner:       owner,
		input:       p.Input,
		destination: p.Destination,
	}
	if disclosedPackaging != "" {
		s.disclosedPackagingCommit = disclosedPackaging
	}
	return nil
}

func (s *Service) disclosePackagingChanges(p *work.PublicationPhase) error {
	if p.Operation == nil || p.Operation.Public == nil {
		return nil
	}
	if p.Operation.Public.Tree == p.Input.Code.Tree {
		return nil
	}
	if s.disclosedPackagingCommit == p.Operation.Public.Commit {
		return nil
	}
	if err := s.reporter().Context(packagingTreeDisclosure(p)); err != nil {
		return err
	}
	s.disclosedPackagingCommit = p.Operation.Public.Commit
	return nil
}

func initialPublicationContextFields(
	w *work.Workflow,
	p *work.PublicationPhase,
	reviewPhase *work.ReviewPhase,
	reviewed *work.CodeOutput,
	revNum int,
	hasRevNum bool,
) ([]progress.Field, string) {
	var fields []progress.Field
	if flow := publicationFlowLabel(p.Target); flow != "" {
		fields = append(fields, progress.Fieldf("Flow", "%s", flow))
	}
	if dest := destinationLabel(p.Destination); dest != "" {
		fields = append(fields, progress.Fieldf("Destination", "%s", dest))
	}
	fields = append(fields, publicationInputFields(p, reviewed, revNum, hasRevNum)...)
	if p.Operation != nil && p.Operation.Public != nil {
		fields = append(fields, progress.Fieldf("Public commit", "%.7s", p.Operation.Public.Commit))
	}
	if outcome, err := w.ReviewOutcome(p.Review); err == nil && outcome == work.ReviewPassedWithWaivers {
		fields = append(fields, progress.Disclosure("Review passed with waivers"))
	}
	if p.Input.Provenance != work.InputReviewed {
		fields = append(fields, changedInputDisclosure(p, reviewed))
	}
	if reviewPhase.Scope.Destination != nil && *reviewPhase.Scope.Destination != p.Destination {
		fields = append(fields, destinationChangedDisclosure(*reviewPhase.Scope.Destination, p.Destination))
	}
	disclosedPackaging := ""
	if p.Operation != nil && p.Operation.Public != nil && p.Operation.Public.Tree != p.Input.Code.Tree {
		fields = append(fields, packagingTreeDisclosure(p))
		disclosedPackaging = p.Operation.Public.Commit
	}
	return fields, disclosedPackaging
}

func updatedPublicationContextFields(
	prev *reportedPublicationContext,
	p *work.PublicationPhase,
	reviewPhase *work.ReviewPhase,
	reviewed *work.CodeOutput,
	revNum int,
	hasRevNum bool,
	alreadyDisclosedPackaging string,
) ([]progress.Field, string) {
	var fields []progress.Field
	if p.Input.Code.CodeIdentity != prev.input.Code.CodeIdentity || p.Input.Provenance != prev.input.Provenance {
		fields = append(fields, publicationInputFields(p, reviewed, revNum, hasRevNum)...)
		if p.Input.Provenance != work.InputReviewed {
			fields = append(fields, changedInputDisclosure(p, reviewed))
		}
	}
	if p.Destination != prev.destination && reviewPhase.Scope.Destination != nil && *reviewPhase.Scope.Destination != p.Destination {
		fields = append(fields, destinationChangedDisclosure(*reviewPhase.Scope.Destination, p.Destination))
	}
	disclosedPackaging := ""
	if p.Operation != nil && p.Operation.Public != nil && p.Operation.Public.Tree != p.Input.Code.Tree && alreadyDisclosedPackaging != p.Operation.Public.Commit {
		fields = append(fields, packagingTreeDisclosure(p))
		disclosedPackaging = p.Operation.Public.Commit
	}
	return fields, disclosedPackaging
}

func publicationInputFields(p *work.PublicationPhase, reviewed *work.CodeOutput, revNum int, hasRevNum bool) []progress.Field {
	if p.Input.Provenance == work.InputReviewed {
		if hasRevNum {
			return []progress.Field{progress.Fieldf("Input", "R%d (%.7s)", revNum, p.Input.Code.Commit)}
		}
		return []progress.Field{progress.Fieldf("Input", "%.7s", p.Input.Code.Commit)}
	}
	var fields []progress.Field
	if hasRevNum {
		fields = append(fields, progress.Fieldf("Reviewed", "R%d (%.7s)", revNum, reviewed.Commit))
	} else {
		fields = append(fields, progress.Fieldf("Reviewed", "%.7s", reviewed.Commit))
	}
	fields = append(fields, progress.Fieldf("Input", "%.7s", p.Input.Code.Commit))
	return fields
}

func publicationFlowLabel(target work.PublicationTarget) string {
	switch t := target.(type) {
	case *work.PullRequestTarget:
		if t.Draft {
			return "Pull request (draft)"
		}
		return "Pull request (ready for review)"
	case *work.DirectMergeTarget:
		return "Direct merge"
	default:
		return ""
	}
}

func destinationLabel(dest work.Destination) string {
	if dest.Remote != "" {
		return dest.Remote + "/" + dest.Branch
	}
	return dest.Branch
}

func changedInputDisclosure(p *work.PublicationPhase, reviewed *work.CodeOutput) progress.Field {
	sameTree := p.Input.Code.Tree == reviewed.Tree
	switch p.Input.Provenance {
	case work.InputSynchronized:
		if sameTree {
			return progress.Disclosure("Synchronized input %.7s differs from reviewed %.7s (tree unchanged, not separately reviewed)", p.Input.Code.Commit, reviewed.Commit)
		}
		return progress.Disclosure("Synchronized input %.7s differs from reviewed %.7s (changes not reviewed)", p.Input.Code.Commit, reviewed.Commit)
	default:
		rel := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(p.Comparison.Relationship), "(not separately reviewed)"))
		if sameTree {
			if rel != "" {
				return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (%s; tree unchanged, not separately reviewed)", p.Input.Code.Commit, reviewed.Commit, rel)
			}
			return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (tree unchanged, not separately reviewed)", p.Input.Code.Commit, reviewed.Commit)
		}
		if rel != "" {
			return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (%s; changes not reviewed)", p.Input.Code.Commit, reviewed.Commit, rel)
		}
		return progress.Disclosure("Operator input %.7s differs from reviewed %.7s (changes not reviewed)", p.Input.Code.Commit, reviewed.Commit)
	}
}

func destinationChangedDisclosure(reviewed, current work.Destination) progress.Field {
	if reviewed.Remote == current.Remote && reviewed.Branch == current.Branch {
		return progress.Disclosure("Destination changed since review: %.7s → %.7s", reviewed.Commit, current.Commit)
	}
	return progress.Disclosure(
		"Destination changed since review: %s (%.7s) → %s (%.7s)",
		destinationLabel(reviewed), reviewed.Commit,
		destinationLabel(current), current.Commit,
	)
}

func packagingTreeDisclosure(p *work.PublicationPhase) progress.Field {
	return progress.Disclosure(
		"Packaging changed tree %.7s → %.7s (commit %.7s); changes not reviewed",
		p.Input.Code.Tree, p.Operation.Public.Tree, p.Operation.Public.Commit,
	)
}
