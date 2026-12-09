package workflow

import (
	"context"
	"errors"
	"fmt"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"maps"
	"time"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
)

// PhaseKind identifies a built-in purpose, independently of a terminal label.
type PhaseKind string

const (
	PhasePreparation    PhaseKind = "preparation"
	PhaseImplementation PhaseKind = "implementation"
	PhaseReview         PhaseKind = "review"
	PhasePublication    PhaseKind = "publication"
	PhaseExternalReview PhaseKind = "external_review"
	PhaseFinalization   PhaseKind = "finalization"
)

// View is a read-only projection of facts and legal continuation. It is not a
// second persistence aggregate. Callers may retain it across terminal rendering.
type View struct {
	Experiments              map[string]string
	TaskID                   string
	Title                    string
	Workflow                 int
	WorkflowCount            int
	Phase                    PhaseKind
	PhaseNumber              int
	PhaseAttempt             int
	BranchSyncNumber         int // One-based recorded branch sync occurrence, if applicable.
	Owner                    *work.AttemptRef
	Step                     *StepView
	Context                  *work.WorkContext
	Execution                *ExecutionView
	Revision                 *RevisionView
	Start                    *RevisionView
	Scope                    *ScopeView
	Findings                 []work.FindingRef
	Publication              *PublicationView
	PublicationContent       *work.PublicationContent
	PublicationContentLocked bool
	Published                *PublishedView
	Closure                  *work.TaskClosure
	ResetPending             bool
	ClosureIntentAt          *time.Time
	Next                     TaskRunRoute
	Pending                  *Interaction
}

// StepView describes an actual effort; kinds remain recognizable configuration keys.
type StepView struct {
	Name, Kind string
	Attempt    int
	Number     int // One-based recorded review step occurrence, if applicable.
}

// ExecutionView contains execution context, not process streams.
type ExecutionView struct {
	Profile string
	Purpose work.ExecutionPurpose
}

// RevisionView identifies retained output without implying approval.
type RevisionView struct {
	Number int
	Code   work.CodeIdentity
}

// ScopeView retains full-task comparison endpoints separately from output identity.
type ScopeView struct{ Baseline, Head string }

// PublishedView keeps previously delivered output separate from current local work.
type PublishedView struct {
	Input        work.CodeIdentity
	Revision     *RevisionView
	PublicCommit string
	PRURL        string
}

// PublicationView describes selected intent and independent observed delivery.
type PublicationView struct {
	Input               work.PublicationInput
	Comparison          work.PublicationComparison
	ReviewedDestination work.Destination
	Phase               work.PublicationRef
	Review              work.ReviewRef
	ReviewOutcome       work.ReviewOutcome
	Operation           string
	Effects             []string
	ReviewAttempt       int
	Flow                string
	PRDraft             bool
	Destination         work.Destination
	Consented           bool
	DeliveryObservedAt  *time.Time
	PRURL               string
	PRState             string
	PROutcome           *work.PROutcome
	PublicCommit        string
}

// Progress is a synchronous notification, separate from attached process stdio.
// Resumed means this invocation is continuing an existing effort, not a new attempt.
type Progress struct {
	View    View
	Resumed bool
}

// Inspect reads without recovery, reservation, prompting, or external effects.
func (s Controller) Inspect(ctx context.Context, taskID string) (View, error) {
	base, err := s.resolveInspectionTask(ctx, taskID)
	if err != nil {
		return View{}, err
	}
	snapshot, err := s.RunStore.Load(base.RepoID(), base.TaskID())
	if err != nil {
		return View{}, err
	}
	return InspectTaskWithProcessProbe(base.Task, snapshot, s.ProcessProbe)
}

// InspectTask projects workflow context and advice without selecting execution.
// Exported context is copied so rendering cannot mutate the storage snapshot.
// Without process observations, running executions remain explicitly unverifiable;
// Controller.Inspect supplies the configured process probe.
func InspectTask(item task.Task, snapshot taskstate.TaskState) (View, error) {
	return InspectTaskWithProcessProbe(item, snapshot, nil)
}

// InspectTaskWithProcessProbe also observes attached execution liveness without
// reconciling or changing the snapshot.
func InspectTaskWithProcessProbe(item task.Task, snapshot taskstate.TaskState, probe phaseexec.ProcessProbe) (View, error) {
	if snapshot.Work != nil {
		canonical, err := taskstate.Project(*snapshot.Work)
		if err != nil {
			return View{}, err
		}
		canonical.Historical = snapshot.Historical
		snapshot = canonical
	}

	route, err := inspectionRoute(item, snapshot)
	if err != nil {
		return View{}, err
	}
	return inspectWorkflow(item, snapshot, probe, route)
}

