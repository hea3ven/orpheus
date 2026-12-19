package review

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	gitmeta "github.com/hea3ven/orpheus/internal/git"
	"github.com/hea3ven/orpheus/internal/reviewviewer"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// Revision is a review occurrence, not a unique SHA. An unchanged repair
// can have a new completion and a new discussion on exactly the same tree.
type Revision struct {
	Number, PreviousManual   int
	Commit, Subject, Handoff string
	Completion               *work.Completion
	Status                   taskstate.ReviewStatus
	Steps                    []taskstate.ReviewStep
	HandoffRoute             *taskstate.ReviewHandoff
}

type Comparison struct{ Name, From, To string }

type ManualStepPrompt struct {
	Task                                 task.Task
	Review                               taskstate.ReviewAttempt
	Step                                 Step
	Threads                              []taskstate.ThreadView
	Revisions                            []Revision
	Baseline, Requirements, Next, Viewer string
	CheckFollowUp                        bool
	Routes                               []RouteOption
	Repairs                              int
	Files                                func(Comparison) ([]gitmeta.DiffFile, error)
	ViewDiff                             func(context.Context, Comparison, string, io.Reader) ([]reviewviewer.Note, error)
}

func (p ManualStepPrompt) TaskID() string { return p.Task.ID }
func (p ManualStepPrompt) Identity() string {
	if len(p.Revisions) == 0 {
		return p.TaskID()
	}
	r := p.Revisions[len(p.Revisions)-1]
	return fmt.Sprintf("%s · R%d (%.7s)", p.TaskID(), r.Number, r.Commit)
}

// Comparisons are relative to the selected review, never the active checkout.
func (p ManualStepPrompt) Comparisons(n int) (full, increment, since Comparison) {
	r := p.Revisions[n-1]
	full = Comparison{fmt.Sprintf("Full task · base → R%d", n), p.Baseline, r.Commit}
	increment = Comparison{"R1 changes · base → R1", p.Baseline, r.Commit}
	if n > 1 {
		increment.Name = fmt.Sprintf("R%d changes · R%d → R%d", n, n-1, n)
		increment.From = p.Revisions[n-2].Commit
	}
	if prev := r.PreviousManual; prev > 0 {
		since = Comparison{fmt.Sprintf("Since last manual · R%d → R%d", prev, n), p.Revisions[prev-1].Commit, r.Commit}
	}
	return
}

func manualAssessmentPrompt(opts PipelineRunOptions, owner work.AttemptRef, step Step) (ManualStepPrompt, phaseexec.InputID, error) {
	pending, err := PendingDecision(*opts.current)
	if err != nil {
		return ManualStepPrompt{}, phaseexec.InputID{}, err
	}
	if pending == nil || !pending.ID.Owner.Equal(owner) || (pending.ID.Kind != ManualInputKind && pending.ID.Kind != LimitInputKind) {
		return ManualStepPrompt{}, phaseexec.InputID{}, errors.Join(ErrInvalidExecution, phaseexec.ErrStaleInput)
	}
	config, err := LoadConfig(opts.Runner.Paths)
	if err != nil {
		return ManualStepPrompt{}, phaseexec.InputID{}, errors.Join(ErrPresentationUnavailable, err)
	}
	w := opts.current.ActiveWorkflow()
	phase := w.LastPhase().(*work.ReviewPhase)
	p := ManualStepPrompt{Task: opts.Task, Review: opts.Attempt, Step: step, Requirements: phase.Scope.Requirements, Baseline: w.Context().Baseline.Commit, Viewer: config.DiffViewer}
	last := opts.Attempt.Steps[*owner.Step]
	p.CheckFollowUp = last.RepairAssessment
	p.Next = "complete review; follow publication policy"
	slots := w.ReviewContracts[phase.Contract].Slots
	if last.Slot+1 < len(slots) {
		p.Next = slots[last.Slot+1].ConfigKey
	}
	if pending.ID.Kind == LimitInputKind {
		p.Routes = limitRoutes(w, phase)
		p.Repairs = last.BudgetStop.Used
		restart, err := ResolveFollowUpReviewPipeline(opts.Runner.Paths, opts.Source.Repository, w.Config)
		if err != nil {
			p.Routes[0].Unavailable = err.Error()
			p.Routes[0].Next = "Repair unavailable: " + err.Error()
		} else {
			p.Routes[0].Next = "Repair, then restart at " + restart.Steps[0].Name
		}
	}
	for i := range w.Threads {
		p.Threads = append(p.Threads, taskstate.ReadThread(w, i))
	}
	if err := p.history(opts); err != nil {
		return ManualStepPrompt{}, phaseexec.InputID{}, errors.Join(ErrPresentationUnavailable, err)
	}
	p.Files = func(c Comparison) ([]gitmeta.DiffFile, error) {
		return opts.CandidateGit.DiffFiles(opts.Context, opts.Workdir, c.From, c.To)
	}
	p.ViewDiff = func(ctx context.Context, c Comparison, path string, input io.Reader) ([]reviewviewer.Note, error) {
		if ctx == nil {
			ctx = opts.Context
		}
		request := reviewviewer.Request{Context: ctx, Viewer: config.DiffViewer, From: c.From, To: c.To, Path: path, ReadOnly: pending.ID.Kind == LimitInputKind, Stdin: input}
		if opts.Effects.ViewDiff != nil {
			return opts.Effects.ViewDiff(request)
		}
		return openLocalViewer(opts, step, request)
	}
	return p, pending.ID, nil
}

