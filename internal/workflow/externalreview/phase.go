// Package externalreview owns PR observation and post-publication branch maintenance.
package externalreview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/pullrequest"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/task"
	"github.com/hea3ven/orpheus/internal/tasktarget"
	"github.com/hea3ven/orpheus/internal/work"
	"github.com/hea3ven/orpheus/internal/workflow/branchsync"
	"github.com/hea3ven/orpheus/internal/workflow/phaseexec"
	"github.com/hea3ven/orpheus/internal/workflow/progress"
)

// Service is scoped to one task and one sync invocation. Native observations are
// transient; a fresh invocation reconciles the durable checkpoint before polling.
type Service struct {
	Paths            state.Paths
	Repository       task.Repository
	Task             task.Task
	Git              branchsync.Git
	PRProvider       pullrequest.Provider
	ConflictResolver phaseexec.ConflictResolver
	ProcessProbe     phaseexec.ProcessProbe
	Load             func(context.Context) (work.State, error)
	Checkpoint       func(context.Context, phaseexec.Change) (work.State, error)
	Observed         func(pullrequest.State) error
	Reporter         progress.Reporter
	Logger           *slog.Logger

	contextReported bool
	afterExecute    func(work.State, error)
	reconciled      bool
	status          *pullrequest.PullRequestStatus
	presented       bool
	checkpointed    bool
	branchResult    *branchsync.TaskBranchSyncResult
	resolver        *phaseexec.PreparedConflictResolution
	pendingResolver *phaseexec.PendingConflictResolution
	outcome         *Open
}

type Intent struct {
	UpdatePolicy branchsync.TaskBranchUpdatePolicy
	RecoveryOnly bool
}

type Request struct{}
type Outcome interface{ externalReviewOutcome() }
type Open struct {
	Updated bool
	Reason  string
	PRURL   string
}

type Merged struct{ PRURL string }
type ClosedUnmerged struct{ PRURL string }
type Reconciled struct{}

func (Open) externalReviewOutcome()           {}
func (Merged) externalReviewOutcome()         {}
func (ClosedUnmerged) externalReviewOutcome() {}
func (Reconciled) externalReviewOutcome()     {}

// AdmitDelivery selects the entry that binds External Review to an observed PR.
// Task run stops after this is committed; sync owns provider reconciliation.
func AdmitDelivery(current work.State, publication work.AttemptRef) (phaseexec.Operation, bool) {
	if _, entered := current.ActiveWorkflow().LastPhase().(*work.ExternalReviewPhase); entered {
		return phaseexec.Operation{}, false
	}
	return phaseexec.Operation{Name: "enter external review", Prepare: func(snapshot *work.State) (phaseexec.Prepared, error) {
		w := snapshot.ActiveWorkflow()
		if w == nil || publication.Workflow != len(snapshot.Workflows)-1 || publication.Phase != len(w.Phases)-1 {
			return phaseexec.Prepared{}, phaseexec.ErrStaleInput
		}
		w.Phases = append(w.Phases, &work.ExternalReviewPhase{Publication: work.PublicationRef{Phase: publication.Phase}})
		return phaseexec.Prepared{Changed: true}, nil
	}}, true
}

// HasActiveSync reports whether the active external review phase has an
// unsettled branch synchronization that still requires recovery.
func HasActiveSync(current work.State) bool {
	_, sync := activeSync(current)
	return sync != nil
}

// Execute runs one external-review operation and invokes any operation-registered
// post-commit progress reporting hook.
func (s *Service) Execute(
	ctx context.Context,
	current work.State,
	op phaseexec.Operation,
	execute func(context.Context, work.State, phaseexec.Operation) (work.State, error),
) (work.State, error) {
	s.afterExecute = nil
	saved, err := execute(ctx, current, op)
	afterExecute := s.afterExecute
	s.afterExecute = nil
	if afterExecute != nil {
		afterExecute(saved, err)
	}
	return saved, err
}