func inspectionRoute(item task.Task, snapshot taskstate.TaskState) (TaskRunRoute, error) {
	if snapshot.Historical {
		return TaskRunRoute{Action: TaskRunActionCompleted, Advice: "Pre-cutover task history is read-only."}, nil
	}
	route, err := SelectTaskRunRoute(item, snapshot)
	switch item.Status {
	case task.StatusCancelled:
		route, err = TaskRunRoute{Action: TaskRunActionCompleted, Advice: "Task is cancelled."}, nil
	case task.StatusClosed:
		open := item
		open.Status = task.StatusInProgress
		route, err = SelectTaskRunRoute(open, snapshot)
		if err == nil && route.Action != TaskRunActionRetryFinalization {
			route.Action = TaskRunActionCompleted
		}
	}
	return route, err
}

func inspectWorkflow(item task.Task, snapshot taskstate.TaskState, probe phaseexec.ProcessProbe, route TaskRunRoute) (View, error) {
	applyExecutionRecovery(&route, snapshot, probe)
	v := View{TaskID: item.ID, Title: item.Title, Next: route, Owner: route.Owner, Phase: PhasePreparation, PhaseAttempt: 1, Step: &StepView{Name: "prepare-workdir", Kind: "system", Attempt: 1}}
	if snapshot.Work == nil || len(snapshot.Work.Workflows) == 0 {
		return v, nil
	}
	w := &snapshot.Work.Workflows[len(snapshot.Work.Workflows)-1]
	fillWorkflowContext(&v, w, len(snapshot.Work.Workflows))
	if len(w.Phases) == 0 {
		return v, nil
	}
	for _, phase := range w.Phases {
		if phaseKind(phase) == phaseKind(w.LastPhase()) {
			v.PhaseAttempt++
		}
	}
	v.PhaseAttempt--
	v.PhaseNumber = len(w.Phases)
	v.Phase = phaseKind(w.LastPhase())
	fillPublishedView(&v, w)
	if err := fillPhaseView(&v, w); err != nil {
		return View{}, err
	}
	if snapshot.Historical {
		v.Findings = nil
	}
	var err error
	v.Pending, err = pendingInteraction(v, snapshot)
	return v, err
}

func fillWorkflowContext(v *View, w *work.Workflow, count int) {
	v.Experiments = maps.Clone(w.Experiments)
	if w.Publication != nil {
		content := *w.Publication
		v.PublicationContent = &content
	}
	v.ResetPending = w.ResetRequestedAt != nil
	v.PublicationContentLocked = w.PublicationLocked()
	v.WorkflowCount, v.Workflow = count, count
	if prepared := w.Context(); prepared != nil {
		preparedCopy := *prepared
		v.Context = &preparedCopy
	}
}

func fillPhaseView(v *View, w *work.Workflow) error {
	switch p := w.LastPhase().(type) {
	case *work.ImplementationPhase:
		fillImplementationView(v, w, p)
	case *work.ReviewPhase:
		fillReviewView(v, w, p)
	case *work.PublicationPhase:
		fillPublicationView(v, w, p)
		v.Step = &StepView{Name: "deliver-plan", Kind: "system", Attempt: 1}
		if p.NeedsPublicationRecovery() {
			v.Step = &StepView{Name: "recover-publication", Kind: "manual", Attempt: 1}
		} else if p.Consent == nil {
			v.Step = &StepView{Name: "publication-decision", Kind: "manual", Attempt: 1}
		}
	case *work.ExternalReviewPhase:
		fillPublicationView(v, w, w.Phases[p.Publication.Phase].(*work.PublicationPhase))
		v.Step = &StepView{Name: "observe-pr", Kind: "system", Attempt: 1}
		v.BranchSyncNumber = len(p.BranchSyncs)
		if p.Outcome != nil {
			outcome := *p.Outcome
			v.Publication.PROutcome = &outcome
			v.Publication.PRState = string(outcome.State)
		}
	case *work.FinalizationPhase:
		prerequisite, err := w.FinalizationContext(len(w.Phases) - 1)
		if err != nil {
			return err
		}
		fillPublicationView(v, w, w.Phases[prerequisite.Publication.Phase].(*work.PublicationPhase))
		if prerequisite.Outcome != nil {
			v.Publication.PROutcome = prerequisite.Outcome
			v.Publication.PRState = string(prerequisite.Outcome.State)
		}
		if p.ClosureIntentAt != nil {
			intent := *p.ClosureIntentAt
			v.ClosureIntentAt = &intent
		}
		if p.Closure != nil {
			closureCopy := *p.Closure
			v.Closure = &closureCopy
		}
		v.Step = &StepView{Name: "close-task", Kind: "system", Attempt: 1}
	}
	return nil
}