func (p *ManualStepPrompt) history(opts PipelineRunOptions) error {
	view, err := taskstate.Project(*opts.current)
	if err != nil {
		return err
	}
	w := opts.current.ActiveWorkflow()
	prev := 0
	for _, attempt := range view.Reviews {
		if attempt.Address.Workflow != view.CurrentWorkflow {
			continue
		}
		phase := w.Phases[attempt.Address.Phase].(*work.ReviewPhase)
		output, err := w.Output(phase.Scope.Output)
		if err != nil {
			return err
		}
		effort := w.Phases[phase.Scope.Output.Phase].(*work.ImplementationPhase)
		r := Revision{
			Number: attempt.Attempt, PreviousManual: prev,
			Commit: output.Commit, Handoff: output.Commit, Completion: effort.Completion,
			Status: attempt.Status, Steps: attempt.Steps, HandoffRoute: attempt.AgentHandoff,
		}
		if phase.Scope.Selected != nil {
			r.Commit = phase.Scope.Selected.Commit
		}
		// A no-change repair can reuse its input; its completion subject is
		// then not the subject of the retained commit.
		r.Subject, err = opts.CandidateGit.CommitSubject(opts.Context, opts.Workdir, r.Commit)
		if err != nil {
			r.Subject = "Subject unavailable: " + err.Error()
		}
		for _, step := range phase.Steps {
			if isManualAssessment(step) {
				prev = r.Number
			}
		}
		p.Revisions = append(p.Revisions, r)
	}
	return nil
}

func (p ManualStepPrompt) receipt(w *work.Workflow, submission *ManualSubmission, route work.LimitRoute) ManualReceipt {
	for _, option := range p.Routes {
		if option.Route == route {
			return ManualReceipt{Identity: p.Identity(), Step: p.Step.Name, Route: option.Label, Skipped: option.Skipped, Next: option.Next}
		}
	}
	receipt := manualReceipt(w, p.Step.Name, *submission)
	receipt.Identity = p.Identity()
	receipt.Next = p.Next
	if submission.Decision == ManualRequestChanges {
		receipt.Next = "repair, then restart review at step one"
	}
	for _, thread := range w.Threads {
		if !thread.Resolved() {
			receipt.Open++
		}
	}
	if h := p.Review.AgentHandoff; h != nil {
		for _, slot := range h.Skipped {
			receipt.Skipped = append(receipt.Skipped, strings.TrimSpace(slot.Name))
		}
	}
	return receipt
}