// Next never enters Finalization or selects a new publication or task review.
func (s *Service) Next(current work.State, intent Intent) (selection phaseexec.Selection[Request, Outcome], err error) {
	defer func() {
		if err != nil && s.pendingResolver != nil {
			s.finishUnverifiedResolver(context.Background(), err)
		}
	}()
	if current.RepositoryID != s.Repository.ID || current.TaskID != s.Task.ID {
		return phaseexec.Selection[Request, Outcome]{}, errors.New("external review state belongs to a different task")
	}
	w, external, publication, err := externalAt(&current)
	if err != nil {
		return phaseexec.Selection[Request, Outcome]{}, err
	}
	if err := s.reportContext(w, external, publication); err != nil {
		return phaseexec.Selection[Request, Outcome]{}, err
	}
	if !s.reconciled {
		if ref, sync := activeSync(current); sync != nil {
			return phaseexec.Run[Request, Outcome](s.recoveryOperation(ref)), nil
		}
		s.reconciled = true
	}
	url := publication.Delivery.(*work.PullRequestDelivery).PullRequest.URL
	// An already-closed source does not supersede a recorded PR outcome.
	if external.Outcome != nil {
		if external.Outcome.State == work.PRClosedUnmerged {
			return phaseexec.Return[Request, Outcome](ClosedUnmerged{PRURL: url}), nil
		}
		return phaseexec.Return[Request, Outcome](Merged{PRURL: url}), nil
	}
	if intent.RecoveryOnly {
		return phaseexec.Return[Request, Outcome](Reconciled{}), nil
	}
	if s.status == nil {
		return phaseexec.Run[Request, Outcome](s.pollOperation(url)), nil
	}
	if !s.presented {
		return phaseexec.Run[Request, Outcome](s.presentationOperation()), nil
	}
	if s.outcome != nil {
		outcome := *s.outcome
		outcome.PRURL = s.status.URL
		return phaseexec.Return[Request, Outcome](outcome), nil
	}
	return s.nextBranch(current, intent, url)
}

// Execute runs one external-review operation and ensures any open conflict
// resolver display is finished once with expanded output if execution fails
// before merge verification settles.
func (s *Service) Execute(
	ctx context.Context,
	current work.State,
	op phaseexec.Operation,
	execute func(context.Context, work.State, phaseexec.Operation) (work.State, error),
) (work.State, error) {
	saved, err := execute(ctx, current, op)
	if err != nil && s.pendingResolver != nil {
		s.finishUnverifiedResolver(ctx, err)
	}
	return saved, err
}

func (s *Service) nextBranch(current work.State, intent Intent, url string) (phaseexec.Selection[Request, Outcome], error) {
	opts, skipped, err := s.branchOptions(current, intent)
	if err != nil {
		return phaseexec.Selection[Request, Outcome]{}, err
	}
	if skipped != "" {
		s.reportSyncSkipped(skipped)
		return phaseexec.Return[Request, Outcome](Open{PRURL: s.status.URL, Reason: "branch update skipped: " + skipped}), nil
	}
	if !s.checkpointed {
		return phaseexec.Run[Request, Outcome](s.checkpointOperation(opts)), nil
	}
	ref, sync := activeSync(current)
	if sync == nil {
		return phaseexec.Selection[Request, Outcome]{}, errors.New("branch synchronization lost its unsettled checkpoint")
	}
	if s.branchResult == nil {
		return phaseexec.Run[Request, Outcome](s.mergeOperation(ref, opts)), nil
	}
	if s.branchResult.Status == branchsync.TaskBranchSyncConflicted {
		if sync.ConflictResolution == nil {
			if s.resolver == nil {
				return phaseexec.Run[Request, Outcome](s.resolverSelectionOperation(ref, opts, url)), nil
			}
			return phaseexec.Run[Request, Outcome](s.resolverOperation(ref, opts)), nil
		}
		if sync.LocalCommit == nil {
			return phaseexec.Run[Request, Outcome](s.commitOperation(ref, opts)), nil
		}
	}
	return phaseexec.Run[Request, Outcome](s.pushOperation(ref, opts)), nil
}

func externalAt(current *work.State) (*work.Workflow, *work.ExternalReviewPhase, *work.PublicationPhase, error) {
	w := current.ActiveWorkflow()
	if w == nil {
		return nil, nil, nil, errors.New("branch sync requires its workflow-owned delivered PR")
	}
	external, ok := w.LastPhase().(*work.ExternalReviewPhase)
	if !ok {
		return nil, nil, nil, errors.New("local implementation, review or publication boundary prevents branch sync")
	}
	publication := w.Phases[external.Publication.Phase].(*work.PublicationPhase)
	if _, ok := publication.Delivery.(*work.PullRequestDelivery); !ok {
		return nil, nil, nil, errors.New("branch sync requires workflow-owned PR delivery")
	}
	return w, external, publication, nil
}