func fillImplementationView(v *View, w *work.Workflow, p *work.ImplementationPhase) {
	v.Execution = &ExecutionView{Profile: p.Execution.Profile, Purpose: work.PurposeImplementation}
	v.Findings = append([]work.FindingRef(nil), p.TargetFindings...)
	v.Step = &StepView{Name: "implement", Kind: "agent", Attempt: 1}
	if p.FollowUp != nil {
		v.Step.Name = "follow-up"
	} else if len(p.TargetFindings) > 0 {
		v.Step.Name = "repair-findings"
	}
	if p.Input != nil {
		v.Start = revisionView(w, *p.Input)
	}
	if p.Output != nil {
		v.Revision = revisionView(w, work.OutputRef{Phase: len(w.Phases) - 1})
		v.Step = &StepView{Name: "record-revision", Kind: "system", Attempt: 1}
	}
}

func fillReviewView(v *View, w *work.Workflow, p *work.ReviewPhase) {
	v.Revision = revisionView(w, p.Scope.RevisionRef(len(w.Phases)-1))
	v.Scope = &ScopeView{}
	if v.Revision != nil {
		v.Scope.Head = v.Revision.Code.Commit
	}
	if v.Context != nil {
		v.Scope.Baseline = v.Context.Baseline.Commit
	}
	v.Step = nil
	if len(p.Steps) > 0 {
		v.Step = reviewStepView(w, p, len(p.Steps)-1)
		if agent, ok := p.Steps[len(p.Steps)-1].(*work.AgentReviewStep); ok {
			v.Execution = &ExecutionView{Profile: agent.Execution.Profile, Purpose: work.PurposeReview}
		}
	}
}

func fillPublishedView(v *View, w *work.Workflow) {
	for _, phase := range w.Phases {
		publication, ok := phase.(*work.PublicationPhase)
		if !ok {
			continue
		}
		delivered, ok := publication.Delivery.(*work.PullRequestDelivery)
		if !ok {
			continue
		}
		reviewed := w.Phases[publication.Review.Phase].(*work.ReviewPhase)
		public, _ := w.PublicCode(publication)
		v.Published = &PublishedView{Input: publication.Input.Code.CodeIdentity, Revision: revisionView(w, reviewed.Scope.RevisionRef(publication.Review.Phase)), PublicCommit: public.Commit, PRURL: delivered.PullRequest.URL}
	}
}

func phaseKind(p work.Phase) PhaseKind {
	switch p.(type) {
	case *work.PreparationPhase:
		return PhasePreparation
	case *work.ImplementationPhase:
		return PhaseImplementation
	case *work.ReviewPhase:
		return PhaseReview
	case *work.PublicationPhase:
		return PhasePublication
	case *work.ExternalReviewPhase:
		return PhaseExternalReview
	case *work.FinalizationPhase:
		return PhaseFinalization
	default:
		return PhasePreparation
	}
}

func revisionView(w *work.Workflow, ref work.OutputRef) *RevisionView {
	output, err := w.Output(ref)
	if err != nil {
		return nil
	}
	number := 0
	for i, p := range w.Phases {
		if i > ref.Phase {
			break
		}
		switch p := p.(type) {
		case *work.ImplementationPhase:
			if _, captured := p.Output.(*work.CodeOutput); captured {
				number++
			}
		case *work.ReviewPhase:
			if p.Scope.Selected != nil {
				number++
			}
		}
	}
	return &RevisionView{Number: number, Code: output.CodeIdentity}
}

func reviewStepView(w *work.Workflow, p *work.ReviewPhase, index int) *StepView {
	slot := reviewSlotIndex(p.Steps[index])
	required := w.ReviewContracts[p.Contract].Slots[slot]
	attempt := 0
	for _, step := range p.Steps[:index+1] {
		if reviewSlotIndex(step) == slot {
			attempt++
		}
	}
	return &StepView{Name: required.ConfigKey, Kind: string(required.Kind), Attempt: attempt, Number: index + 1}
}

