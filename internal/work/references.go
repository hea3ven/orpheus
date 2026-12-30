package work

import (
	"fmt"
	"time"
)

// Required positions are zero-based integers; zero addresses the first element.
// Optional positions and references use pointers, with nil meaning absent.
// Decoders must reject omitted required fields before constructing these values.

// OutputRef addresses captured implementation output or a review-owned selection.
type OutputRef struct{ Phase int }

// ReviewRef addresses one review occurrence in the owning workflow.
type ReviewRef struct{ Phase int }

// PublicationRef addresses one publication occurrence in the owning workflow.
type PublicationRef struct{ Phase int }

// ExecutionRef selects one implementation, review step, or branch-sync resolver.
// Step and BranchSync are mutually exclusive; nil for both means implementation.
type ExecutionRef struct {
	Phase      int
	Step       *int
	BranchSync *int
}

// FindingRef addresses a finding owned by a task-review step.
type FindingRef struct {
	Phase   int
	Step    int
	Finding int
}

// AttemptRef crosses a callback boundary. Workflow prevents old children from
// attaching after reset; repository/task identity prevents cross-task attachment.
type AttemptRef struct {
	RepositoryID string
	TaskID       string
	Workflow     int
	Phase        int
	Step         *int
	BranchSync   *int
}

func element[T any](items []T, index int) (*T, error) {
	if index < 0 || index >= len(items) {
		return nil, fmt.Errorf("out-of-range index")
	}
	return &items[index], nil
}

func phaseAs[T Phase](w *Workflow, index int) (T, error) {
	var zero T
	if w == nil {
		return zero, fmt.Errorf("workflow is required")
	}
	phase, err := element(w.Phases, index)
	if err != nil {
		return zero, err
	}
	value, ok := (*phase).(T)
	if !ok {
		return zero, fmt.Errorf("phase has the wrong kind")
	}
	return value, nil
}

// Revision identifies a retained workflow output with its one-based workflow
// revision number. Explicit reuse resolves to the original retained output.
type Revision struct {
	Number int
	Code   CodeOutput
}

// Output resolves a retained revision through the same tree, including explicit reuse.
func (w *Workflow) Output(ref OutputRef) (*CodeOutput, error) {
	output, _, _, err := w.resolveOutputWithOwner(ref)
	return output, err
}

// Revision resolves a retained revision with its one-based workflow number.
// Retained implementation outputs and review-selected tips increment the number;
// explicit reuse resolves to the original retained revision without incrementing.
func (w *Workflow) Revision(ref OutputRef) (Revision, error) {
	output, ownerPhase, _, err := w.resolveOutputOwner(ref)
	if err != nil {
		return Revision{}, err
	}
	number := 0
	for i := 0; i <= ownerPhase; i++ {
		switch p := w.Phases[i].(type) {
		case *ImplementationPhase:
			if p != nil {
				if _, captured := p.Output.(*CodeOutput); captured {
					number++
				}
			}
		case *ReviewPhase:
			if p != nil && p.Scope.Selected != nil {
				number++
			}
		}
	}
	return Revision{Number: number, Code: *output}, nil
}

// RevisionNumber returns the one-based workflow revision number for ref.
func (w *Workflow) RevisionNumber(ref OutputRef) (int, bool) {
	revision, err := w.Revision(ref)
	if err != nil {
		return 0, false
	}
	return revision.Number, true
}

// resolveOutput retains the safe boundary of every effort along explicit reuse,
// not just the original producer's older exit or the newest effort's handoff.
func (w *Workflow) resolveOutput(ref OutputRef) (*CodeOutput, time.Time, error) {
	output, _, boundary, err := w.resolveOutputOwner(ref)
	return output, boundary, err
}

func (w *Workflow) resolveOutputWithOwner(ref OutputRef) (*CodeOutput, int, time.Time, error) {
	return w.resolveOutputOwner(ref)
}

