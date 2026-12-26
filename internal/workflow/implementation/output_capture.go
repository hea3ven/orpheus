// Package implementation owns execution and retained output for an implementation effort.
package implementation

import (
	"context"
	"fmt"
	"log/slog"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	revisions "github.com/hea3ven/orpheus/internal/workflow/revision"
)

type OutputGit interface {
	revisions.Refs
	revisions.Objects
	CheckNoOperation(ctx context.Context, dir string) error
	CheckoutIdentity(ctx context.Context, dir string) (gitmeta.CheckoutIdentity, error)
	CheckRefFormat(ctx context.Context, dir, ref string) error
	CommitIndex(ctx context.Context, dir string, input gitmeta.CheckoutIdentity, message, reflogAction string) (string, error)
	CommitParents(ctx context.Context, dir, commit string) ([]string, error)
	IndexTree(ctx context.Context, dir string) (string, error)
	LatestReflogEntry(ctx context.Context, dir, ref string) (gitmeta.ReflogEntry, error)
	StageAll(ctx context.Context, dir string) error
	WorktreeRoot(ctx context.Context, dir string) (string, error)
}

type Service struct {
	Paths  state.Paths
	Store  phaseexec.Store
	Git    OutputGit
	Logger *slog.Logger
}

type Intent struct{ Owner work.AttemptRef }
type Request struct{}
type OutputCaptured struct {
	Owner  work.AttemptRef
	Output work.CodeOutput
}

type captureObservation struct {
	owner        work.AttemptRef
	hasInput     bool
	gitConfirmed bool
	result       captureResult
}

// Next selects capture or verification from committed facts. Handoff and an
// observed successful process remain independent prerequisites for either.
func (s Service) Next(current work.State, intent Intent) (phaseexec.Selection[Request, OutputCaptured], error) {
	return s.next(current, intent, nil)
}

func (s Service) next(current work.State, intent Intent, obs *captureObservation) (phaseexec.Selection[Request, OutputCaptured], error) {
	ref := intent.Owner
	if err := current.CheckOutputCapture(ref); err != nil {
		return phaseexec.Selection[Request, OutputCaptured]{}, err
	}
	w := &current.Workflows[ref.Workflow]
	p := w.Phases[ref.Phase].(*work.ImplementationPhase)
	if p.Output != nil {
		output, err := w.Output(work.OutputRef{Phase: ref.Phase})
		if err != nil {
			return phaseexec.Selection[Request, OutputCaptured]{}, err
		}
		return phaseexec.Return[Request](OutputCaptured{Owner: ref, Output: *output}), nil
	}
	return phaseexec.Run[Request, OutputCaptured](s.captureOperation(ref, obs)), nil
}

func (s Service) captureOperation(ref work.AttemptRef, obs *captureObservation) phaseexec.Operation {
	return phaseexec.Operation{Name: "capture implementation output", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		if err := current.CheckOutputCapture(ref); err != nil {
			return phaseexec.Prepared{}, err
		}
		w := &current.Workflows[ref.Workflow]
		p := w.Phases[ref.Phase].(*work.ImplementationPhase)
		prepared := w.Context()
		input, err := implementationInput(w, prepared, p)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		if obs != nil {
			obs.owner = ref
			obs.hasInput = p.Input != nil
		}
		request := RevisionCapture{Directory: prepared.Directory, Input: gitmeta.CheckoutIdentity{Commit: input.Commit, Ref: "refs/heads/" + prepared.TaskBranch}, Ref: phaseexec.RevisionNamespace(ref), Message: p.Completion.CommitSubject + "\n\n" + p.Completion.CommitBody}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			return s.runCapture(ctx, w, p, input, ref, request, obs)
		}}, nil
	}}
}

