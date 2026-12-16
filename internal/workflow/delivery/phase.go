// Package delivery owns the behavior of the domain Publication phase.
package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
)

// ErrConsentRequired distinguishes publication consent from task review approval.
var ErrConsentRequired = errors.New("publication awaits explicit exact-plan authorization; review approval and retained commits do not grant consent")

type Backend interface {
	task.Getter
	task.Lister
	task.PRURLMutator
}

// Service is scoped to one task and invocation. Its transient observations never
// authorize recovery after restart; unresolved local effects still require input.
type Service struct {
	Paths            state.Paths
	Source           task.RepositorySource
	Task             task.Task
	Backend          Backend
	Git              Git
	DirectGit        DirectGit
	PRProvider       pullrequest.Provider
	ConflictResolver phaseexec.ConflictResolver
	ProcessProbe     phaseexec.ProcessProbe
	Commit           func(context.Context, phaseexec.Change) (work.State, error)
	Progress         func(work.State) error
	Logger           *slog.Logger
	reported         bool
	entry            *work.AttemptRef

	refreshed        bool
	syncInput        *work.CodeIdentity
	freshConflict    bool
	packageDescribed bool
	preflight        *publicPreflight
	prObservation    *prObservation
	metadataObserved bool
	resolverLaunch   *phaseexec.PreparedConflictResolution
	resolverObserved bool
}

type Request interface{ deliveryRequest() }
type ConsentRequest struct {
	ID          phaseexec.InputID
	Content     work.PublicationContent
	Input       work.PublicationInput
	Destination work.Destination
	Comparison  work.PublicationComparison
	Flow        publication.IntegrationFlow
	PRDraft     bool
}

type RecoveryRequest struct{ ID phaseexec.InputID }

func (ConsentRequest) deliveryRequest()  {}
func (RecoveryRequest) deliveryRequest() {}

type Outcome interface{ deliveryOutcome() }
type PRDelivered struct {
	Publication work.AttemptRef
	PRURL       string
	Task        task.Task
}

type DirectDelivered struct {
	Publication work.AttemptRef
	Task        task.Task
}

func (PRDelivered) deliveryOutcome()     {}
func (DirectDelivered) deliveryOutcome() {}

const (
	ConsentInput  = "publication_consent"
	RecoveryInput = "publication_recovery"
)

// StartAfter selects admission from a passed Review, without recording a phase.
func (s *Service) StartAfter(review work.AttemptRef) { s.entry = &review }

// Next selects an operation, a typed decision, or recorded delivery.
func (s *Service) Next(current work.State) (phaseexec.Selection[Request, Outcome], error) {
	w := lastWorkflow(&current)
	if s.entry != nil && !s.entered(current, w) {
		return phaseexec.Run[Request, Outcome](s.reserve(*s.entry)), nil
	}
	if w == nil {
		return phaseexec.Selection[Request, Outcome]{}, ErrConsentRequired
	}
	selected, err := selectPublication(&current, s.Task)
	if err != nil {
		return phaseexec.Selection[Request, Outcome]{}, err
	}
	owner := selected.owner(current)
	p := selected.publication
	if !s.refreshed {
		return phaseexec.Run[Request, Outcome](s.refresh(owner)), nil
	}
	if p.NeedsPublicationRecovery() && !s.canContinueLocal(p) {
		return phaseexec.Await[Request, Outcome](RecoveryRequest{ID: phaseexec.InputID{Owner: owner, Version: current.Version, Kind: RecoveryInput}}), nil
	}
	if p.Consent == nil {
		return phaseexec.Await[Request, Outcome](consentRequest(current, owner, w, p)), nil
	}
	if !s.reported && s.Progress != nil {
		return phaseexec.Run[Request, Outcome](operation("report publication", owner, func(snapshot *work.State, _ *work.Workflow, _ *work.PublicationPhase) (phaseexec.Prepared, error) {
			return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
				err := s.Progress(*snapshot)
				s.reported = err == nil
				return phaseexec.Result{Err: err}
			}}, nil
		})), nil
	}
	if p.Delivery == nil {
		switch p.Target.(type) {
		case *work.PullRequestTarget:
			return s.nextPR(current, selected)
		case *work.DirectMergeTarget:
			return s.nextDirect(current, selected)
		default:
			return phaseexec.Selection[Request, Outcome]{}, errors.New("unsupported publication target")
		}
	}
	return s.delivered(current, selected)
}