func (w *Workflow) resolveOutputOwner(ref OutputRef) (*CodeOutput, int, time.Time, error) {
	var boundary time.Time
	seen := make(map[int]bool)
	for {
		if seen[ref.Phase] {
			return nil, -1, boundary, fmt.Errorf("cyclic output reuse")
		}
		seen[ref.Phase] = true
		if review, err := phaseAs[*ReviewPhase](w, ref.Phase); err == nil && review != nil && review.Scope.Selected != nil {
			if review.StartedAt.After(boundary) {
				boundary = review.StartedAt
			}
			return review.Scope.Selected, ref.Phase, boundary, validateCodeOutput(review.Scope.Selected)
		}
		phase, err := phaseAs[*ImplementationPhase](w, ref.Phase)
		if err != nil || phase == nil || phase.Output == nil {
			return nil, -1, boundary, fmt.Errorf("output reference does not identify captured implementation output")
		}
		if err := captureProblem(phase); err != nil {
			return nil, -1, boundary, err
		}
		exit := phase.Execution.Process.(*ExitedProcess) // captureProblem requires an observed successful exit.
		if exit.At.After(boundary) {
			boundary = exit.At
		}
		if code, ok := phase.Output.(*CodeOutput); ok {
			return code, ref.Phase, boundary, validateCodeOutput(code)
		}
		reused, ok := phase.Output.(*ReusedOutput)
		if !ok || reused == nil || phase.Input == nil || reused.Input != *phase.Input {
			return nil, -1, boundary, fmt.Errorf("unchanged output must reuse this effort's exact input")
		}
		if reused.Input.Phase < 0 || reused.Input.Phase >= ref.Phase {
			return nil, -1, boundary, fmt.Errorf("output reuse requires an earlier input")
		}
		ref = reused.Input
	}
}

// Execution resolves an exact owner, including executions in earlier workflows.
func (s *State) Execution(ref AttemptRef) (*AgentExecution, error) {
	if ref.RepositoryID != s.RepositoryID || ref.TaskID != s.TaskID || ref.Workflow < 0 || ref.Workflow >= len(s.Workflows) {
		return nil, fmt.Errorf("execution has no owning workflow")
	}
	return s.Workflows[ref.Workflow].Execution(ExecutionRef{Phase: ref.Phase, Step: ref.Step, BranchSync: ref.BranchSync})
}

// Execution resolves the process at its owning effort, not by a generated ID.
func (w *Workflow) Execution(ref ExecutionRef) (*AgentExecution, error) {
	if ref.Step != nil && ref.BranchSync != nil {
		return nil, fmt.Errorf("execution cannot select both a review step and branch sync")
	}
	if ref.BranchSync != nil {
		return w.branchSyncExecution(ref.Phase, *ref.BranchSync)
	}
	if ref.Step == nil {
		p, err := phaseAs[*ImplementationPhase](w, ref.Phase)
		if err != nil || p == nil {
			return nil, fmt.Errorf("execution reference requires implementation")
		}
		return &p.Execution, nil
	}
	p, err := phaseAs[*ReviewPhase](w, ref.Phase)
	if err != nil || p == nil {
		return nil, fmt.Errorf("execution reference requires review")
	}
	step, err := element(p.Steps, *ref.Step)
	if err != nil {
		return nil, err
	}
	agent, ok := (*step).(*AgentReviewStep)
	if !ok || agent == nil {
		return nil, fmt.Errorf("execution reference requires agent review")
	}
	return &agent.Execution, nil
}

// Finding follows containment; scope/output and origin are not repeated fields.
func (w *Workflow) Finding(ref FindingRef) (*Finding, error) {
	p, err := phaseAs[*ReviewPhase](w, ref.Phase)
	if err != nil || p == nil {
		return nil, fmt.Errorf("finding reference requires review")
	}
	step, err := element(p.Steps, ref.Step)
	if err != nil {
		return nil, err
	}
	return element(stepFindings(*step), ref.Finding)
}

func (w *Workflow) branchSyncExecution(phase, syncIndex int) (*AgentExecution, error) {
	if p, err := phaseAs[*PublicationPhase](w, phase); err == nil && p != nil {
		sync, err := element(p.DirectSyncs, syncIndex)
		if err != nil || sync.Execution == nil {
			return nil, fmt.Errorf("execution reference requires direct-sync conflict resolution")
		}
		return sync.Execution, nil
	}
	p, err := phaseAs[*ExternalReviewPhase](w, phase)
	if err != nil || p == nil {
		return nil, fmt.Errorf("execution reference requires external review")
	}
	sync, err := element(p.BranchSyncs, syncIndex)
	if err != nil || sync.ConflictResolution == nil {
		return nil, fmt.Errorf("execution reference requires branch-sync conflict resolution")
	}
	return &sync.ConflictResolution.Execution, nil
}

// Equal compares containment values, not the allocation identity of optional
// index pointers from independently decoded snapshots.
func (ref AttemptRef) Equal(other AttemptRef) bool {
	return ref.RepositoryID == other.RepositoryID && ref.TaskID == other.TaskID && ref.Workflow == other.Workflow && ref.Phase == other.Phase && sameOptionalIndex(ref.Step, other.Step) && sameOptionalIndex(ref.BranchSync, other.BranchSync)
}
func sameOptionalIndex(left, right *int) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}