func activeSync(current work.State) (work.AttemptRef, *work.BranchSync) {
	w := current.ActiveWorkflow()
	if w == nil {
		return work.AttemptRef{}, nil
	}
	p, ok := w.LastPhase().(*work.ExternalReviewPhase)
	if !ok || len(p.BranchSyncs) == 0 {
		return work.AttemptRef{}, nil
	}
	i := len(p.BranchSyncs) - 1
	sync := &p.BranchSyncs[i]
	if sync.Push != nil || sync.Rollback != nil {
		return work.AttemptRef{}, nil
	}
	return work.AttemptRef{RepositoryID: current.RepositoryID, TaskID: current.TaskID, Workflow: len(current.Workflows) - 1, Phase: len(w.Phases) - 1, BranchSync: &i}, sync
}

func syncAt(current *work.State, ref work.AttemptRef) (*work.BranchSync, error) {
	actual, sync := activeSync(*current)
	if sync == nil || !actual.Equal(ref) {
		return nil, errors.New("branch sync no longer owns the current effort")
	}
	return sync, nil
}

func (s *Service) branchOptions(current work.State, intent Intent) (branchsync.TaskBranchSyncOptions, string, error) {
	w, _, publication, err := externalAt(&current)
	if err != nil {
		return branchsync.TaskBranchSyncOptions{}, "", err
	}
	destination, err := w.ReviewDestination(publication.Review)
	if err != nil {
		return branchsync.TaskBranchSyncOptions{}, "", err
	}
	metadata := s.Task.OrpheusMetadata()
	targets, err := tasktarget.ExpectedTargetsForTaskOrRecordedBranch(s.Repository, s.Task, metadata.Branch, s.Paths)
	if err != nil {
		return branchsync.TaskBranchSyncOptions{}, "", fmt.Errorf("resolve sync targets for task %s: %w", s.Task.ID, err)
	}
	target, err := tasktarget.ClassifyMetadataTarget(metadata, targets)
	if err != nil {
		return branchsync.TaskBranchSyncOptions{}, fmt.Sprintf("task metadata target is incomplete or unsupported: %v", err), nil
	}
	if target.Kind != tasktarget.TargetWorktreeTeam && target.Kind != tasktarget.TargetRepoRootTeam {
		return branchsync.TaskBranchSyncOptions{}, fmt.Sprintf("task target %s is not an Orpheus-managed PR branch", target.Kind.DisplayName()), nil
	}
	return branchsync.TaskBranchSyncOptions{RepoPath: s.Repository.Path, DefaultBranch: destination.Branch, Branch: target.Branch, Worktree: target.Worktree, UpdatePolicy: intent.UpdatePolicy}, "", nil
}

func (s *Service) pollOperation(url string) phaseexec.Operation {
	return phaseexec.Operation{Name: "observe pull request", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		owner := work.AttemptRef{RepositoryID: current.RepositoryID, TaskID: current.TaskID, Workflow: len(current.Workflows) - 1}
		if w := current.ActiveWorkflow(); w != nil {
			owner.Phase = len(w.Phases) - 1
		}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			span := logging.Start(ctx, s.Logger, "pull request poll", slog.String("component", "workflow"), slog.String("operation", "poll_pr"), slog.String("repo_id", s.Repository.ID), slog.String("task_id", s.Task.ID))
			status, err := s.PRProvider.StatusByURL(ctx, pullrequest.StatusByURLRequest{URL: url, Diagnostics: pullrequest.DiagnosticContext{RepoID: s.Repository.ID, TaskID: s.Task.ID, Branch: strings.TrimSpace(s.Task.OrpheusMetadata().Branch), HasPR: true}})
			if err != nil {
				span.FinishError(ctx, err)
				return phaseexec.Result{Err: err}
			}
			span.Finish(ctx, logging.StatusSuccess, slog.String("pr_state", string(status.State)))
			if strings.TrimSpace(status.URL) == "" {
				status.URL = url
			} else {
				status.URL = strings.TrimSpace(status.URL)
			}
			s.status = &status
			switch status.State {
			case pullrequest.StateOpen:
				s.afterExecute = func(_ work.State, err error) {
					if err == nil {
						s.reportPROpen()
					}
				}
				return phaseexec.Result{}
			case pullrequest.StateMerged:
				s.afterExecute = func(_ work.State, err error) {
					if err != nil {
						s.reportPROutcomeSaveFailure(work.PRMerged)
						return
					}
					s.reportPRMerged()
				}
				return phaseexec.Result{Update: prOutcomeChange(owner, status)}
			case pullrequest.StateClosed:
				s.afterExecute = func(_ work.State, err error) {
					if err != nil {
						s.reportPROutcomeSaveFailure(work.PRClosedUnmerged)
						return
					}
					s.reportPRClosedUnmerged()
				}
				return phaseexec.Result{Update: prOutcomeChange(owner, status)}
			default:
				return phaseexec.Result{Err: fmt.Errorf("task %s PR %s has unsupported provider state %q", s.Task.ID, status.URL, status.State)}
			}
		}}, nil
	}}
}

