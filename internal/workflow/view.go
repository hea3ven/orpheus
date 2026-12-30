package workflow

import (
	"maps"
	"time"

	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// PhaseKind identifies a built-in purpose, independently of a terminal label.
type PhaseKind = progress.PhaseKind

const (
	PhasePreparation    = progress.PhasePreparation
	PhaseImplementation = progress.PhaseImplementation
	PhaseReview         = progress.PhaseReview
	PhasePublication    = progress.PhasePublication
	PhaseExternalReview = progress.PhaseExternalReview
	PhaseFinalization   = progress.PhaseFinalization
)

// View is a read-only projection of facts and legal continuation. It is not a
// second persistence aggregate. Callers may retain it across terminal rendering.
type View struct {
	Config                   *work.WorkflowConfig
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
	Profile     string
	Purpose     work.ExecutionPurpose
	Interactive bool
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

// PublicationInputView projects the selected input with derived provenance.
type PublicationInputView struct {
	Code       work.CodeOutput
	Provenance string
}

// PublicationView describes selected intent and independent observed delivery.
type PublicationView struct {
	Input               PublicationInputView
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
	DeliveryObservedAt  *time.Time
	PRURL               string
	PRState             string
	PROutcome           *work.PROutcome
	PublicCommit        string
	PublicTree          string
	Delivered           *work.CodeIdentity
}

// InspectTask projects workflow context and advice without selecting execution.
// Exported context is copied so rendering cannot mutate the storage snapshot.
// Without process observations, running executions remain explicitly unverifiable;
// InspectTaskWithProcessProbe supplies the configured process probe.
func InspectTask(item task.Task, snapshot taskstate.TaskState) (View, error) {
	return InspectTaskWithProcessProbe(item, snapshot, nil)
}

// InspectTaskWithProcessProbe also observes attached execution liveness without
// reconciling or changing the snapshot.
func InspectTaskWithProcessProbe(item task.Task, snapshot taskstate.TaskState, probe phaseexec.ProcessProbe) (View, error) {
	if snapshot.Work != nil {
		canonical, err := taskstate.ProjectForInspection(*snapshot.Work, snapshot.Historical)
		if err != nil {
			return View{}, err
		}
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
	cfg := w.Config
	cfg.WorkDirectory = cfg.EffectiveWorkDirectory()
	v.Config = &cfg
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
		fillPublicationView(v, w, len(w.Phases)-1, p)
		v.Step = &StepView{Name: "deliver-plan", Kind: "system", Attempt: 1}
		if p.NeedsPublicationRecovery() {
			v.Step = &StepView{Name: "recover-publication", Kind: "manual", Attempt: 1}
		}
	case *work.ExternalReviewPhase:
		fillPublicationView(v, w, p.Publication.Phase, w.Phases[p.Publication.Phase].(*work.PublicationPhase))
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
		fillPublicationView(v, w, prerequisite.Publication.Phase, w.Phases[prerequisite.Publication.Phase].(*work.PublicationPhase))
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
	v.Execution = &ExecutionView{Profile: p.Execution.Profile, Purpose: work.PurposeImplementation, Interactive: p.Execution.Interactive}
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
			v.Execution = &ExecutionView{Profile: agent.Execution.Profile, Purpose: work.PurposeReview, Interactive: agent.Execution.Interactive}
		}
	}
}

func fillPublishedView(v *View, w *work.Workflow) {
	for i, phase := range w.Phases {
		publication, ok := phase.(*work.PublicationPhase)
		if !ok {
			continue
		}
		delivered, ok := publication.Delivery.(*work.PullRequestDelivery)
		if !ok {
			continue
		}
		reviewRef, reviewed, err := w.PublicationReview(i)
		if err != nil {
			continue
		}
		public, _ := w.PublicCode(publication)
		v.Published = &PublishedView{Input: publication.Input.CodeIdentity, Revision: revisionView(w, reviewed.Scope.RevisionRef(reviewRef.Phase)), PublicCommit: public.Commit, PRURL: delivered.PullRequest.URL}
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
	rev, err := w.Revision(ref)
	if err != nil {
		return nil
	}
	return &RevisionView{Number: rev.Number, Code: rev.Code.CodeIdentity}
}

func reviewStepView(w *work.Workflow, p *work.ReviewPhase, index int) *StepView {
	slot, attempt, ok := p.StepSlotAttempt(index)
	if !ok {
		return nil
	}
	required := w.ReviewContracts[p.Contract].Slots[slot]
	return &StepView{Name: required.ConfigKey, Kind: string(required.Kind), Attempt: attempt, Number: index + 1}
}

func fillPublicationView(v *View, w *work.Workflow, phaseIndex int, p *work.PublicationPhase) {
	reviewRef, review, err := w.PublicationReview(phaseIndex)
	if err != nil {
		return
	}
	reviewedRef := review.Scope.RevisionRef(reviewRef.Phase)
	v.Revision = revisionView(w, reviewedRef)
	reviewedDest := *review.Scope.Destination
	dest := reviewedDest
	if sync := p.LatestSync(); sync != nil {
		dest = sync.Destination
	}
	info := &PublicationView{
		Input:               PublicationInputView{Code: p.Input, Provenance: publicationInputProvenance(w, reviewedRef, p.Input)},
		ReviewedDestination: reviewedDest,
		Destination:         dest,
		Phase:               work.PublicationRef{Phase: phaseIndex},
		Review:              reviewRef,
		ReviewAttempt:       reviewAttemptNumber(w, reviewRef.Phase),
		PRState:             "awaiting observation",
	}
	info.ReviewOutcome, _ = w.ReviewOutcome(reviewRef)
	applyPublicationTargetView(info, p.Target)
	applyPublicationDeliveryView(info, w, p)
	v.Publication = info
}

func publicationInputProvenance(w *work.Workflow, reviewedRef work.OutputRef, input work.CodeOutput) string {
	if reviewed, err := w.Output(reviewedRef); err == nil && reviewed != nil && input.CodeIdentity == reviewed.CodeIdentity {
		return "reviewed_output"
	}
	return "operator_selected"
}

func reviewAttemptNumber(w *work.Workflow, reviewPhase int) int {
	attempt := 0
	for i, phase := range w.Phases {
		if i > reviewPhase {
			break
		}
		if _, ok := phase.(*work.ReviewPhase); ok {
			attempt++
		}
	}
	return attempt
}

func applyPublicationTargetView(info *PublicationView, target work.PublicationTarget) {
	if _, direct := target.(*work.DirectMergeTarget); direct {
		info.Flow = "direct-merge"
		info.Operation = "direct-merge"
		info.Effects = []string{"Squash once in the task checkout and record public history", "Release obsolete private refs before sync or delivery", "Locally sync the destination without another task review", "Record integration merge before destination push", "Push destination", "Close task after verified delivery", "Attempt safe worktree cleanup after closure"}
		return
	}
	info.Flow = "pull-request"
	info.Operation = "create-pr"
	info.Effects = []string{"Squash selected input in the existing task checkout", "Push task branch", "Create pull request", "Release obsolete private refs after durable delivery", "Record pull request URL; keep task open"}
	if pr, ok := target.(*work.PullRequestTarget); ok {
		info.PRDraft = pr.Draft
	}
}

func applyPublicationDeliveryView(info *PublicationView, w *work.Workflow, p *work.PublicationPhase) {
	public, ok := w.PublicCode(p)
	if ok {
		info.PublicCommit = public.Commit
		info.PublicTree = public.Tree
	}
	switch delivered := p.Delivery.(type) {
	case *work.PullRequestDelivery:
		info.Delivered = &public
		info.PRURL = delivered.PullRequest.URL
		observed := delivered.ObservedAt
		info.DeliveryObservedAt = &observed
	case *work.DirectDelivery:
		if integ := p.ActiveIntegration(); integ != nil && integ.Result != nil {
			code := *integ.Result
			info.Delivered = &code
		}
		observed := delivered.ObservedAt
		info.DeliveryObservedAt = &observed
	}
}
