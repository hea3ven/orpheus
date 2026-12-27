// Package delivery owns the behavior of the domain Publication phase.
package delivery

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/hea3ven/orpheus/internal/publication"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

type Backend interface {
	task.Getter
	task.Lister
	task.PRURLMutator
}

// Service is scoped to one task and invocation. Its transient observations never
// authorize recovery after restart; unresolved local effects still require input.
type Service struct {
	Paths                    state.Paths
	Source                   task.RepositorySource
	Task                     task.Task
	Backend                  Backend
	Git                      Git
	DirectGit                DirectGit
	PRProvider               pullrequest.Provider
	ConflictResolver         phaseexec.ConflictResolver
	ProcessProbe             phaseexec.ProcessProbe
	Commit                   func(context.Context, phaseexec.Change) (work.State, error)
	Progress                 func(work.State) error
	Reporter                 progress.Reporter
	PromptRecovery           RecoveryPrompt
	Logger                   *slog.Logger
	reported                 bool
	reportedContext          *reportedPublicationContext
	disclosedPackagingCommit string
	afterExecute             func(error)
	afterResolverRun         func(work.State, error)
	pendingDirectRefresh     func()
	entry                    *work.AttemptRef

	refreshed        bool
	syncInput        *work.CodeIdentity
	freshConflict    bool
	preflight        *publicPreflight
	prObservation    *prObservation
	metadataObserved bool
	resolverLaunch   *phaseexec.PreparedConflictResolution
	resolverObserved bool
	pendingResolver  *phaseexec.PendingConflictResolution
}

// Request is a decision about recovery of an interrupted local operation.
type Request struct{ ID phaseexec.InputID }

type PhaseSelection = phaseexec.Selection[struct{}, Outcome]

func run(op phaseexec.Operation) PhaseSelection { return phaseexec.Run[struct{}, Outcome](op) }
func finish(outcome Outcome) PhaseSelection     { return phaseexec.Return[struct{}](outcome) }

type Outcome interface{ deliveryOutcome() }
type Stopped struct{}

type PRDelivered struct {
	Publication work.AttemptRef
	PRURL       string
	Task        task.Task
}

type DirectDelivered struct {
	Publication work.AttemptRef
	Task        task.Task
}

func (Stopped) deliveryOutcome()         {}
func (PRDelivered) deliveryOutcome()     {}
func (DirectDelivered) deliveryOutcome() {}

const RecoveryInput = "publication_recovery"

// StartAfter selects admission from a passed Review, without recording a phase.
func (s *Service) StartAfter(review work.AttemptRef) { s.entry = &review }

// Next selects one operation or returns a stop or recorded delivery.
func (s *Service) Next(ctx context.Context, current work.State) (selection PhaseSelection, err error) {
	defer func() {
		if err != nil && s.pendingResolver != nil {
			s.finishUnverifiedResolver(ctx, err)
		}
	}()
	w := lastWorkflow(&current)
	if s.entry != nil && !s.entered(current, w) {
		return run(s.reserve(*s.entry)), nil
	}
	selected, err := selectCommittedPublication(&current, s.Task)
	if err != nil {
		return PhaseSelection{}, err
	}
	owner := selected.owner(current)
	p := selected.publication
	if !s.refreshed {
		return run(s.refresh(owner)), nil
	}
	if err := s.reportContext(selected, owner); err != nil {
		return PhaseSelection{}, err
	}
	s.flushPendingDirectRefresh()
	if request := Pending(current); request != nil && !s.canContinueLocal(p) {
		return s.recoverPublication(ctx, current, selected)
	}
	if p.Consent == nil {
		return run(s.authorize(owner)), nil
	}
	if !s.reported && s.Progress != nil {
		return run(operation("report publication", owner, func(snapshot *work.State, _ *work.Workflow, _ *work.PublicationPhase) (phaseexec.Prepared, error) {
			return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
				err := s.Progress(*snapshot)
				s.reported = err == nil
				return phaseexec.Result{Err: err}
			}}, nil
		})), nil
	}
	if p.Delivery == nil {
		if err := s.disclosePackagingChanges(p); err != nil {
			return PhaseSelection{}, err
		}
		switch p.Target.(type) {
		case *work.PullRequestTarget:
			return s.nextPR(current, selected)
		case *work.DirectMergeTarget:
			return s.nextDirect(ctx, current, selected)
		default:
			return PhaseSelection{}, errors.New("unsupported publication target")
		}
	}
	return s.delivered(current, selected)
}