func (s Service) runCapture(
	ctx context.Context,
	w *work.Workflow,
	p *work.ImplementationPhase,
	input work.CodeIdentity,
	ref work.AttemptRef,
	request RevisionCapture,
	obs *captureObservation,
) phaseexec.Result {
	captured, err := captureRevision(ctx, s.Git, request)
	if err != nil {
		if obs != nil && captured.record.Commit != "" && captured.record.RetainedRef != "" {
			obs.result = captured
			obs.gitConfirmed = true
		}
		return phaseexec.Result{Err: err}
	}
	revision := captured.record
	if revision.Reused && (revision.Commit != input.Commit || revision.Tree != input.Tree) {
		return phaseexec.Result{Err: fmt.Errorf("unchanged output does not match this effort's exact input revision")}
	}
	// Reuse inherits the earlier owner's retained ref, not a new checkpoint.
	retained := revision
	if revision.Reused && p.Input != nil {
		output, err := w.Output(*p.Input)
		if err != nil {
			return phaseexec.Result{Err: err}
		}
		retained = revisions.Record{Commit: output.Commit, Tree: output.Tree, RetainedRef: output.RetainedRef}
	}
	if err := revisions.VerifyRetainedRevision(ctx, s.Git, request.Directory, retained); err != nil {
		return phaseexec.Result{Err: err}
	}
	if obs != nil {
		obs.result = captured
		obs.gitConfirmed = true
	}
	return phaseexec.Result{Update: capturedOutput(ref, revision)}
}

func capturedOutput(ref work.AttemptRef, revision revisions.Record) phaseexec.Change {
	return func(current *work.State) (bool, error) {
		if err := current.CheckOutputCapture(ref); err != nil {
			return false, err
		}
		effort := current.Workflows[ref.Workflow].Phases[ref.Phase].(*work.ImplementationPhase)
		if effort.Output != nil {
			return false, nil
		}
		effort.Output = &work.CodeOutput{CodeIdentity: work.CodeIdentity{Commit: revision.Commit, Tree: revision.Tree}, RetainedRef: revision.RetainedRef}
		if revision.Reused && effort.Input != nil {
			effort.Output = &work.ReusedOutput{Input: *effort.Input}
		}
		return true, nil
	}
}

// ExecuteCapture preserves retry guidance even when Git succeeded but saving
// the output failed. It never retries the operation itself.
func ExecuteCapture(ctx context.Context, current work.State, op phaseexec.Operation, execute func(context.Context, work.State, phaseexec.Operation) (work.State, error)) (work.State, error) {
	saved, err := execute(ctx, current, op)
	if err != nil {
		err = fmt.Errorf("retained Git output could not be saved; retry this effort without changing its input: %w", err)
	}
	return saved, err
}

// Capture drives the phase boundary for callers that only need retained output.
// Existing output is still verified on retry; no checkout admission is imposed.
func (s Service) Capture(ctx context.Context, ref work.AttemptRef) (work.CodeOutput, error) {
	runner := phaseexec.Runner{Store: s.Store, Paths: s.Paths, RepositoryID: ref.RepositoryID, TaskID: ref.TaskID, Logger: s.Logger}
	current, err := runner.Load(ctx)
	if err != nil {
		return work.CodeOutput{}, err
	}
	for {
		selected, err := s.Next(current, Intent{Owner: ref})
		if err != nil {
			return work.CodeOutput{}, err
		}
		if op, ok := selected.Operation(); ok {
			current, err = ExecuteCapture(ctx, current, op, runner.Execute)
			if err != nil {
				return work.CodeOutput{}, err
			}
			continue
		}
		outcome, _ := selected.Outcome()
		err = revisions.VerifyRetainedRevision(ctx, s.Git, current.Workflows[ref.Workflow].Context().Directory, revisions.Record{Commit: outcome.Output.Commit, Tree: outcome.Output.Tree, RetainedRef: outcome.Output.RetainedRef})
		return outcome.Output, err
	}
}

func implementationInput(w *work.Workflow, prepared *work.WorkContext, p *work.ImplementationPhase) (work.CodeIdentity, error) {
	if p.Input == nil {
		return prepared.Baseline, nil
	}
	output, err := w.Output(*p.Input)
	if err != nil {
		return work.CodeIdentity{}, err
	}
	return output.CodeIdentity, nil
}