func (s *Service) presentationOperation() phaseexec.Operation {
	return phaseexec.Operation{Name: "present pull request observation", Prepare: func(*work.State) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(context.Context) phaseexec.Result {
			if s.Observed != nil {
				if err := s.Observed(s.status.State); err != nil {
					return phaseexec.Result{Err: err}
				}
			}
			s.presented = true
			return phaseexec.Result{}
		}}, nil
	}}
}

func (s *Service) checkpointOperation(opts branchsync.TaskBranchSyncOptions) phaseexec.Operation {
	return phaseexec.Operation{Name: "checkpoint branch synchronization", SharedMutation: true, Prepare: func(*work.State) (phaseexec.Prepared, error) {
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			checkpoint, err := branchsync.InspectTaskBranchConflictCheckpoint(ctx, s.Git, opts)
			if err != nil {
				return phaseexec.Result{Err: fmt.Errorf("checkpoint conflict resolution for task %s: %w", s.Task.ID, err)}
			}
			s.checkpointed = true
			return phaseexec.Result{Update: CheckpointChange(opts, checkpoint)}
		}}, nil
	}}
}

func (s *Service) mergeOperation(ref work.AttemptRef, opts branchsync.TaskBranchSyncOptions) phaseexec.Operation {
	return phaseexec.Operation{Name: "synchronize open PR branch", SharedMutation: true, Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		sync, err := syncAt(current, ref)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		checkpoint := sync.Checkpoint
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			observed, err := branchsync.BeginTaskBranchConflictResolution(ctx, s.Git, opts)
			if err != nil {
				cause := fmt.Errorf("prepare conflict resolution for task %s: %w", s.Task.ID, err)
				return s.recoverFailure(ctx, syncRecovery{ref: ref, opts: opts, checkpoint: checkpoint, sharedHeld: true}, cause)
			}
			s.branchResult = &observed
			if observed.Status == branchsync.TaskBranchSyncConflicted {
				files := append([]string(nil), observed.ConflictFiles...)
				s.afterExecute = func(_ work.State, err error) {
					if err == nil {
						s.reportMergeConflicts(files)
					}
				}
				return phaseexec.Result{}
			}
			return s.finishNonConflictMerge(ctx, ref, opts, checkpoint, observed)
		}}, nil
	}}
}

func (s *Service) finishNonConflictMerge(
	ctx context.Context,
	ref work.AttemptRef,
	opts branchsync.TaskBranchSyncOptions,
	checkpoint work.BranchSyncCheckpoint,
	observed branchsync.TaskBranchSyncResult,
) phaseexec.Result {
	needsPush, err := s.nonConflictNeedsPush(ctx, opts, observed)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	if needsPush {
		s.registerLocalPendingPushReport(opts, observed)
		return phaseexec.Result{Update: LocalCommitChange(ref, observed.Head)}
	}
	remote, err := branchsync.InspectRemoteTaskBranchHead(ctx, s.Git, opts)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	remoteMatched := remote == observed.Head
	update, err := s.settleUnchangedMerge(ctx, ref, opts, checkpoint, observed.Head, remoteMatched)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	outcome, err := branchOutcome(opts, observed)
	if err != nil {
		return phaseexec.Result{Err: err}
	}
	s.outcome = &outcome
	s.afterExecute = func(_ work.State, err error) {
		if err == nil {
			s.reportUnchangedMerge(opts, observed.Status, remoteMatched)
		}
	}
	return phaseexec.Result{Update: update}
}