// Execute reports delivery when its independently verified receipt is first committed.
func (s *Service) Execute(ctx context.Context, current work.State, op phaseexec.Operation, execute func(context.Context, work.State, phaseexec.Operation) (work.State, error)) (work.State, error) {
	before, _ := lastWorkflow(&current).LastPhase().(*work.PublicationPhase)
	delivered := before != nil && before.Delivery != nil
	saved, err := execute(ctx, current, op)
	if err == nil && !delivered && s.Logger != nil {
		s.logDelivery(ctx, saved)
	}
	return saved, err
}

func (s *Service) logDelivery(ctx context.Context, saved work.State) {
	p, ok := lastWorkflow(&saved).LastPhase().(*work.PublicationPhase)
	if !ok || p.Delivery == nil {
		return
	}
	attrs := []slog.Attr{
		slog.String("component", "workflow"),
		slog.String("operation", "publish_task"),
		slog.String("repo_id", saved.RepositoryID),
		slog.String("task_id", saved.TaskID),
		slog.String("destination", p.Destination.Branch),
	}
	switch receipt := p.Delivery.(type) {
	case *work.PullRequestDelivery:
		attrs = append(attrs, slog.String("flow", string(publication.IntegrationFlowPullRequest)), slog.String("pr_url", receipt.PullRequest.URL))
	case *work.DirectDelivery:
		attrs = append(attrs, slog.String("flow", string(publication.IntegrationFlowDirectMerge)))
	}
	s.Logger.LogAttrs(ctx, slog.LevelInfo, "publication confirmed", attrs...)
}

// The initial plan is already refreshed once its reservation is committed.
func (s *Service) entered(current work.State, w *work.Workflow) bool {
	p, ok := w.LastPhase().(*work.PublicationPhase)
	if !ok || p.Review.Phase != s.entry.Phase || len(w.Phases)-1 != s.entry.Phase+1 ||
		len(current.Workflows)-1 != s.entry.Workflow || current.TaskID != s.entry.TaskID || current.RepositoryID != s.entry.RepositoryID {
		return false
	}
	s.refreshed, s.entry = true, nil
	return true
}

func (s *Service) delivered(current work.State, selected committedPublication) (phaseexec.Selection[Request, Outcome], error) {
	owner, p := selected.owner(current), selected.publication
	if needsRefRelease(p) {
		return phaseexec.Run[Request, Outcome](s.releaseHistory(owner)), nil
	}
	switch delivered := p.Delivery.(type) {
	case *work.PullRequestDelivery:
		if !s.metadataObserved {
			return phaseexec.Run[Request, Outcome](s.recordPRMetadata(owner, delivered.PullRequest.URL)), nil
		}
		return phaseexec.Return[Request, Outcome](PRDelivered{Publication: owner, PRURL: delivered.PullRequest.URL, Task: s.Task}), nil
	case *work.DirectDelivery:
		return phaseexec.Return[Request, Outcome](DirectDelivered{Publication: owner, Task: s.Task}), nil
	default:
		return phaseexec.Selection[Request, Outcome]{}, errors.New("publication did not establish observed delivery")
	}
}

func publicationPhaseIndex(w *work.Workflow) (int, error) {
	if _, publishing := w.LastPhase().(*work.PublicationPhase); !publishing {
		return 0, errors.New("active local work prevents publication")
	}
	return len(w.Phases) - 1, nil
}

func (s committedPublication) owner(current work.State) work.AttemptRef {
	return work.AttemptRef{RepositoryID: current.RepositoryID, TaskID: current.TaskID, Workflow: s.workflowIndex, Phase: s.phaseIndex}
}

func publicationAt(current *work.State, owner work.AttemptRef) (*work.Workflow, *work.PublicationPhase, error) {
	if current.RepositoryID != owner.RepositoryID || current.TaskID != owner.TaskID || owner.Workflow != len(current.Workflows)-1 || owner.Step != nil || owner.BranchSync != nil {
		return nil, nil, phaseexec.ErrStaleInput
	}
	w := lastWorkflow(current)
	if w == nil || owner.Phase < 0 || owner.Phase >= len(w.Phases) {
		return nil, nil, phaseexec.ErrStaleInput
	}
	index, err := publicationPhaseIndex(w)
	if err != nil || index != owner.Phase {
		return nil, nil, phaseexec.ErrStaleInput
	}
	p, ok := w.Phases[owner.Phase].(*work.PublicationPhase)
	if !ok {
		return nil, nil, phaseexec.ErrStaleInput
	}
	return w, p, nil
}

// operation freezes phase inputs under mutation protection. Each effect returns
// just its own observation update, never a replacement for the old snapshot.
func operation(name string, owner work.AttemptRef, prepare func(*work.State, *work.Workflow, *work.PublicationPhase) (phaseexec.Prepared, error)) phaseexec.Operation {
	return phaseexec.Operation{Name: name, Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		w, p, err := publicationAt(current, owner)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		return prepare(current, w, p)
	}}
}