// Execute runs one delivery operation, invokes any operation-registered
// post-commit reporting hook, and logs newly confirmed delivery.
func (s *Service) Execute(ctx context.Context, current work.State, op phaseexec.Operation, execute func(context.Context, work.State, phaseexec.Operation) (work.State, error)) (work.State, error) {
	before := latestPublication(current)
	delivered := before != nil && before.Delivery != nil
	s.afterExecute = nil
	s.afterResolverRun = nil
	saved, err := execute(ctx, current, op)
	afterResolverRun := s.afterResolverRun
	s.afterResolverRun = nil
	if afterResolverRun != nil {
		afterResolverRun(saved, err)
	}
	afterExecute := s.afterExecute
	s.afterExecute = nil
	if afterExecute != nil {
		afterExecute(err)
	}
	if err != nil && s.pendingResolver != nil {
		s.finishUnverifiedResolver(ctx, err)
	}
	if err == nil && !delivered && s.Logger != nil {
		s.logDelivery(ctx, saved)
	}
	return saved, err
}

func latestPublication(current work.State) *work.PublicationPhase {
	w := lastWorkflow(&current)
	if w == nil {
		return nil
	}
	p, _ := w.LastPhase().(*work.PublicationPhase)
	return p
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
	switch p.Delivery.(type) {
	case *work.PullRequestDelivery:
		attrs = append(attrs, slog.String("flow", string(publication.IntegrationFlowPullRequest)))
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

func (s *Service) delivered(current work.State, selected committedPublication) (PhaseSelection, error) {
	owner, p := selected.owner(current), selected.publication
	if needsRefRelease(p) {
		return run(s.releaseHistory(owner)), nil
	}
	switch delivered := p.Delivery.(type) {
	case *work.PullRequestDelivery:
		if !s.metadataObserved {
			return run(s.recordPRMetadata(owner, delivered.PullRequest.URL)), nil
		}
		return finish(PRDelivered{Publication: owner, PRURL: delivered.PullRequest.URL, Task: s.Task}), nil
	case *work.DirectDelivery:
		return finish(DirectDelivered{Publication: owner, Task: s.Task}), nil
	default:
		return PhaseSelection{}, errors.New("publication did not establish observed delivery")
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

// Shared delivery operations mutate the integration checkout, destination
// tracking refs or repository-wide Git configuration.
func sharedOperation(name string, owner work.AttemptRef, prepare func(*work.State, *work.Workflow, *work.PublicationPhase) (phaseexec.Prepared, error)) phaseexec.Operation {
	op := operation(name, owner, prepare)
	op.SharedMutation = true
	return op
}

// operation freezes phase inputs under task ownership. Each effect returns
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

type prLinkResult uint8

const (
	prLinkNone prLinkResult = iota
	prLinkCreated
	prLinkConfirmed
	prLinkConflict
)

func (s *Service) recordPRMetadata(owner work.AttemptRef, url string) phaseexec.Operation {
	return operation("record publication PR", owner, func(_ *work.State, _ *work.Workflow, _ *work.PublicationPhase) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			observed, linkResult, err := recordPublicationPR(ctx, s.Backend, s.Task, url)
			if err != nil {
				s.reportPRLinkFailure(url, linkResult)
				return phaseexec.Result{Err: err}
			}
			s.Task, s.metadataObserved = observed, true
			s.reportPRLinkSuccess(linkResult)
			return phaseexec.Result{}
		}}, nil
	})
}

func recordPublicationPR(ctx context.Context, backend Backend, item task.Task, url string) (task.Task, prLinkResult, error) {
	metadata := item.OrpheusMetadata()
	if metadata.HasPRURL && metadata.PRURL != "" && metadata.PRURL != url {
		return task.Task{}, prLinkConflict, errors.New("task source names a different PR; refusing to overwrite it")
	}
	if metadata.HasPRURL && metadata.PRURL == url {
		return item, prLinkConfirmed, nil
	}
	if backend == nil {
		return task.Task{}, prLinkNone, errors.New("publication task source is required")
	}
	if err := backend.SetPRURL(ctx, item.ID, url); err != nil {
		return task.Task{}, prLinkNone, err
	}
	observed, err := backend.Get(ctx, item.ID)
	if err != nil {
		return task.Task{}, prLinkNone, err
	}
	if observed.OrpheusMetadata().PRURL != url {
		return task.Task{}, prLinkNone, errors.New("task-source PR update was not independently observed")
	}
	return observed, prLinkCreated, nil
}

func needsRefRelease(p *work.PublicationPhase) bool {
	if _, pr := p.Target.(*work.PullRequestTarget); pr && p.Delivery == nil {
		return false
	}
	return p.Operation != nil && p.Operation.Public != nil && p.PrivateRefsReleasedAt == nil
}

func (s *Service) releaseHistory(owner work.AttemptRef) phaseexec.Operation {
	return operation("release private publication history", owner, func(_ *work.State, w *work.Workflow, p *work.PublicationPhase) (phaseexec.Prepared, error) {
		prURL := ""
		if prDelivery, ok := p.Delivery.(*work.PullRequestDelivery); ok {
			prURL = prDelivery.PullRequest.URL
		}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			root := owner
			root.Phase = 0
			revisions := phaseexec.RevisionNamespace(root)
			revisions = revisions[:len(revisions)-1]
			err := ReleasePrivatePublicationRefs(ctx, s.Git, w.Context().Directory, []string{revisions, phaseexec.PublicationInputNamespace(root) + "/"})
			if err != nil {
				if prURL != "" {
					s.reportPRRefReleaseFailure(prURL, false)
				}
				return phaseexec.Result{Err: err}
			}
			at := time.Now().UTC()
			if prURL != "" {
				s.afterExecute = func(err error) {
					if err != nil {
						s.reportPRRefReleaseFailure(prURL, true)
					}
				}
			}
			return phaseexec.Result{Update: change(owner, func(_ *work.State, _ *work.Workflow, p *work.PublicationPhase) (bool, error) {
				p.PrivateRefsReleasedAt = &at
				return true, nil
			})}
		}}, nil
	})
}

func (s *Service) canContinueLocal(p *work.PublicationPhase) bool {
	return p.DirectSync != nil && p.DirectSync.Result == nil && s.freshConflict
}

// task run authorizes committed output after review. Bind that authority to
// each immutable selection before performing any delivery effects.
func (s *Service) authorize(owner work.AttemptRef) phaseexec.Operation {
	return operation("authorize configured delivery", owner, func(snapshot *work.State, _ *work.Workflow, _ *work.PublicationPhase) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			if err := s.verifyPublicationInput(ctx, *snapshot, owner); err != nil {
				return phaseexec.Result{Err: err}
			}
			at := time.Now().UTC()
			return phaseexec.Result{Update: change(owner, func(current *work.State, _ *work.Workflow, _ *work.PublicationPhase) (bool, error) {
				err := current.AuthorizePublication(owner.Workflow, work.PublicationRef{Phase: owner.Phase}, at, "task run authorized delivery of committed output after successful review")
				return err == nil, err
			})}
		}}, nil
	})
}

func lastWorkflow(current *work.State) *work.Workflow {
	if len(current.Workflows) == 0 {
		return nil
	}
	return &current.Workflows[len(current.Workflows)-1]
}