func (s *Service) registerLocalPendingPushReport(opts branchsync.TaskBranchSyncOptions, observed branchsync.TaskBranchSyncResult) {
	head := observed.Head
	if observed.Status == branchsync.TaskBranchSyncUpdated {
		s.afterExecute = func(_ work.State, err error) {
			if err != nil {
				s.reportLocalMergeSaveFailure(opts, head)
				return
			}
			s.reportLocalMerge(opts, head)
		}
		return
	}
	s.afterExecute = func(_ work.State, err error) {
		if err == nil {
			s.reportLocalAheadPendingPush(opts, head)
		}
	}
}

func (s *Service) settleUnchangedMerge(
	ctx context.Context,
	ref work.AttemptRef,
	opts branchsync.TaskBranchSyncOptions,
	checkpoint work.BranchSyncCheckpoint,
	head string,
	remoteMatched bool,
) (phaseexec.Change, error) {
	if remoteMatched {
		return pushed(ref, head, true), nil
	}
	if err := branchsync.VerifyTaskBranchConflictRollback(ctx, s.Git, opts, branchsync.TaskBranchConflictCheckpoint(checkpoint)); err != nil {
		return nil, err
	}
	return RollbackChange(ref, "Synchronization left the local and public checkpoint unchanged"), nil
}

func (s *Service) reportUnchangedMerge(opts branchsync.TaskBranchSyncOptions, status branchsync.TaskBranchSyncStatus, remoteMatched bool) {
	switch status {
	case branchsync.TaskBranchSyncAlreadyCurrent:
		if remoteMatched {
			s.reportBranchUpToDate()
		} else {
			s.reportBatchLocalAheadUnchanged(opts)
		}
	case branchsync.TaskBranchSyncConflictFree:
		s.reportConflictFreeUnchanged(opts)
	}
}

func (s *Service) commitOperation(ref work.AttemptRef, opts branchsync.TaskBranchSyncOptions) phaseexec.Operation {
	return phaseexec.Operation{Name: "record resolved local merge", Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		sync, err := syncAt(current, ref)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		recovery := syncRecovery{ref: ref, opts: opts, checkpoint: sync.Checkpoint, resolver: true}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			observed, err := branchsync.CommitTaskBranchConflictResolution(ctx, s.Git, opts, s.branchResult.ConflictFiles)
			pending := s.takePendingResolver()
			if err != nil {
				if observed.Status == branchsync.TaskBranchSyncConflicted && len(observed.ConflictFiles) > 0 {
					s.reportUnresolvedConflicts(observed.ConflictFiles)
				} else {
					s.reportCommitResolutionFailed()
				}
				if pending != nil {
					pending.Finish(phaseexec.OutputExpanded)
				}
				res, rollbackErr := s.recoverFailureWithStatus(ctx, recovery, fmt.Errorf("complete resolved merge for task %s: %w", s.Task.ID, err))
				if pending != nil {
					unresolved := observed.Status == branchsync.TaskBranchSyncConflicted && len(observed.ConflictFiles) > 0
					pending.ReportVerificationFailure(ctx, s.reporter(), unresolved, err, s.resolverRecoveryAdvice(rollbackErr))
				}
				return res
			}
			if pending != nil {
				pending.Finish(phaseexec.OutputClear)
				pending.ReportVerified(s.reporter())
			}
			}
			head := observed.Head
			s.afterExecute = func(_ work.State, err error) {
				if err != nil {
					s.reportConflictsResolvedSaveFailure(head)
					return
				}
				s.reportConflictsResolvedLocally(head)
			}
			return phaseexec.Result{Update: LocalCommitChange(ref, head)}
		}}, nil
	}}
}