func change(owner work.AttemptRef, update func(*work.State, *work.Workflow, *work.PublicationPhase) (bool, error)) phaseexec.Change {
	return func(current *work.State) (bool, error) {
		w, p, err := publicationAt(current, owner)
		if err != nil {
			return false, err
		}
		return update(current, w, p)
	}
}

func appendPublication(owner work.AttemptRef, plan *work.PublicationPhase) phaseexec.Change {
	return change(owner, func(_ *work.State, w *work.Workflow, _ *work.PublicationPhase) (bool, error) {
		w.Phases = append(w.Phases, plan)
		return true, nil
	})
}

func (s *Service) recordPRMetadata(owner work.AttemptRef, url string) phaseexec.Operation {
	return operation("record publication PR", owner, func(_ *work.State, _ *work.Workflow, _ *work.PublicationPhase) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			observed, err := recordPublicationPR(ctx, s.Backend, s.Task, url)
			if err == nil {
				s.Task, s.metadataObserved = observed, true
			}
			return phaseexec.Result{Err: err}
		}}, nil
	})
}

func recordPublicationPR(ctx context.Context, backend Backend, item task.Task, url string) (task.Task, error) {
	metadata := item.OrpheusMetadata()
	if metadata.HasPRURL && metadata.PRURL != "" && metadata.PRURL != url {
		return task.Task{}, errors.New("task source names a different PR; refusing to overwrite it")
	}
	if metadata.HasPRURL && metadata.PRURL == url {
		return item, nil
	}
	if backend == nil {
		return task.Task{}, errors.New("publication task source is required")
	}
	if err := backend.SetPRURL(ctx, item.ID, url); err != nil {
		return task.Task{}, err
	}
	observed, err := backend.Get(ctx, item.ID)
	if err != nil {
		return task.Task{}, err
	}
	if observed.OrpheusMetadata().PRURL != url {
		return task.Task{}, errors.New("task-source PR update was not independently observed")
	}
	return observed, nil
}

func needsRefRelease(p *work.PublicationPhase) bool {
	if _, pr := p.Target.(*work.PullRequestTarget); pr && p.Delivery == nil {
		return false
	}
	return p.Operation != nil && p.Operation.Public != nil && p.PrivateRefsReleasedAt == nil
}

func (s *Service) releaseHistory(owner work.AttemptRef) phaseexec.Operation {
	return operation("release private publication history", owner, func(_ *work.State, w *work.Workflow, _ *work.PublicationPhase) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			root := owner
			root.Phase = 0
			revisions := phaseexec.RevisionNamespace(root)
			revisions = revisions[:len(revisions)-1]
			err := ReleasePrivatePublicationRefs(ctx, s.Git, w.Context().Directory, []string{revisions, phaseexec.PublicationInputNamespace(root) + "/"})
			if err != nil {
				return phaseexec.Result{Err: err}
			}
			at := time.Now().UTC()
			return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
				p.PrivateRefsReleasedAt = &at
				return true, nil
			})}
		}}, nil
	})
}

func (s *Service) canContinueLocal(p *work.PublicationPhase) bool {
	return p.DirectSync != nil && p.DirectSync.Result == nil && (s.freshConflict || s.resolverLaunch != nil || s.resolverObserved)
}

func packageTreeError(expected, actual work.CodeIdentity) error {
	return fmt.Errorf("packaging changed authorized tree %s to actual committed tree %s at %s on the owned task branch; nothing was pushed. Continue task run for a new proceed-or-abort decision on the actual committed input", expected.Tree, actual.Tree, actual.Commit)
}

func selectPublication(snapshot *work.State, item task.Task) (committedPublication, error) {
	// Refresh checks an unconsented selection before it becomes an input request.
	selected, err := selectCommittedPublication(snapshot, item)
	if !errors.Is(err, ErrConsentRequired) {
		return selected, err
	}
	if len(snapshot.Workflows) == 0 {
		return selected, err
	}
	w := lastWorkflow(snapshot)
	pi, ownerErr := publicationPhaseIndex(w)
	if ownerErr != nil {
		return selected, ownerErr
	}
	p := w.Phases[pi].(*work.PublicationPhase)
	return committedPublication{workflowIndex: len(snapshot.Workflows) - 1, phaseIndex: pi, workflow: w, publication: p, prepared: w.Context(), output: &p.Input.Code, destination: &p.Destination}, nil
}

func lastWorkflow(current *work.State) *work.Workflow {
	if len(current.Workflows) == 0 {
		return nil
	}
	return &current.Workflows[len(current.Workflows)-1]
}
