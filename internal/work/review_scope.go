package work

import "fmt"

// ResolvedReviewScope is the retained comparison context for one review phase.
// These identities describe what was reviewed, not what is reachable in Git now.
type ResolvedReviewScope struct {
	Requirements string
	TaskBranch   string
	Baseline     CodeIdentity
	Revision     CodeOutput
	DeltaFrom    *CodeOutput
	Destination  Destination
}

// ResolveReviewScope reads the scope at the given review phase address, even
// after that phase or workflow ends. All steps of a review share its scope.
func (s *State) ResolveReviewScope(ref AttemptRef) (ResolvedReviewScope, error) {
	var scope ResolvedReviewScope
	if s == nil || ref.RepositoryID != s.RepositoryID || ref.TaskID != s.TaskID || ref.BranchSync != nil {
		return scope, fmt.Errorf("review address does not identify this task's review scope")
	}
	w, err := element(s.Workflows, ref.Workflow)
	if err != nil {
		return scope, fmt.Errorf("review has no owning workflow: %w", err)
	}
	phase, err := phaseAs[*ReviewPhase](w, ref.Phase)
	if err != nil || phase == nil {
		return scope, fmt.Errorf("review scope requires a review phase")
	}
	prepared := w.Context()
	if prepared == nil || phase.Scope.Destination == nil {
		return scope, fmt.Errorf("review scope requires a prepared baseline and recorded destination")
	}
	revision, err := w.Output(phase.Scope.RevisionRef(ref.Phase))
	if err != nil {
		return scope, fmt.Errorf("resolve reviewed revision: %w", err)
	}
	var deltaFrom *CodeOutput
	if phase.Scope.DeltaFrom != nil {
		start, err := w.Output(*phase.Scope.DeltaFrom)
		if err != nil {
			return scope, fmt.Errorf("resolve review delta: %w", err)
		}
		delta := *start
		deltaFrom = &delta
	}
	return ResolvedReviewScope{
		Requirements: phase.Scope.Requirements, TaskBranch: prepared.TaskBranch, Baseline: prepared.Baseline,
		Revision: *revision, DeltaFrom: deltaFrom, Destination: *phase.Scope.Destination,
	}, nil
}