func (s *Service) pushOperation(ref work.AttemptRef, opts branchsync.TaskBranchSyncOptions) phaseexec.Operation {
	return phaseexec.Operation{Name: "push synchronized PR branch", SharedMutation: true, Prepare: func(current *work.State) (phaseexec.Prepared, error) {
		sync, err := syncAt(current, ref)
		if err != nil {
			return phaseexec.Prepared{}, err
		}
		if sync.LocalCommit == nil {
			return phaseexec.Prepared{}, errors.New("branch push requires its recorded local merge")
		}
		recovery := syncRecovery{
			ref: ref, opts: opts, checkpoint: sync.Checkpoint, local: sync.LocalCommit.Head,
			resolver: sync.ConflictResolution != nil, sharedHeld: true,
		}
		return phaseexec.Prepared{Run: func(ctx context.Context) phaseexec.Result {
			observed, err := branchsync.PushCommittedTaskBranchConflictResolution(ctx, s.Git, opts)
			if err != nil {
				if recovery.resolver {
					return s.recoverFailure(ctx, recovery, fmt.Errorf("complete resolved merge for task %s: %w", s.Task.ID, err))
				}
				s.reportBranchPushUnconfirmed(opts.Branch, recovery.local)
				return phaseexec.Result{Err: err}
			}
			remote, err := branchsync.InspectRemoteTaskBranchHead(ctx, s.Git, opts)
			if err != nil {
				s.reportBranchPushUnconfirmed(opts.Branch, recovery.local)
				return phaseexec.Result{Err: err}
			}
			expected := recovery.local
			if recovery.resolver {
				expected = observed.Head
			}
			if remote != expected {
				s.reportBranchPushUnconfirmed(opts.Branch, expected)
				return phaseexec.Result{Err: fmt.Errorf("remote head %s does not match local head %s", remote, expected)}
			}
			outcome, outcomeErr := s.pushedOutcome(opts, observed, recovery.resolver)
			s.outcome = &outcome
			s.afterExecute = func(saved work.State, _ error) {
				if syncSettledWithPush(saved, ref) {
					s.reportBranchPushed(opts.Branch, remote)
					return
				}
				s.reportBranchPushSaveFailure(opts.Branch, remote)
			}
			return phaseexec.Result{Update: pushed(ref, remote, false), Err: outcomeErr}
		}}, nil
	}}
}

func (s *Service) nonConflictNeedsPush(ctx context.Context, opts branchsync.TaskBranchSyncOptions, result branchsync.TaskBranchSyncResult) (bool, error) {
	if opts.UpdatePolicy == branchsync.TaskBranchUpdateConflictsOnly {
		return false, nil
	}
	if result.Status == branchsync.TaskBranchSyncUpdated {
		return true, nil
	}
	if result.Status != branchsync.TaskBranchSyncAlreadyCurrent {
		return false, nil
	}
	remote, err := branchsync.InspectRemoteTaskBranchHead(ctx, s.Git, opts)
	return remote != result.Head, err
}

func (s *Service) pushedOutcome(opts branchsync.TaskBranchSyncOptions, observed branchsync.TaskBranchSyncResult, resolved bool) (Open, error) {
	if !resolved {
		return branchOutcome(opts, *s.branchResult)
	}
	if observed.Status == branchsync.TaskBranchSyncUpdated {
		return Open{Updated: true, Reason: fmt.Sprintf("resolved merge conflicts with the configured agent, merged %s into %s, and pushed the branch", opts.DefaultBranch, opts.Branch)}, nil
	}
	outcome, err := branchOutcome(opts, observed)
	if err == nil {
		err = fmt.Errorf("conflict resolution completed with branch sync status %q", observed.Status)
	}
	return outcome, err
}

func branchOutcome(opts branchsync.TaskBranchSyncOptions, result branchsync.TaskBranchSyncResult) (Open, error) {
	switch result.Status {
	case branchsync.TaskBranchSyncAlreadyCurrent:
		return Open{Reason: fmt.Sprintf("branch %s already includes %s", opts.Branch, opts.DefaultBranch)}, nil
	case branchsync.TaskBranchSyncPushed:
		return Open{Updated: true, Reason: fmt.Sprintf("pushed %s because the local branch already includes %s but origin was behind", opts.Branch, opts.DefaultBranch)}, nil
	case branchsync.TaskBranchSyncUpdated:
		return Open{Updated: true, Reason: fmt.Sprintf("merged %s into %s and pushed the branch", opts.DefaultBranch, opts.Branch)}, nil
	case branchsync.TaskBranchSyncConflictFree:
		return Open{Reason: fmt.Sprintf("branch %s would merge %s without conflicts; conflict-only batch sync left it unchanged", opts.Branch, opts.DefaultBranch)}, nil
	default:
		return Open{}, fmt.Errorf("unsupported branch sync status %q", result.Status)
	}
}