func reviewSlotIndex(step work.ReviewStep) int {
	switch p := step.(type) {
	case *work.ManualReviewStep:
		return p.Slot
	case *work.CheckStep:
		return p.Slot
	case *work.AgentReviewStep:
		return p.Slot
	}
	return 0
}

func fillPublicationView(v *View, w *work.Workflow, p *work.PublicationPhase) {
	review := w.Phases[p.Review.Phase].(*work.ReviewPhase)
	v.Revision = revisionView(w, review.Scope.RevisionRef(p.Review.Phase))
	info := &PublicationView{Input: p.Input, Comparison: p.Comparison, ReviewedDestination: *review.Scope.Destination, Destination: p.Destination, Review: p.Review, Consented: p.Consent != nil, Flow: "pull-request", PRState: "awaiting observation"}
	info.ReviewOutcome, _ = w.ReviewOutcome(p.Review)
	for index, phase := range w.Phases {
		if phase == p {
			info.Phase = work.PublicationRef{Phase: index}
			break
		}
	}
	if target, ok := p.Target.(*work.PullRequestTarget); ok {
		info.PRDraft = target.Draft
	}
	info.Operation = "create-pr"
	info.Effects = []string{"Squash authorized input in the existing task checkout", "Push task branch", "Create pull request", "Release obsolete private refs after durable delivery", "Record pull request URL; keep task open"}
	if _, direct := p.Target.(*work.DirectMergeTarget); direct {
		info.Flow = "direct-merge"
		info.Operation = "direct-merge"
		info.Effects = []string{"Squash once in the task checkout and record public history", "Release obsolete private refs before sync or delivery", "Locally sync the fixed destination without another task review", "Renew consent for changed delivery input", "Record integration merge before destination push", "Push destination", "Close task after verified delivery", "Attempt safe worktree cleanup after closure"}
	}
	for i, phase := range w.Phases {
		if i > p.Review.Phase {
			break
		}
		if _, ok := phase.(*work.ReviewPhase); ok {
			info.ReviewAttempt++
		}
	}
	if public, ok := w.PublicCode(p); ok {
		info.PublicCommit = public.Commit
	}
	switch delivered := p.Delivery.(type) {
	case *work.PullRequestDelivery:
		info.PRURL = delivered.PullRequest.URL
		observed := delivered.ObservedAt
		info.DeliveryObservedAt = &observed
	case *work.DirectDelivery:
		observed := delivered.ObservedAt
		info.DeliveryObservedAt = &observed
	}
	v.Publication = info
}

func (s ReviewLifecycleService) notify(repoID string, item task.Task, resumed bool, step *StepView) error {
	if s.Progress == nil {
		return nil
	}
	snapshot, err := s.RunStore.Load(repoID, item.ID)
	if err != nil {
		return err
	}
	view, err := InspectTask(item, snapshot)
	if err != nil {
		return fmt.Errorf("inspect workflow progress: %w", err)
	}
	if step != nil {
		view.Step = step
	}
	if err := s.Progress(Progress{View: view, Resumed: resumed}); err != nil {
		return fmt.Errorf("%w: %w", ErrProgressUnavailable, err)
	}
	return nil
}

func (s DeliveryService) reportSnapshot(item task.Task, snapshot work.State, resumed bool) error {
	if s.Progress == nil {
		return nil
	}
	view, err := interactionView(item, snapshot)
	if err != nil {
		return err
	}
	if err := s.Progress(Progress{View: view, Resumed: resumed}); err != nil {
		return fmt.Errorf("%w: %w", ErrProgressUnavailable, err)
	}
	return nil
}

func (s Controller) resolveInspectionTask(ctx context.Context, taskID string) (ReviewContext, error) {
	source, err := task.ResolveTaskSource(s.Sources, taskID)
	if err != nil {
		return ReviewContext{}, err
	}
	backend, err := s.BackendFactory(source.Source)
	if err != nil {
		return ReviewContext{}, err
	}
	item, err := backend.Get(ctx, source.TaskID)
	if err != nil {
		return ReviewContext{}, err
	}
	if item.ID != source.TaskID {
		return ReviewContext{}, fmt.Errorf("task source returned a different task identity")
	}
	return ReviewContext{Source: source.Source, Task: item}, nil
}

// ErrProgressUnavailable means frontend output failed without answering a decision.
var ErrProgressUnavailable = errors.New("render workflow context")
