package review

import (
	"context"
	"errors"
	"fmt"

	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

// The checkout and resolved pipeline are invocation-local observations, not a
// reservation or durable progress cursor.
type admittedCheckout struct {
	target   tasktarget.Target
	pipeline Pipeline
	selected *work.CodeOutput
	notice   *RevisionSelectionNotice
}

func (s *admission) inspect(intent admissionIntent) phaseexec.Operation {
	return phaseexec.Operation{Name: "admit selected review checkout", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		frozen := *current
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			target, err := s.reviewTarget(frozen)
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			observed := admittedCheckout{target: target}
			if err := s.admitCheckout(ctx, frozen, intent, &observed); err != nil {
				return checkoutAdmissionFailure(intent, err)
			}
			if intent.Mode != admissionResume {
				observed.pipeline, err = s.freshPipeline(frozen)
				if err != nil {
					return phaseexec.Result{Err: fmt.Errorf("task run %s: %w", s.Task.ID, err)}
				}
			}
			s.checkout = &observed
			return phaseexec.Result{}
		}}, nil
	}}
}

func checkoutAdmissionFailure(intent admissionIntent, err error) phaseexec.Result {
	if intent.Mode != admissionResume || !errors.Is(err, revisions.ErrCheckoutIdentityMismatch) {
		return phaseexec.Result{Err: err}
	}
	cause := fmt.Errorf("admit committed review revision: %w", err)
	return phaseexec.Result{Update: AdmissionFailureChange(intent.Owner, cause), Err: cause}
}

func (s *admission) freshPipeline(current work.State) (Pipeline, error) {
	name := ""
	if w := current.ActiveWorkflow(); w != nil {
		name = w.Config.ReviewPipeline
	}
	return ResolveTaskReviewPipeline(s.Paths, s.Repository, name)
}

func (s *admission) reviewTarget(current work.State) (tasktarget.Target, error) {
	view, err := taskstate.Project(current)
	if err != nil {
		return tasktarget.Target{}, err
	}
	facts, ok := taskstate.GitFactsFor(s.Paths, view)
	if !ok {
		return tasktarget.Target{}, fmt.Errorf("task has no Orpheus target; run `orpheus task run %s` first", s.Task.ID)
	}
	targets, err := tasktarget.ExpectedTargetsForTaskOrRecordedBranch(s.Repository, s.Task, facts.Branch, s.Paths)
	if err != nil {
		return tasktarget.Target{}, err
	}
	target, err := tasktarget.ClassifyGitFacts(facts, targets)
	if err != nil {
		return tasktarget.Target{}, fmt.Errorf("task has inconsistent taskstate target: %w", err)
	}
	metadataTarget, err := tasktarget.ClassifyMetadataTarget(s.Task.OrpheusMetadata(), targets)
	if err != nil {
		return tasktarget.Target{}, fmt.Errorf("task %s metadata target is invalid: %w", s.Task.ID, err)
	}
	if metadataTarget.Branch != target.Branch || metadataTarget.Worktree != target.Worktree {
		return tasktarget.Target{}, fmt.Errorf("task %s metadata target %q/%q does not mirror taskstate target %q/%q", s.Task.ID, metadataTarget.Branch, metadataTarget.Worktree, target.Branch, target.Worktree)
	}
	return target, nil
}

func (s *admission) admitCheckout(ctx context.Context, current work.State, intent admissionIntent, observed *admittedCheckout) error {
	if intent.Mode == admissionResume {
		candidate, err := committedInput(&current, intent.Owner)
		if err != nil {
			return err
		}
		return revisions.VerifyRevision(ctx, s.Git, observed.target.Worktree, candidate.Identity, candidate.Revision)
	}
	w := current.ActiveWorkflow()
	output, err := w.Output(implementationOutputForAdmission(w, intent.Owner))
	if err != nil {
		return err
	}
	comparison := revisions.Record{Commit: output.Commit, Tree: output.Tree, RetainedRef: output.RetainedRef}
	afterFailedCheck := endedWithFailedCheck(w)
	if afterFailedCheck {
		prior, err := committedInput(&current, intent.Owner)
		if err != nil {
			return err
		}
		comparison = prior.Revision
	}
	owner := intent.Owner
	owner.Phase++
	target := observed.target
	selection, err := SelectReviewRevision(ctx, s.Git, ReviewRevisionRequest{
		Directory: target.Worktree, Branch: target.Branch, Ref: phaseexec.RevisionNamespace(owner), Comparison: comparison,
	})
	if err != nil {
		return err
	}
	revision := selection.Revision
	if intent.Mode == admissionReplacePausedCheck && revision.Commit == comparison.Commit {
		return errors.New("paused check checkout returned to the reviewed commit; rerun to resume its decision")
	}
	if revision.Commit != comparison.Commit {
		observed.notice = &RevisionSelectionNotice{ComparedTo: comparison.Commit, AfterFailedCheck: afterFailedCheck, Selection: selection}
	}
	if revision.Commit != output.Commit {
		observed.selected = &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: revision.Commit, Tree: revision.Tree}, RetainedRef: revision.RetainedRef}
	}
	return nil
}
